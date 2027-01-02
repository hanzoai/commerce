// Package fitment is the HTTP surface for the automotive reference (vehicles)
// and the evidence-based verdicts of which products fit them (fitment).
//
// Everything is tenant-scoped through middleware.Namespace: a caller reads and
// writes only its own org's vehicles and fitment. Reads need a valid token (the
// storefront BFF asks "what fits my car"); every write also needs an admin, and
// the recorder written into the lineage is always the authenticated caller, never
// a value from the request body.
//
// Eligibility (GET /fitment/eligible) is the structured step that runs before
// any search or ranking: it answers from verdicts alone.
package fitment

import (
	"errors"
	nethttp "net/http"
	"strconv"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/fitment"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/models/vehicle"
	"hanzo.ai/commerce/util/json"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/val"
)

// Route mounts /vehicle and /fitment on router. args are the token gate the
// other product routes use. Static paths are registered before the :id ones.
// Strictly read-only public storefront lookups (vehicles, eligibility, verdicts,
// and sanitized product fitment lists) accept a valid token OR a verified
// published storefront host; all writes and internal lineage audit reads stay
// behind args (TokenRequired).
func Route(router *zip.Group, args ...zip.Handler) {
	chain := func(h zip.Handler) []zip.Handler {
		hs := make([]zip.Handler, 0, len(args)+2)
		hs = append(hs, args...)
		hs = append(hs, middleware.Namespace(), h)
		return hs
	}
	publicChain := func(h zip.Handler) []zip.Handler {
		hs := make([]zip.Handler, 0, 3)
		if len(args) > 0 {
			hs = append(hs, middleware.PublicStorefrontOrToken(permission.Admin, permission.Published, permission.ReadStore))
		}
		hs = append(hs, middleware.Namespace(), h)
		return hs
	}

	vehicles := router.Group("/vehicle")
	vehicles.Raw(nethttp.MethodPost, "", chain(CreateVehicle)...)
	vehicles.Raw(nethttp.MethodGet, "", publicChain(ListVehicles)...)
	vehicles.Raw(nethttp.MethodGet, "/:vehicleid", publicChain(GetVehicle)...)
	vehicles.Raw(nethttp.MethodPatch, "/:vehicleid", chain(SetVehicleYears)...)

	fits := router.Group("/fitment")
	fits.Raw(nethttp.MethodGet, "/eligible", publicChain(Eligible)...)
	fits.Raw(nethttp.MethodGet, "/verdict", publicChain(Verdict)...)
	fits.Raw(nethttp.MethodPost, "", chain(RecordFitment)...)
	fits.Raw(nethttp.MethodGet, "", publicChain(ListFitment)...)
	fits.Raw(nethttp.MethodGet, "/:fitmentid", chain(GetFitment)...)
	fits.Raw(nethttp.MethodPost, "/:fitmentid/evidence", chain(AddEvidence)...)
	fits.Raw(nethttp.MethodPost, "/:fitmentid/assess", chain(Assess)...)
}

func store(c *zip.Ctx) *datastore.Datastore {
	org := middleware.GetOrganization(c)
	return datastore.NewNamespaced(org.Namespaced(c.Context()))
}

// recorder is who an act is written down as: the authenticated person, else
// their email, else "service" for a machine token. It never comes from the body.
func recorder(c *zip.Ctx) string {
	claims := iammiddleware.GetIAMClaims(c)
	if s := strings.TrimSpace(claims.Subject); s != "" {
		return s
	}
	if s := strings.TrimSpace(claims.Email); s != "" {
		return s
	}
	return "service"
}

// refuse answers a rule violation 400 with its reasons per field, an existing
// row 409, a missing one 404, and anything else 500.
func refuse(c *zip.Ctx, what string, err error) error {
	var invalid *val.Error
	switch {
	case errors.As(err, &invalid):
		return http.Fail(c, 400, http.Error{
			Type: "validation", Message: what + ": " + invalid.Message, Fields: invalid.Messages(),
		}, err)
	case errors.Is(err, vehicle.ErrExists), errors.Is(err, fitment.ErrExists):
		return http.Fail(c, 409, what+": already exists", err)
	case errors.Is(err, vehicle.ErrNotFound), errors.Is(err, fitment.ErrNotFound):
		return http.Fail(c, 404, what+": not found", err)
	}
	return http.Fail(c, 500, what+" failed", err)
}

// --- vehicles ---

// CreateVehicle: POST /v1/vehicle {make, model, generation, yearFrom, ...}.
// The id is derived from the identity fields; the same car twice is 409.
func CreateVehicle(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	var s vehicle.Spec
	if err := json.DecodeBytes(c.Body(), &s); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	v, err := vehicle.Create(store(c), s, time.Now())
	if err != nil {
		return refuse(c, "Create vehicle", err)
	}
	c.SetHeader("Location", c.Path()+"/"+v.Id())
	return http.Render(c, 201, v)
}

