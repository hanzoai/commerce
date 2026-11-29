package production

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hanzoai/commerce/models/company"
	"github.com/hanzoai/commerce/models/productionjob"
	"github.com/hanzoai/commerce/util/test/ae"
)

// TestJobReads_AdminOnly: a job's history carries the shop's notes and who took
// each step. The CRUD reads have no per-kind permission entry, so the admin gate
// in front of them is what keeps an org member or a published storefront token
// from reading it.
func TestJobReads_AdminOnly(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	plan(t, "acme", fx.order.Id(), nil)
	id := jobId(t, "acme", fx.order.Id())
	if code, _ := move(t, "acme", true, id, map[string]any{"action": "start", "note": "supplier short on resin"}, nil); code != 200 {
		t.Fatalf("start = %d", code)
	}

	member := routedApp("acme", false)
	for _, path := range []string{"/v1/production-job/" + id, "/v1/production-job"} {
		code, b := call(t, member, http.MethodGet, path, nil, nil)
		if code != http.StatusForbidden {
			t.Fatalf("non-admin GET %s = %d, want 403", path, code)
		}
		if strings.Contains(string(b), "resin") {
			t.Fatalf("non-admin GET %s leaked a note: %s", path, b)
		}
	}

	code, b := call(t, routedApp("acme", true), http.MethodGet, "/v1/production-job/"+id, nil, nil)
	if code != 200 || !strings.Contains(string(b), "supplier short on resin") {
		t.Fatalf("admin GET job = %d: %s", code, b)
	}
}

// TestJobCRUDWrites_Refused: even an admin cannot write a job around the machine.
func TestJobCRUDWrites_Refused(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	plan(t, "acme", fx.order.Id(), nil)
	id := jobId(t, "acme", fx.order.Id())
	app := routedApp("acme", true)

	for _, m := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if code, _ := call(t, app, m, "/v1/production-job/"+id, map[string]any{"status": "shipped"}, nil); code != http.StatusMethodNotAllowed {
			t.Fatalf("admin %s job = %d, want 405", m, code)
		}
	}
	if code, _ := call(t, app, http.MethodPost, "/v1/production-job", map[string]any{"status": "ready"}, nil); code != http.StatusMethodNotAllowed {
		t.Fatalf("admin create job = %d, want 405", code)
	}
	got := productionjob.New(dbFor("acme"))
	if err := got.GetById(id); err != nil || got.Status != productionjob.StatusQueued {
		t.Fatalf("job after refused writes = %v %s", err, got.Status)
	}
}

// TestSupplySourceCRUD: staff only, and a source names a supplier company.
func TestSupplySourceCRUD(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	supplier := mkSupplier(t, "acme")

	plain := company.New(dbFor("acme"))
	plain.Name = "A customer"
	if err := plain.Create(); err != nil {
		t.Fatal(err)
	}
	body := func(supplierId string) map[string]any {
		return map[string]any{"variantId": "bonnet", "supplierId": supplierId, "madeToOrder": true}
	}

	if code, _ := call(t, routedApp("acme", false), http.MethodPost, "/v1/supply-source", body(supplier), nil); code != http.StatusForbidden {
		t.Fatalf("non-admin create = %d, want 403", code)
	}
	if code, _ := call(t, routedApp("acme", false), http.MethodGet, "/v1/supply-source", nil, nil); code != http.StatusForbidden {
		t.Fatalf("non-admin list = %d, want 403", code)
	}

	admin := routedApp("acme", true)
	if code, b := call(t, admin, http.MethodPost, "/v1/supply-source", body(plain.Id()), nil); code != http.StatusBadRequest {
		t.Fatalf("source naming a non-supplier company = %d, want 400: %s", code, b)
	}
	if code, b := call(t, admin, http.MethodPost, "/v1/supply-source", body("no-such-company"), nil); code != http.StatusBadRequest {
		t.Fatalf("source naming no company = %d, want 400: %s", code, b)
	}
	if code, b := call(t, admin, http.MethodPost, "/v1/supply-source", body(supplier), nil); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("source naming a supplier = %d, want created: %s", code, b)
	}

	// Another org's supplier is not this org's.
	other := mkSupplier(t, "beta")
	if code, _ := call(t, admin, http.MethodPost, "/v1/supply-source", body(other), nil); code != http.StatusBadRequest {
		t.Fatalf("source naming another org's supplier = %d, want 400", code)
	}
}

// TestPlanOrder_RefusesANonSupplierSource: a source that already names a company
// that is no supplier (made before the check, or by import) opens no job.
func TestPlanOrder_RefusesANonSupplierSource(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")

	co := company.New(dbFor("acme"))
	if err := co.GetById(fx.source.SupplierId); err != nil {
		t.Fatal(err)
	}
	co.Supplier = false
	if err := co.Update(); err != nil {
		t.Fatal(err)
	}

	if code, _ := plan(t, "acme", fx.order.Id(), nil); code != http.StatusConflict {
		t.Fatalf("plan through a non-supplier source = %d, want 409", code)
	}
	if jobs, _ := loadJobs(dbFor("acme"), fx.order.Id()); len(jobs) != 0 {
		t.Fatalf("opened %d jobs through a non-supplier source", len(jobs))
	}
}
