// Package production wires the made-to-order operations surface: which
// supplier makes which variant (supply sources, over models/company suppliers),
// one production job per made-to-order order line, the transitions that move a
// job through production and quality check, the merchant's board of open lines
// and the per-order timeline a customer update is written from.
//
// Every handler is tenant-scoped: it reads and writes the caller's own org
// store (datastore.NewNamespaced), so another org's jobs are a 404, never a
// leak. Every custom route is mounted behind the same token and paywall
// handlers the CRUD routes get (Route's args) and is admin-gated INSIDE the
// handler as well, because the route middleware no-ops on the IAM path.
//
// A job cannot be written through its CRUD routes: its state is the machine in
// models/productionjob and its history is append-only, so create, update, patch
// and delete answer 405 and the jobs are made by PlanOrder and moved by
// Transition and Allocate, which write by swap.
package production

import (
	"errors"
	"fmt"
	nethttp "net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/middleware"
	"github.com/hanzoai/commerce/middleware/iammiddleware"
	"github.com/hanzoai/commerce/models/company"
	"github.com/hanzoai/commerce/models/fulfillmentmodel"
	"github.com/hanzoai/commerce/models/idempotencykey"
	"github.com/hanzoai/commerce/models/lineitem"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/productionjob"
	"github.com/hanzoai/commerce/models/supplysource"
	pkgauth "github.com/hanzoai/commerce/pkg/auth"
	"github.com/hanzoai/commerce/util/json"
	"github.com/hanzoai/commerce/util/json/http"
	"github.com/hanzoai/commerce/util/rest"
)

// Bounds on what a caller may put in a history entry.
const (
	maxKey  = 128
	maxText = 1000
)

func Route(router *zip.Group, args ...zip.Handler) {
	namespaced := middleware.Namespace()
	chain := func(h zip.Handler) []zip.Handler {
		c := make([]zip.Handler, 0, len(args)+2)
		c = append(c, args...)
		return append(c, namespaced, h)
	}

	// The CRUD routes carry no per-kind permission entry, so the token gate alone
	// would let any org member, or a published storefront token, read a job's
	// internal notes or write a supply source. Both kinds are staff-only: an
	// admin gate sits in front of every CRUD route, and a write of a supply
	// source must name a supplier.
	gated := make([]zip.Handler, 0, len(args)+1)
	gated = append(append(gated, args...), staffOnly)
	sources := make([]zip.Handler, 0, len(args)+2)
	sources = append(append(sources, args...), staffOnly, supplierNamed)
	rest.New(supplysource.SupplySource{}).Route(router, sources...)

	jobs := rest.New(productionjob.Job{})
	jobs.Create, jobs.Update, jobs.Patch, jobs.Delete, jobs.MethodOverride =
		readOnly, readOnly, readOnly, readOnly, readOnly
	jobs.POST("/:productionjobid/transition", chain(Transition)...)
	jobs.POST("/:productionjobid/allocate", chain(Allocate)...)
	jobs.Route(router, gated...)

	views := rest.New("/production")
	views.POST("/orders/:orderid/jobs", chain(PlanOrder)...)
	views.GET("/board", chain(Board)...)
	views.GET("/orders/:orderid/timeline", chain(Timeline)...)
	views.Route(router, args...)
}

// readOnly refuses a direct write to a job.
func readOnly(c *zip.Ctx) error {
	return http.Fail(c, 405, "A production job is changed by its transitions, never written directly",
		errors.New("production job is read-only"))
}

// errJobNotFound is a job that is not in the caller's org (or not at all).
var errJobNotFound = errors.New("production job not found")

// staffOnly refuses a caller that is not an admin before the CRUD handler runs.
func staffOnly(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	return c.Next()
}