// ListVehicles: GET /v1/vehicle?make=&model=&generation=&year=. Filters match on
// the slug of the value, so "m sport" finds "M Sport". Ordered by id.
func ListVehicles(c *zip.Ctx) error {
	rows, err := vehicle.List(store(c))
	if err != nil {
		return http.Fail(c, 500, "Failed to list vehicles", err)
	}
	year := 0
	if y := c.Query("year"); y != "" {
		if year, err = strconv.Atoi(y); err != nil {
			return http.Fail(c, 400, "year must be a number", err)
		}
	}
	match := func(want, have string) bool {
		return want == "" || vehicle.Slugify(want) == vehicle.Slugify(have)
	}
	out := make([]*vehicle.Vehicle, 0, len(rows))
	for _, v := range rows {
		if match(c.Query("make"), v.Make) && match(c.Query("model"), v.CarModel) &&
			match(c.Query("generation"), v.Generation) && (year == 0 || v.Spec().Covers(year)) {
			out = append(out, v)
		}
	}
	return http.Render(c, 200, out)
}

// GetVehicle: GET /v1/vehicle/:id.
func GetVehicle(c *zip.Ctx) error {
	v, err := vehicle.Get(store(c), c.Param("vehicleid"))
	if err != nil {
		return refuse(c, "Get vehicle", err)
	}
	return http.Render(c, 200, v)
}

// SetVehicleYears: PATCH /v1/vehicle/:id {yearFrom, yearTo}. The identity of a
// vehicle is its id and never changes; the model-year span is the one correction.
func SetVehicleYears(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	var in struct {
		YearFrom int `json:"yearFrom"`
		YearTo   int `json:"yearTo"`
	}
	if err := json.DecodeBytes(c.Body(), &in); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	v, err := vehicle.SetYears(store(c), c.Param("vehicleid"), in.YearFrom, in.YearTo, time.Now())
	if err != nil {
		return refuse(c, "Update vehicle", err)
	}
	return http.Render(c, 200, v)
}

// --- fitment ---

// resolve returns the canonical ids of a product and (optionally) one of its
// variants. A product is also found by its slug and a variant by its SKU, so the
// ids the caller sent may be spellings: the row is stored and looked up under the
// canonical ones, which makes one (product, variant, vehicle) one row. A product
// from another org does not resolve in this namespace, so a fitment can never
// point across the tenant boundary.
func resolve(db *datastore.Datastore, productId, variantId string) (string, string, error) {
	p := product.New(db)
	if err := p.GetById(productId); err != nil {
		return "", "", val.Invalid(val.NewFieldError("productId", "no product with this id"))
	}
	if variantId == "" {
		return p.Id(), "", nil
	}
	for _, v := range p.Variants {
		if v != nil && v.Id() == variantId {
			return p.Id(), v.Id(), nil
		}
	}
	v := variant.New(db)
	if v.GetById(variantId) == nil && v.ProductId == p.Id() {
		return p.Id(), v.Id(), nil
	}
	return "", "", val.Invalid(val.NewFieldError("variantId", "no variant of this product with this id"))
}

// canonicalProduct is the product's canonical id (it may be sent as its slug),
// or id itself when no product of this org resolves.
func canonicalProduct(db *datastore.Datastore, id string) string {
	p := product.New(db)
	if p.GetById(id) == nil {
		return p.Id()
	}
	return id
}

// subjectExists resolves the product and variant (see resolve) and checks the
// vehicle is this org's.
func subjectExists(db *datastore.Datastore, productId, variantId, vehicleId string) (string, string, error) {
	pid, vid, err := resolve(db, productId, variantId)
	if err != nil {
		return "", "", err
	}
	if _, err := vehicle.Get(db, vehicleId); err != nil {
		if errors.Is(err, vehicle.ErrNotFound) {
			return "", "", val.Invalid(val.NewFieldError("vehicleId", "no vehicle with this id"))
		}
		return "", "", err
	}
	return pid, vid, nil
}

// RecordFitment: POST /v1/fitment
//
//	{"productId":"…","variantId":"…","vehicleId":"bmw.3-series.g80","verdict":"verified",
//	 "evidence":[{"kind":"supplier_spec","source":"https://…","note":"…"}]}
//
// 409 when the triple already has a fitment: change it with /assess and
// /evidence, which keep the history.
func RecordFitment(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	var in fitment.Input
	if err := json.DecodeBytes(c.Body(), &in); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	db := store(c)
	if err := fitment.ValidateSubject(in.ProductId, in.VariantId, in.VehicleId); err != nil {
		return refuse(c, "Record fitment", err)
	}
	var err error
	if in.ProductId, in.VariantId, err = subjectExists(db, in.ProductId, in.VariantId, in.VehicleId); err != nil {
		return refuse(c, "Record fitment", err)
	}
	f, err := fitment.Record(db, in, recorder(c), time.Now())
	if err != nil {
		return refuse(c, "Record fitment", err)
	}
	c.SetHeader("Location", c.Path()+"/"+f.Id())
	return http.Render(c, 201, f)
}

