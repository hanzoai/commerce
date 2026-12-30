package production

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/auth"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/company"
	"hanzo.ai/commerce/models/fulfillmentmodel"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/productionjob"
	"hanzo.ai/commerce/models/supplysource"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/nscontext"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
)

// seed installs the org + IAM claim so middleware.GetOrganization(c) and
// org.Namespaced(c.Context()) resolve to org `ns`'s namespace — the production
// plumbing. admin selects whether the claim passes RequireAdmin.
func seed(ns string, admin bool) zip.Handler {
	return func(c *zip.Ctx) error {
		org := &organization.Organization{}
		org.Name = ns
		c.Locals("organization", org)
		c.SetContext(nscontext.WithNamespace(context.Background(), ns))
		// What TokenRequired resolves on the real chain; the generic CRUD handlers
		// read it before they look at the request.
		perms := bit.Field(0)
		if admin {
			perms = bit.Field(permission.Admin)
		}
		c.Locals("permissions", perms)
		c.Locals("iam_authenticated", true)
		c.Locals("iam_claims", &auth.IAMClaims{Owner: ns, IsAdmin: admin, Subject: c.Header("X-User-Id")})
		return c.Next()
	}
}

// appFor mounts the real handlers for org ns behind the seed.
func appFor(ns string, admin bool) *zip.App {
	app := zip.New(zip.Config{DisableStartupMessage: true})
	s := seed(ns, admin)
	app.Raw(http.MethodPost, "/production/orders/:orderid/jobs", s, PlanOrder)
	app.Raw(http.MethodGet, "/production/board", s, Board)
	app.Raw(http.MethodGet, "/production/orders/:orderid/timeline", s, Timeline)
	app.Raw(http.MethodPost, "/production-job/:productionjobid/transition", s, Transition)
	app.Raw(http.MethodPost, "/production-job/:productionjobid/allocate", s, Allocate)
	return app
}

// routedApp mounts Route itself, the CRUD routes and their gates included, for
// org ns behind the seed.
func routedApp(ns string, admin bool) *zip.App {
	app := zip.New(zip.Config{DisableStartupMessage: true})
	Route(app.Group("/v1"), seed(ns, admin))
	return app
}

// try makes one request and returns what came back. It never touches a
// *testing.T, so a goroutine can use it and report on the test's own goroutine.
func try(app *zip.App, method, path string, body any, hdr map[string]string) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := app.Test(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, nil
}

func call(t *testing.T, app *zip.App, method, path string, body any, hdr map[string]string) (int, []byte) {
	t.Helper()
	code, b, err := try(app, method, path, body, hdr)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return code, b
}

// mkSupplier makes a supplier company in org ns and returns its id.
func mkSupplier(t *testing.T, ns string) string {
	t.Helper()
	co := company.New(dbFor(ns))
	co.Name = "Another workshop"
	co.Supplier = true
	if err := co.Create(); err != nil {
		t.Fatalf("seed supplier: %v", err)
	}
	return co.Id()
}

func dbFor(ns string) *datastore.Datastore {
	return datastore.New(nscontext.WithNamespace(context.Background(), ns))
}

// fixture is an order of two lines, one of a made-to-order variant ("bonnet",
// source from a supplier with a 14-day lead time) and one plain stock line.
type fixture struct {
	order  *order.Order
	source *supplysource.SupplySource
}

func seedFixture(t *testing.T, ns string) fixture {
	t.Helper()
	db := dbFor(ns)

	sup := company.New(db)
	sup.Name = "Workshop"
	sup.Supplier = true
	sup.LeadTimeDays = 14
	if err := sup.Create(); err != nil {
		t.Fatalf("seed supplier: %v", err)
	}
	src := supplysource.New(db)
	src.VariantId = "bonnet"
	src.SupplierId = sup.Id()
	src.SupplierSKU = "WS-BONNET"
	src.MadeToOrder = true
	if err := src.Create(); err != nil {
		t.Fatalf("seed source: %v", err)
	}

	o := order.New(db)
	o.Currency = "usd"
	var made, stock lineitem.LineItem
	made.VariantId, made.VariantName, made.Quantity = "bonnet", "Bonnet", 2
	stock.VariantId, stock.VariantName, stock.Quantity = "sticker", "Sticker", 5
	o.Items = []lineitem.LineItem{made, stock}
	if err := o.Create(); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	return fixture{order: o, source: src}
}