// supplierNamed refuses a write of a supply source whose supplier is not a
// company of the caller's org marked as a supplier. A source made (POST) or
// replaced (PUT) must name one; a PATCH may leave the supplier alone but may not
// set it empty or to a company that is not a supplier. Reads and deletes pass.
func supplierNamed(c *zip.Ctx) error {
	method := c.Method()
	switch method {
	case nethttp.MethodPost, nethttp.MethodPut, nethttp.MethodPatch:
	default:
		return c.Next()
	}
	var body struct {
		SupplierId *string `json:"supplierId"`
	}
	if len(c.Body()) > 0 {
		if err := json.DecodeBytes(c.Body(), &body); err != nil {
			return http.Fail(c, 400, "Failed to decode request body", err)
		}
	}
	if body.SupplierId == nil {
		if method == nethttp.MethodPatch {
			return c.Next() // a partial update that does not touch the supplier
		}
		return http.Fail(c, 400, "supplierId is required", errNotSupplier)
	}
	org := middleware.GetOrganization(c)
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))
	if _, err := supplierLead(db, strings.TrimSpace(*body.SupplierId)); err != nil {
		return failSupplier(c, err, 400)
	}
	return c.Next()
}

// actor is who the request is: the verified user id on the request context, else
// the IAM claims' subject. pkg/auth.UserID is the edge's own X-User-Id, which the
// edge strips from the client's request and writes from the verified token.
func actor(c *zip.Ctx) string {
	if id := strings.TrimSpace(pkgauth.UserID(c.Context())); id != "" {
		return id
	}
	return strings.TrimSpace(iammiddleware.GetIAMClaims(c).Subject)
}

// loadJobs returns the jobs of an order, ordered by line.
func loadJobs(db *datastore.Datastore, orderId string) ([]*productionjob.Job, error) {
	jobs := make([]*productionjob.Job, 0, 8)
	if _, err := productionjob.Query(db).Filter("OrderId=", orderId).GetAll(&jobs); err != nil {
		return nil, err
	}
	sort.SliceStable(jobs, func(a, b int) bool { return jobs[a].LineIndex < jobs[b].LineIndex })
	return jobs, nil
}

// swapJob is the read-modify-write every job change goes through: read the job,
// let change alter it in memory, write it only while it is still the row that
// was read, and read again when another writer got there first. change reports
// whether it altered the job; false writes nothing.
func swapJob(db *datastore.Datastore, id string, change func(*productionjob.Job) (bool, error)) (*productionjob.Job, bool, error) {
	for range mixin.Rounds() {
		j := productionjob.New(db)
		if err := j.GetById(id); err != nil {
			return nil, false, fmt.Errorf("%w: %s", errJobNotFound, id)
		}
		changed, err := change(j)
		if err != nil {
			return nil, false, err
		}
		if !changed {
			return j, false, nil
		}
		ok, err := j.Swap()
		if err != nil {
			return nil, false, err
		}
		if ok {
			return j, true, nil
		}
	}
	return nil, false, fmt.Errorf("production job %s changed under %d reads in a row", id, mixin.Swaps)
}

// failMove renders the HTTP answer for an error out of a job change.
func failMove(c *zip.Ctx, err error) error {
	switch {
	case errors.Is(err, errJobNotFound):
		return http.Fail(c, 404, err.Error(), err)
	case errors.Is(err, productionjob.ErrIllegalTransition), errors.Is(err, productionjob.ErrKeyReused):
		return http.Fail(c, 409, err.Error(), err)
	case errors.Is(err, productionjob.ErrUnknownAction):
		return http.Fail(c, 400, err.Error(), err)
	}
	return http.Fail(c, 500, "Failed to change production job", err)
}

type transitionRequest struct {
	Action string `json:"action"`
	Key    string `json:"key"`
	Note   string `json:"note"`
	Ref    string `json:"ref"`
}

// moveResponse is a job and whether this request changed it. replayed is true
// when the step was already applied (its key, or its state): the job is
// returned as it stands and nothing was written.
type moveResponse struct {
	Job      *productionjob.Job `json:"job"`
	Replayed bool               `json:"replayed"`
}