// isPublicProduct reports whether productId resolves to a non-deleted,
// non-hidden product in db. Used on unauthenticated public storefront reads so
// draft/unpublished inventory never leaks through fitment lookups.
func isPublicProduct(db *datastore.Datastore, productId string) bool {
	if productId == "" {
		return false
	}
	p := product.New(db)
	if err := p.GetById(productId); err != nil {
		return false
	}
	return !p.Deleted && !p.Hidden
}

func firstQuery(c *zip.Ctx, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(c.Query(k)); v != "" {
			return v
		}
	}
	return ""
}

// publicFitmentView returns a shopper-safe projection of f, stripping merchant
// audit details (evidence sources, notes, recordedBy, revisions, and metadata).
func publicFitmentView(f *fitment.Fitment) *fitment.Fitment {
	ev := make([]fitment.Evidence, 0, len(f.Evidence))
	for _, e := range f.Evidence {
		ev = append(ev, fitment.Evidence{
			Seq:  e.Seq,
			Kind: e.Kind,
		})
	}
	cp := *f
	cp.RecordedBy = ""
	cp.Evidence = ev
	cp.Revisions = nil
	cp.Metadata = nil
	return &cp
}

// ListFitment: GET /v1/fitment?vehicleId=&productId=&verdict= — at least one of
// vehicleId and productId. Ordered by id.
func ListFitment(c *zip.Ctx) error {
	vehicleId := firstQuery(c, "vehicleId", "vehicle_id")
	productId := firstQuery(c, "productId", "product_id")
	verdict := strings.TrimSpace(c.Query("verdict"))
	if vehicleId == "" && productId == "" {
		return http.Fail(c, 400, "vehicleId or productId is required", errors.New("unbounded list"))
	}
	if verdict != "" && !fitment.ValidVerdict(verdict) {
		return http.Fail(c, 400, "verdict must be one of "+strings.Join(fitment.Verdicts, ", "), errors.New("bad verdict"))
	}
	db := store(c)
	if productId != "" {
		productId = canonicalProduct(db, productId)
	}
	isPublic := middleware.IsPublicStorefront(c)
	var rows []*fitment.Fitment
	var err error
	if vehicleId != "" {
		rows, err = fitment.ForVehicle(db, vehicleId, verdict)
	} else {
		rows, err = fitment.ForProduct(db, productId)
	}
	if err != nil {
		return http.Fail(c, 500, "Failed to list fitment", err)
	}
	visCache := map[string]bool{}
	out := make([]*fitment.Fitment, 0, len(rows))
	for _, f := range rows {
		if (productId == "" || f.ProductId == productId) && (verdict == "" || f.Verdict == verdict) {
			if isPublic {
				vis, ok := visCache[f.ProductId]
				if !ok {
					vis = isPublicProduct(db, f.ProductId)
					visCache[f.ProductId] = vis
				}
				if !vis {
					continue
				}
				out = append(out, publicFitmentView(f))
				continue
			}
			out = append(out, f)
		}
	}
	return http.Render(c, 200, out)
}

// GetFitment: GET /v1/fitment/:id, with its evidence and revisions.
func GetFitment(c *zip.Ctx) error {
	f, err := fitment.Get(store(c), c.Param("fitmentid"))
	if err != nil {
		return refuse(c, "Get fitment", err)
	}
	return http.Render(c, 200, f)
}

// AddEvidence: POST /v1/fitment/:id/evidence {"kind","source","note"}. Appends;
// there is no route that edits or removes an item.
func AddEvidence(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	var e fitment.Evidence
	if err := json.DecodeBytes(c.Body(), &e); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	f, err := fitment.AddEvidence(store(c), c.Param("fitmentid"), e, recorder(c), time.Now())
	if err != nil {
		return refuse(c, "Add evidence", err)
	}
	return http.Render(c, 201, f)
}

// Assess: POST /v1/fitment/:id/assess {"verdict","conditions","note"}. Records a
// new verdict, checked against the evidence held; the old one stays in revisions.
func Assess(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	var in struct {
		Verdict    string `json:"verdict"`
		Conditions string `json:"conditions"`
		Note       string `json:"note"`
	}
	if err := json.DecodeBytes(c.Body(), &in); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	f, err := fitment.Assess(store(c), c.Param("fitmentid"), in.Verdict, in.Conditions, in.Note, recorder(c), time.Now())
	if err != nil {
		return refuse(c, "Assess fitment", err)
	}
	return http.Render(c, 200, f)
}