// jobId is the id of the one job an order has, read from the store.
func jobId(t *testing.T, ns, orderId string) string {
	t.Helper()
	jobs, err := loadJobs(dbFor(ns), orderId)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs of order %s = %d err %v, want exactly 1", orderId, len(jobs), err)
	}
	return jobs[0].Id()
}

type planOut struct {
	Created  []productionjob.Job `json:"created"`
	Existing []productionjob.Job `json:"existing"`
}

func plan(t *testing.T, ns string, orderId string, body any) (int, planOut) {
	t.Helper()
	code, b := call(t, appFor(ns, true), http.MethodPost, "/production/orders/"+orderId+"/jobs", body, nil)
	var out planOut
	if code < 300 {
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("decode plan: %v: %s", err, b)
		}
	}
	return code, out
}

type moveOut struct {
	Job      productionjob.Job `json:"job"`
	Replayed bool              `json:"replayed"`
}

func move(t *testing.T, ns string, admin bool, id string, body map[string]any, hdr map[string]string) (int, moveOut) {
	t.Helper()
	code, b := call(t, appFor(ns, admin), http.MethodPost, "/production-job/"+id+"/transition", body, hdr)
	var out moveOut
	if code == 200 {
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("decode move: %v: %s", err, b)
		}
	}
	return code, out
}

// TestPlanOrder_OpensJobsForMadeToOrderLinesOnly: the made-to-order line gets a
// job planned from its supplier; the stock line gets none; planning again is a
// no-op.
func TestPlanOrder_OpensJobsForMadeToOrderLinesOnly(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")

	code, out := plan(t, "acme", fx.order.Id(), nil)
	if code != 201 || len(out.Created) != 1 || len(out.Existing) != 0 {
		t.Fatalf("plan = %d created %d existing %d, want 201 / 1 / 0", code, len(out.Created), len(out.Existing))
	}
	j := out.Created[0]
	if j.LineIndex != 0 || j.VariantId != "bonnet" || j.Quantity != 2 || j.Status != productionjob.StatusQueued {
		t.Fatalf("job = %+v", j)
	}
	if j.SourceId != fx.source.Id() || j.SupplierId != fx.source.SupplierId || j.SupplierSKU != "WS-BONNET" {
		t.Fatalf("job source = %q supplier %q sku %q", j.SourceId, j.SupplierId, j.SupplierSKU)
	}
	// The source states no lead time, so the supplier's 14 days apply.
	if j.LeadTimeDays != 14 || j.ExpectedReadyAt == nil || !j.ExpectedReadyAt.After(time.Now().AddDate(0, 0, 13)) {
		t.Fatalf("lead %d expected %v, want 14 days out", j.LeadTimeDays, j.ExpectedReadyAt)
	}

	code, out = plan(t, "acme", fx.order.Id(), nil)
	if code != 200 || len(out.Created) != 0 || len(out.Existing) != 1 {
		t.Fatalf("second plan = %d created %d existing %d, want 200 / 0 / 1", code, len(out.Created), len(out.Existing))
	}
	jobs, err := loadJobs(dbFor("acme"), fx.order.Id())
	if err != nil || len(jobs) != 1 {
		t.Fatalf("stored jobs = %d err %v, want exactly 1", len(jobs), err)
	}
}

// TestPlanOrder_ConcurrentPlansOpenEachLineOnce: two requests racing to plan one
// order never open a line twice.
func TestPlanOrder_ConcurrentPlansOpenEachLineOnce(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")

	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, errs[i] = try(appFor("acme", true), http.MethodPost, "/production/orders/"+fx.order.Id()+"/jobs", nil, nil)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	jobs, err := loadJobs(dbFor("acme"), fx.order.Id())
	if err != nil || len(jobs) != 1 {
		t.Fatalf("stored jobs = %d err %v, want exactly 1", len(jobs), err)
	}
}