// Transition takes one step on a job: start, submit_qc, pass_qc, fail_qc,
// rework, ship or cancel. It is idempotent: the same Idempotency-Key (header or
// body) or an action whose state the job is already in applies once and answers
// 200 with replayed true; an action the state does not allow is 409.
func Transition(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	org := middleware.GetOrganization(c)
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))

	var req transitionRequest
	if err := json.DecodeBytes(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	if _, ok := productionjob.Target(req.Action); !ok {
		return http.Fail(c, 400, "action must be start|submit_qc|pass_qc|fail_qc|rework|ship|cancel", productionjob.ErrUnknownAction)
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		key = strings.TrimSpace(c.Header("Idempotency-Key"))
	}
	if key == "" {
		key = strings.TrimSpace(c.Header("X-Idempotency-Key"))
	}
	if len(key) > maxKey || len(req.Note) > maxText || len(req.Ref) > maxKey {
		return http.Fail(c, 400, "key, ref or note is too long", errors.New("field too long"))
	}

	step := productionjob.Step{Action: req.Action, Key: key, Actor: actor(c), Note: req.Note, Ref: req.Ref}
	now := time.Now()
	j, applied, err := swapJob(db, c.Param("productionjobid"), func(j *productionjob.Job) (bool, error) {
		return j.Apply(step, now)
	})
	if err != nil {
		return failMove(c, err)
	}
	return http.Render(c, 200, moveResponse{Job: j, Replayed: !applied})
}

type allocateRequest struct {
	SourceId string `json:"sourceId"`
}

// Allocate moves a job that has not started to another supply source, and so
// another supplier and lead time. Idempotent: a job already on the source
// answers 200 replayed.
func Allocate(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	org := middleware.GetOrganization(c)
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))

	var req allocateRequest
	if err := json.DecodeBytes(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	src := supplysource.New(db)
	if err := src.GetById(strings.TrimSpace(req.SourceId)); err != nil {
		return http.Fail(c, 404, "No supply source found with id: "+req.SourceId, err)
	}
	if !src.Active() || !src.MadeToOrder {
		return http.Fail(c, 409, "Supply source is not an active made-to-order source", errors.New("source not usable"))
	}
	supplierLeadDays, err := supplierLead(db, src.SupplierId)
	if err != nil {
		return failSupplier(c, err, 409)
	}
	lead := src.LeadTime(supplierLeadDays)

	who, now := actor(c), time.Now()
	j, applied, err := swapJob(db, c.Param("productionjobid"), func(j *productionjob.Job) (bool, error) {
		if j.VariantId != src.VariantId {
			return false, fmt.Errorf("%w: source makes another variant", productionjob.ErrIllegalTransition)
		}
		return j.Allocate(src.Id(), src.SupplierId, src.SupplierSKU, lead, who, now)
	})
	if err != nil {
		return failMove(c, err)
	}
	return http.Render(c, 200, moveResponse{Job: j, Replayed: !applied})
}

// errNotSupplier is a supplier id that is no supplier of the caller's org.
var errNotSupplier = errors.New("supplierId is not a supplier company of this organization")

// supplierLead is a supplier company's default lead time in days. A company that
// does not exist in the org, or is not marked Supplier, is errNotSupplier; any
// other failure to read it is returned as it is, for the caller to answer 500.
func supplierLead(db *datastore.Datastore, supplierId string) (int, error) {
	if supplierId == "" {
		return 0, errNotSupplier
	}
	co := company.New(db)
	if err := co.GetById(supplierId); err != nil {
		if errors.Is(err, datastore.ErrNoSuchEntity) {
			return 0, errNotSupplier
		}
		return 0, fmt.Errorf("read supplier %s: %w", supplierId, err)
	}
	if !co.Supplier {
		return 0, errNotSupplier
	}
	return co.LeadTimeDays, nil
}

// failSupplier answers an error out of supplierLead: errNotSupplier is the
// caller's to fix (status), anything else is ours (500).
func failSupplier(c *zip.Ctx, err error, status int) error {
	if errors.Is(err, errNotSupplier) {
		return http.Fail(c, status, err.Error(), err)
	}
	return http.Fail(c, 500, "Failed to read supplier", err)
}