// EligibleResponse is what GET /v1/fitment/eligible answers.
type EligibleResponse struct {
	VehicleId      string           `json:"vehicleId"`
	IncludeUnknown bool             `json:"includeUnknown"`
	Count          int              `json:"count"`
	Items          []fitment.Row    `json:"items"`
	Vehicle        *vehicle.Vehicle `json:"vehicle"`
}

// Eligible: GET /v1/fitment/eligible?vehicle=<id>[&includeUnknown=true].
//
// The products and variants that may be offered for the vehicle: verified and
// conditional (with their conditions), never incompatible, unknown only when
// asked for. It reads verdicts and nothing else — rank or search the result,
// never the other way round. A vehicle that is not this org's is 404.
func Eligible(c *zip.Ctx) error {
	vehicleId := firstQuery(c, "vehicle", "vehicle_id")
	if vehicleId == "" {
		return http.Fail(c, 400, "vehicle is required", errors.New("missing vehicle"))
	}
	include := false
	if v := firstQuery(c, "includeUnknown", "include_unknown"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return http.Fail(c, 400, "includeUnknown must be true or false", err)
		}
		include = b
	}
	db := store(c)
	v, err := vehicle.Get(db, vehicleId)
	if err != nil {
		return refuse(c, "Eligibility", err)
	}
	items, err := fitment.EligibleFor(db, v.Id(), include)
	if err != nil {
		return http.Fail(c, 500, "Failed to read fitment", err)
	}
	if middleware.IsPublicStorefront(c) && len(items) > 0 {
		visCache := map[string]bool{}
		filtered := make([]fitment.Row, 0, len(items))
		for _, it := range items {
			vis, ok := visCache[it.ProductId]
			if !ok {
				vis = isPublicProduct(db, it.ProductId)
				visCache[it.ProductId] = vis
			}
			if vis {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	return http.Render(c, 200, EligibleResponse{
		VehicleId: v.Id(), IncludeUnknown: include, Count: len(items), Items: items, Vehicle: v,
	})
}

// VerdictResponse is what GET /v1/fitment/verdict answers.
type VerdictResponse struct {
	VehicleId  string `json:"vehicleId"`
	ProductId  string `json:"productId"`
	VariantId  string `json:"variantId,omitempty"`
	Verdict    string `json:"verdict"`
	Conditions string `json:"conditions,omitempty"`
	// FitmentId is the row that answered; empty when none did and the verdict is
	// the default, unknown.
	FitmentId string `json:"fitmentId,omitempty"`
	Evidence  int    `json:"evidence"`
}

// Verdict: GET /v1/fitment/verdict?vehicle=&product=[&variant=] — does this part
// fit this car. The variant's own row answers if it has one, else the product's,
// else the verdict is unknown.
func Verdict(c *zip.Ctx) error {
	vehicleId := firstQuery(c, "vehicle", "vehicle_id")
	productId := firstQuery(c, "product", "product_id")
	variantId := firstQuery(c, "variant", "variant_id")
	if vehicleId == "" || productId == "" {
		return http.Fail(c, 400, "vehicle and product are required", errors.New("missing parameter"))
	}
	db := store(c)
	if _, err := vehicle.Get(db, vehicleId); err != nil {
		return refuse(c, "Verdict", err)
	}
	// Ask under the canonical ids. The product resolves on its own, so a variant
	// that does not resolve still falls back to the product's row; an id nothing
	// resolves has no rows and answers unknown.
	productId = canonicalProduct(db, productId)
	if middleware.IsPublicStorefront(c) && !isPublicProduct(db, productId) {
		return http.Fail(c, 404, "Product not found", errors.New("unpublished product"))
	}
	fits, err := fitment.ForVehicle(db, vehicleId, "")
	if err != nil {
		return http.Fail(c, 500, "Failed to read fitment", err)
	}
	rows := make([]fitment.Row, len(fits))
	for i, f := range fits {
		rows[i] = f.Row()
	}
	if pid, vid, err := resolve(db, productId, variantId); err == nil {
		productId, variantId = pid, vid
	}
	r, found := fitment.Resolve(rows, productId, variantId)
	out := VerdictResponse{
		VehicleId: vehicleId, ProductId: productId, VariantId: variantId,
		Verdict: r.Verdict, Conditions: r.Conditions, Evidence: r.Evidence,
	}
	if found {
		out.FitmentId = r.ID
	}
	return http.Render(c, 200, out)
}