// TestPlanOrder_AllocationAndRefusals: a named source is used when it makes the
// variant; one that does not is refused and opens nothing; a disabled source is
// never picked.
func TestPlanOrder_AllocationAndRefusals(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	db := dbFor("acme")

	second := supplysource.New(db)
	second.VariantId = "bonnet"
	second.SupplierId = mkSupplier(t, "acme")
	second.MadeToOrder = true
	second.LeadTimeDays = 3
	if err := second.Create(); err != nil {
		t.Fatal(err)
	}
	disabled := supplysource.New(db)
	disabled.VariantId = "bonnet"
	disabled.SupplierId = mkSupplier(t, "acme")
	disabled.MadeToOrder = true
	disabled.Disabled = true
	if err := disabled.Create(); err != nil {
		t.Fatal(err)
	}

	bad := map[string]any{"allocations": []map[string]any{{"lineIndex": 0, "sourceId": disabled.Id()}}}
	if code, _ := plan(t, "acme", fx.order.Id(), bad); code != 409 {
		t.Fatalf("plan naming a disabled source = %d, want 409", code)
	}
	if jobs, _ := loadJobs(db, fx.order.Id()); len(jobs) != 0 {
		t.Fatalf("a refused plan opened %d jobs", len(jobs))
	}

	pick := map[string]any{"allocations": []map[string]any{{"lineIndex": 0, "sourceId": second.Id()}}}
	code, out := plan(t, "acme", fx.order.Id(), pick)
	if code != 201 || len(out.Created) != 1 || out.Created[0].SupplierId != second.SupplierId || out.Created[0].LeadTimeDays != 3 {
		t.Fatalf("named allocation = %d %+v", code, out.Created)
	}
}

// TestTransition_WalksTheMachineAndIsIdempotent drives a job over HTTP: a legal
// step applies, a replay (same key, then same state) writes no second event, an
// illegal step is 409, a key reused for another action is 409, and the history
// stays whole.
func TestTransition_WalksTheMachineAndIsIdempotent(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	plan(t, "acme", fx.order.Id(), nil)
	id := jobId(t, "acme", fx.order.Id())

	hdr := map[string]string{"X-User-Id": "ops-7"}
	code, m := move(t, "acme", true, id, map[string]any{"action": "start", "key": "k-start", "note": "confirmed"}, hdr)
	if code != 200 || m.Replayed || m.Job.Status != productionjob.StatusInProduction {
		t.Fatalf("start = %d replayed=%v status=%s", code, m.Replayed, m.Job.Status)
	}
	if len(m.Job.Events) != 1 || m.Job.Events[0].Actor != "ops-7" || m.Job.Events[0].Note != "confirmed" {
		t.Fatalf("events = %+v", m.Job.Events)
	}

	// Same key again: a replay, no new event.
	code, m = move(t, "acme", true, id, map[string]any{"action": "start", "key": "k-start"}, nil)
	if code != 200 || !m.Replayed || len(m.Job.Events) != 1 {
		t.Fatalf("replay by key = %d replayed=%v events=%d", code, m.Replayed, len(m.Job.Events))
	}
	// Same target state, new key, key in the header: still a replay.
	code, m = move(t, "acme", true, id, map[string]any{"action": "start"}, map[string]string{"Idempotency-Key": "other"})
	if code != 200 || !m.Replayed || len(m.Job.Events) != 1 {
		t.Fatalf("replay by state = %d replayed=%v events=%d", code, m.Replayed, len(m.Job.Events))
	}

	// Illegal from in_production.
	if code, _ := move(t, "acme", true, id, map[string]any{"action": "pass_qc"}, nil); code != 409 {
		t.Fatalf("pass_qc from in_production = %d, want 409", code)
	}
	// A key names one request.
	if code, _ := move(t, "acme", true, id, map[string]any{"action": "cancel", "key": "k-start"}, nil); code != 409 {
		t.Fatalf("key reused for another action = %d, want 409", code)
	}
	if code, _ := move(t, "acme", true, id, map[string]any{"action": "teleport"}, nil); code != 400 {
		t.Fatalf("unknown action = %d, want 400", code)
	}

	for _, a := range []string{"submit_qc", "fail_qc", "rework", "submit_qc", "pass_qc"} {
		if code, _ := move(t, "acme", true, id, map[string]any{"action": a}, nil); code != 200 {
			t.Fatalf("%s = %d, want 200", a, code)
		}
	}
	got := productionjob.New(dbFor("acme"))
	if err := got.GetById(id); err != nil {
		t.Fatal(err)
	}
	if got.Status != productionjob.StatusReady || len(got.Events) != 6 {
		t.Fatalf("stored = %s with %d events, want ready with 6", got.Status, len(got.Events))
	}
	for i, e := range got.Events {
		if e.Seq != i+1 {
			t.Fatalf("event %d has seq %d: history is not append-only and ordered", i, e.Seq)
		}
	}
}