type planRequest struct {
	// Allocations pick the supply source for a line when a variant has more
	// than one; a line with none takes the lowest-id active source.
	Allocations []struct {
		LineIndex int    `json:"lineIndex"`
		SourceId  string `json:"sourceId"`
	} `json:"allocations"`
}

type planResponse struct {
	Created  []*productionjob.Job `json:"created"`
	Existing []*productionjob.Job `json:"existing"`
}

// PlanOrder opens a production job for every line of an order whose variant has
// an active made-to-order supply source. Idempotent: a line that already has a
// job keeps it, so planning an order twice, or from two replicas, opens each
// line once (the order's planning lease serialises it).
func PlanOrder(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	org := middleware.GetOrganization(c)
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))

	orderId := c.Param("orderid")
	ord := order.New(db)
	if err := ord.GetById(orderId); err != nil {
		return http.Fail(c, 404, "No order found with id: "+orderId, err)
	}
	if !ord.CancelledAt.IsZero() {
		return http.Fail(c, 409, "Order is cancelled", errors.New("order cancelled"))
	}

	var req planRequest
	if len(c.Body()) > 0 {
		if err := json.DecodeBytes(c.Body(), &req); err != nil {
			return http.Fail(c, 400, "Failed to decode request body", err)
		}
	}
	chosen := make(map[int]string, len(req.Allocations))
	for _, a := range req.Allocations {
		chosen[a.LineIndex] = strings.TrimSpace(a.SourceId)
	}

	lease, taken, err := idempotencykey.Hold(db, "production-plan", ord.Id())
	if err != nil {
		return http.Fail(c, 500, "Failed to plan production", err)
	}
	if !taken {
		return http.Fail(c, 409, "This order is being planned; retry", errors.New("planning in progress"))
	}
	defer lease.Release()

	have, err := loadJobs(db, ord.Id())
	if err != nil {
		return http.Fail(c, 500, "Failed to load production jobs", err)
	}
	byLine := make(map[int]*productionjob.Job, len(have))
	for _, j := range have {
		byLine[j.LineIndex] = j
	}

	out := planResponse{Created: []*productionjob.Job{}, Existing: have}
	if out.Existing == nil {
		out.Existing = []*productionjob.Job{}
	}
	// Resolve and validate every line's source before any job is written, so a
	// bad allocation on one line cannot leave the order half planned.
	type planned struct {
		line int
		item lineitem.LineItem
		src  *supplysource.SupplySource
		lead int
	}
	var todo []planned
	for i, li := range ord.Items {
		if byLine[i] != nil || li.VariantId == "" || li.Quantity < 1 {
			continue
		}
		src, lead, err := pickSource(db, li.VariantId, chosen[i])
		if err != nil {
			if errors.Is(err, errUnusableSource) {
				return http.Fail(c, 409, err.Error(), err)
			}
			return http.Fail(c, 500, "Failed to read supply sources", err)
		}
		if src != nil { // nil: not made to order
			todo = append(todo, planned{i, li, src, lead})
		}
	}

	now := time.Now()
	for _, p := range todo {
		j := productionjob.New(db)
		j.OrderId = ord.Id()
		j.LineIndex = p.line
		j.VariantId = p.item.VariantId
		j.SKU = p.item.SKU()
		j.Title = firstNonEmpty(p.item.VariantName, p.item.ProductName)
		j.Quantity = p.item.Quantity
		j.SupplierId = p.src.SupplierId
		j.SourceId = p.src.Id()
		j.SupplierSKU = p.src.SupplierSKU
		j.LeadTimeDays = p.src.LeadTime(p.lead)
		j.Status = productionjob.StatusQueued
		j.Plan(now)
		if err := j.Create(); err != nil {
			return http.Fail(c, 500, "Failed to create production job", err)
		}
		out.Created = append(out.Created, j)
	}

	status := 200
	if len(out.Created) > 0 {
		status = 201
	}
	return http.Render(c, status, out)
}

// errUnusableSource is a source, named or found, that no job can be opened
// through: not active or made to order, or its supplier is no supplier.
var errUnusableSource = errors.New("no usable supply source")