// TestTransition_ConcurrentSameKeyAppliesOnce: eight requests with one key, at
// once, write exactly one event — the swap decides, not luck.
func TestTransition_ConcurrentSameKeyAppliesOnce(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	plan(t, "acme", fx.order.Id(), nil)
	id := jobId(t, "acme", fx.order.Id())

	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, errs[i] = try(appFor("acme", true), http.MethodPost, "/production-job/"+id+"/transition",
				map[string]any{"action": "start", "key": "same"}, nil)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}

	got := productionjob.New(dbFor("acme"))
	if err := got.GetById(id); err != nil {
		t.Fatal(err)
	}
	if got.Status != productionjob.StatusInProduction || len(got.Events) != 1 {
		t.Fatalf("after 8 concurrent starts: %s with %d events, want in_production with 1", got.Status, len(got.Events))
	}
}

func TestTransition_NonAdmin_403(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	plan(t, "acme", fx.order.Id(), nil)
	id := jobId(t, "acme", fx.order.Id())

	if code, _ := move(t, "acme", false, id, map[string]any{"action": "start"}, nil); code != 403 {
		t.Fatalf("non-admin transition = %d, want 403", code)
	}
	for _, p := range []struct{ method, path string }{
		{http.MethodGet, "/production/board"},
		{http.MethodGet, "/production/orders/" + fx.order.Id() + "/timeline"},
		{http.MethodPost, "/production/orders/" + fx.order.Id() + "/jobs"},
		{http.MethodPost, "/production-job/" + id + "/allocate"},
	} {
		if code, _ := call(t, appFor("acme", false), p.method, p.path, nil, nil); code != 403 {
			t.Fatalf("non-admin %s %s = %d, want 403", p.method, p.path, code)
		}
	}
	got := productionjob.New(dbFor("acme"))
	_ = got.GetById(id)
	if got.Status != productionjob.StatusQueued {
		t.Fatalf("a refused request moved the job to %s", got.Status)
	}
}

// TestTenantBoundary: org beta cannot see, move, plan or read the timeline of
// org acme's production work, and its board is empty.
func TestTenantBoundary(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	plan(t, "acme", fx.order.Id(), nil)
	id := jobId(t, "acme", fx.order.Id())

	if code, _ := move(t, "beta", true, id, map[string]any{"action": "start"}, nil); code != 404 {
		t.Fatalf("cross-tenant transition = %d, want 404", code)
	}
	if code, _ := plan(t, "beta", fx.order.Id(), nil); code != 404 {
		t.Fatalf("cross-tenant plan = %d, want 404", code)
	}
	if code, _ := call(t, appFor("beta", true), http.MethodGet, "/production/orders/"+fx.order.Id()+"/timeline", nil, nil); code != 404 {
		t.Fatalf("cross-tenant timeline = %d, want 404", code)
	}

	code, b := call(t, appFor("beta", true), http.MethodGet, "/production/board", nil, nil)
	if code != 200 {
		t.Fatalf("beta board = %d", code)
	}
	var board productionjob.Board
	if err := json.Unmarshal(b, &board); err != nil {
		t.Fatal(err)
	}
	if board.Jobs != 0 {
		t.Fatalf("beta's board shows %d of acme's jobs", board.Jobs)
	}

	got := productionjob.New(dbFor("acme"))
	_ = got.GetById(id)
	if got.Status != productionjob.StatusQueued || len(got.Events) != 0 {
		t.Fatalf("a cross-tenant request changed acme's job: %s %d events", got.Status, len(got.Events))
	}
}

// TestBoard_GroupsOpenLinesByState: the view puts each job in its state's
// column, drops shipped and cancelled work, and narrows by supplier.
func TestBoard_GroupsOpenLinesByState(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("acme")

	mk := func(status, supplier string, qty int) *productionjob.Job {
		j := productionjob.New(db)
		j.OrderId = "o"
		j.SupplierId = supplier
		j.Quantity = qty
		j.Status = status
		if err := j.Create(); err != nil {
			t.Fatal(err)
		}
		return j
	}
	mk(productionjob.StatusQueued, "s1", 1)
	mk(productionjob.StatusQueued, "s2", 2)
	mk(productionjob.StatusInProduction, "s1", 4)
	mk(productionjob.StatusQC, "s1", 8)
	mk(productionjob.StatusShipped, "s1", 16)
	mk(productionjob.StatusCancelled, "s1", 32)

	read := func(query string) productionjob.Board {
		code, b := call(t, appFor("acme", true), http.MethodGet, "/production/board"+query, nil, nil)
		if code != 200 {
			t.Fatalf("board%s = %d: %s", query, code, b)
		}
		var board productionjob.Board
		if err := json.Unmarshal(b, &board); err != nil {
			t.Fatal(err)
		}
		return board
	}

	all := read("")
	if all.Jobs != 4 || all.Units != 15 {
		t.Fatalf("board = %d jobs %d units, want 4 / 15 (shipped and cancelled are closed)", all.Jobs, all.Units)
	}
	want := map[string]int{
		productionjob.StatusQueued: 2, productionjob.StatusInProduction: 1, productionjob.StatusQC: 1,
		productionjob.StatusQCFailed: 0, productionjob.StatusReady: 0,
	}
	for _, col := range all.Columns {
		if col.Jobs != want[col.Status] {
			t.Errorf("column %s = %d jobs, want %d", col.Status, col.Jobs, want[col.Status])
		}
	}
	if s1 := read("?supplierId=s1"); s1.Jobs != 3 || s1.Units != 13 {
		t.Fatalf("supplier s1 board = %d jobs %d units, want 3 / 13", s1.Jobs, s1.Units)
	}
}

// TestBoard_OverdueFilter: ?overdue=true keeps the lines past their expected
// ready date.
func TestBoard_OverdueFilter(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("acme")
	past, future := time.Now().AddDate(0, 0, -3), time.Now().AddDate(0, 0, 3)
	for _, due := range []*time.Time{&past, &future} {
		j := productionjob.New(db)
		j.OrderId, j.Quantity, j.Status, j.ExpectedReadyAt = "o", 1, productionjob.StatusInProduction, due
		if err := j.Create(); err != nil {
			t.Fatal(err)
		}
	}
	code, b := call(t, appFor("acme", true), http.MethodGet, "/production/board?overdue=true", nil, nil)
	var board productionjob.Board
	if err := json.Unmarshal(b, &board); err != nil || code != 200 {
		t.Fatalf("board = %d %v", code, err)
	}
	if board.Jobs != 1 || board.Overdue != 1 {
		t.Fatalf("overdue board = %d jobs %d overdue, want 1 / 1", board.Jobs, board.Overdue)
	}
}

// TestAllocate_MovesAQueuedJobOnce: a queued job moves to another source; the
// same request again is a replay; one that has started cannot move.
func TestAllocate_MovesAQueuedJobOnce(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	db := dbFor("acme")
	plan(t, "acme", fx.order.Id(), nil)
	id := jobId(t, "acme", fx.order.Id())

	other := supplysource.New(db)
	other.VariantId = "bonnet"
	other.SupplierId = mkSupplier(t, "acme")
	other.MadeToOrder = true
	other.LeadTimeDays = 5
	if err := other.Create(); err != nil {
		t.Fatal(err)
	}

	allocate := func(src string) (int, moveOut) {
		code, b := call(t, appFor("acme", true), http.MethodPost, "/production-job/"+id+"/allocate", map[string]any{"sourceId": src}, nil)
		var m moveOut
		if code == 200 {
			_ = json.Unmarshal(b, &m)
		}
		return code, m
	}
	code, m := allocate(other.Id())
	if code != 200 || m.Replayed || m.Job.SupplierId != other.SupplierId || m.Job.LeadTimeDays != 5 {
		t.Fatalf("allocate = %d %+v", code, m)
	}
	if code, m = allocate(other.Id()); code != 200 || !m.Replayed || len(m.Job.Events) != 1 {
		t.Fatalf("allocate again = %d replayed=%v events=%d", code, m.Replayed, len(m.Job.Events))
	}
	if code, _ := allocate("nope"); code != 404 {
		t.Fatalf("allocate to an unknown source = %d, want 404", code)
	}

	if code, _ := move(t, "acme", true, id, map[string]any{"action": "start"}, nil); code != 200 {
		t.Fatalf("start = %d", code)
	}
	if code, _ := allocate(fx.source.Id()); code != 409 {
		t.Fatalf("allocate after start = %d, want 409", code)
	}
}