// pickSource finds the active made-to-order source a line is produced through,
// with its supplier's default lead time: the one named (it must make the
// variant), else the lowest-id active one whose supplier is a supplier, so one
// stale source does not hide a valid one. It answers nil when the variant is not
// made to order, errUnusableSource when it is but nothing can make it, and any
// other error as a failure to read.
func pickSource(db *datastore.Datastore, variantId, named string) (*supplysource.SupplySource, int, error) {
	all := make([]*supplysource.SupplySource, 0, 4)
	if _, err := supplysource.Query(db).Filter("VariantId=", variantId).GetAll(&all); err != nil {
		return nil, 0, err
	}
	sort.Slice(all, func(a, b int) bool { return all[a].Id() < all[b].Id() })
	candidates := 0
	for _, s := range all {
		if !s.Active() || !s.MadeToOrder || (named != "" && s.Id() != named) {
			continue
		}
		candidates++
		lead, err := supplierLead(db, s.SupplierId)
		if errors.Is(err, errNotSupplier) {
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		return s, lead, nil
	}
	if named != "" {
		return nil, 0, fmt.Errorf("%w: supply source %q is not an active made-to-order source of variant %s with a supplier", errUnusableSource, named, variantId)
	}
	if candidates > 0 {
		return nil, 0, fmt.Errorf("%w: no source of variant %s names a supplier of this organization", errUnusableSource, variantId)
	}
	return nil, 0, nil
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// Board answers the merchant's view: every open made-to-order line grouped by
// state, due soonest first, with the overdue ones counted. ?supplierId narrows
// it to one supplier's work and ?overdue=true to the late lines.
func Board(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	org := middleware.GetOrganization(c)
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))

	supplier := strings.TrimSpace(c.Query("supplierId"))
	now := time.Now()

	open := make([]*productionjob.Job, 0, 32)
	for _, state := range productionjob.OpenStates {
		q := productionjob.Query(db).Filter("Status=", state)
		if supplier != "" {
			q = q.Filter("SupplierId=", supplier)
		}
		part := make([]*productionjob.Job, 0, 16)
		if _, err := q.GetAll(&part); err != nil {
			return http.Fail(c, 500, "Failed to load production jobs", err)
		}
		open = append(open, part...)
	}

	if late, _ := strconv.ParseBool(c.Query("overdue")); late {
		kept := open[:0]
		for _, j := range open {
			if j.Overdue(now) {
				kept = append(kept, j)
			}
		}
		open = kept
	}
	return http.Render(c, 200, productionjob.BuildBoard(open, now))
}

type timelineResponse struct {
	OrderId  string                `json:"orderId"`
	Audience string                `json:"audience"`
	Entries  []productionjob.Entry `json:"entries"`
}

// Timeline answers everything that happened to an order's made-to-order lines
// and parcels, oldest first: the text of a customer update. By default it is
// the customer's view, with nothing internal; ?audience=merchant adds each
// step's actor and note.
func Timeline(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	org := middleware.GetOrganization(c)
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))

	orderId := c.Param("orderid")
	ord := order.New(db)
	if err := ord.GetById(orderId); err != nil {
		return http.Fail(c, 404, "No order found with id: "+orderId, err)
	}

	audience := strings.TrimSpace(c.Query("audience"))
	if audience == "" {
		audience = "customer"
	}
	if audience != "customer" && audience != "merchant" {
		return http.Fail(c, 400, "audience must be customer or merchant", errors.New("invalid audience"))
	}

	jobs, err := loadJobs(db, ord.Id())
	if err != nil {
		return http.Fail(c, 500, "Failed to load production jobs", err)
	}
	fulfs := make([]*fulfillmentmodel.Fulfillment, 0, 4)
	if _, err := fulfillmentmodel.Query(db).Filter("OrderId=", ord.Id()).GetAll(&fulfs); err != nil {
		return http.Fail(c, 500, "Failed to load fulfillments", err)
	}

	return http.Render(c, 200, timelineResponse{
		OrderId:  ord.Id(),
		Audience: audience,
		Entries:  productionjob.BuildTimeline(jobs, fulfs, audience == "merchant"),
	})
}