// TestTimeline_CustomerAndMerchantViews: production steps and a parcel in one
// list, with nothing internal in the customer's view.
func TestTimeline_CustomerAndMerchantViews(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	plan(t, "acme", fx.order.Id(), nil)
	id := jobId(t, "acme", fx.order.Id())
	if code, _ := move(t, "acme", true, id, map[string]any{"action": "start", "note": "paint booth booked"}, map[string]string{"X-User-Id": "ops-7"}); code != 200 {
		t.Fatalf("start = %d", code)
	}

	shipped := time.Now().Add(time.Hour)
	f := fulfillmentmodel.New(dbFor("acme"))
	f.OrderId = fx.order.Id()
	f.ShippedAt = &shipped
	f.Items = []fulfillmentmodel.FulfillmentItem{{LineItemId: "1", Quantity: 5}}
	f.Labels = []fulfillmentmodel.FulfillmentLabel{{Carrier: "dhl", TrackingNumber: "JD01"}}
	if err := f.Create(); err != nil {
		t.Fatal(err)
	}

	read := func(q string) (int, struct {
		Audience string                `json:"audience"`
		Entries  []productionjob.Entry `json:"entries"`
	}) {
		var tl struct {
			Audience string                `json:"audience"`
			Entries  []productionjob.Entry `json:"entries"`
		}
		code, b := call(t, appFor("acme", true), http.MethodGet, "/production/orders/"+fx.order.Id()+"/timeline"+q, nil, nil)
		if code == 200 {
			_ = json.Unmarshal(b, &tl)
		}
		return code, tl
	}

	code, tl := read("")
	if code != 200 || tl.Audience != "customer" || len(tl.Entries) != 3 {
		t.Fatalf("customer timeline = %d %s %d entries, want 3 (queued, in_production, shipped)", code, tl.Audience, len(tl.Entries))
	}
	for _, e := range tl.Entries {
		if e.Note != "" || e.Actor != "" {
			t.Fatalf("customer view leaks %+v", e)
		}
	}
	if last := tl.Entries[2]; last.Source != productionjob.SourceShipment || len(last.Parcels) != 1 || last.Parcels[0].Carrier != "dhl" {
		t.Fatalf("shipment entry = %+v", last)
	}

	if _, tl = read("?audience=merchant"); tl.Entries[1].Note != "paint booth booked" || tl.Entries[1].Actor != "ops-7" {
		t.Fatalf("merchant entry = %+v", tl.Entries[1])
	}
	if code, _ := read("?audience=public"); code != 400 {
		t.Fatalf("unknown audience = %d, want 400", code)
	}
}

// A test order opens no work.
func TestPlanOrder_SkipsATestOrder(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	f := seedFixture(t, "acme")
	o := order.New(dbFor("acme"))
	if err := o.GetById(f.order.Id()); err != nil {
		t.Fatal(err)
	}
	o.Test = true
	if err := o.Update(); err != nil {
		t.Fatal(err)
	}
	if code, _ := plan(t, "acme", f.order.Id(), nil); code != http.StatusConflict {
		t.Fatalf("got %d, want 409", code)
	}
	if jobs, err := loadJobs(dbFor("acme"), f.order.Id()); err != nil || len(jobs) != 0 {
		t.Fatalf("jobs: %d %v", len(jobs), err)
	}
}
