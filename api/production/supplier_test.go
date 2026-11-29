package production

import (
	"net/http"
	"testing"

	"github.com/hanzoai/commerce/models/company"
	"github.com/hanzoai/commerce/models/supplysource"
	"github.com/hanzoai/commerce/util/test/ae"
)

// plainCompany makes a company that is not a supplier.
func plainCompany(t *testing.T, ns string) string {
	t.Helper()
	co := company.New(dbFor(ns))
	co.Name = "A customer"
	if err := co.Create(); err != nil {
		t.Fatal(err)
	}
	return co.Id()
}

func storedSupplier(t *testing.T, ns, sourceId string) string {
	t.Helper()
	s := supplysource.New(dbFor(ns))
	if err := s.GetById(sourceId); err != nil {
		t.Fatal(err)
	}
	return s.SupplierId
}

// TestSupplySource_SupplierRequired: a source is made and replaced with a valid
// supplier, and a patch may not blank or spoil it. An omitted supplier on POST or
// PUT, or an explicit empty one on any write, used to be accepted and left a
// source that no job can be planned through.
func TestSupplySource_SupplierRequired(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	app := routedApp("acme", true)
	valid := mkSupplier(t, "acme")
	plain := plainCompany(t, "acme")
	path := "/v1/supply-source/" + fx.source.Id()
	before := fx.source.SupplierId

	refused := []struct {
		name, method, path string
		body               map[string]any
	}{
		{"create without a supplier", http.MethodPost, "/v1/supply-source", map[string]any{"variantId": "x", "madeToOrder": true}},
		{"create with an empty supplier", http.MethodPost, "/v1/supply-source", map[string]any{"variantId": "x", "supplierId": "", "madeToOrder": true}},
		{"put without a supplier", http.MethodPut, path, map[string]any{"variantId": "bonnet", "madeToOrder": true}},
		{"put with an empty supplier", http.MethodPut, path, map[string]any{"variantId": "bonnet", "supplierId": "", "madeToOrder": true}},
		{"put with a non-supplier", http.MethodPut, path, map[string]any{"variantId": "bonnet", "supplierId": plain, "madeToOrder": true}},
		{"patch with an empty supplier", http.MethodPatch, path, map[string]any{"supplierId": ""}},
		{"patch with a non-supplier", http.MethodPatch, path, map[string]any{"supplierId": plain}},
		{"patch with a blank supplier", http.MethodPatch, path, map[string]any{"supplierId": "   "}},
	}
	for _, c := range refused {
		if code, b := call(t, app, c.method, c.path, c.body, nil); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400: %s", c.name, code, b)
		}
	}
	if got := storedSupplier(t, "acme", fx.source.Id()); got != before {
		t.Fatalf("a refused write changed the supplier: %q → %q", before, got)
	}

	// A patch that leaves the supplier alone, and writes that name a valid one, pass.
	for _, c := range []struct {
		name, method string
		body         map[string]any
	}{
		{"patch not touching the supplier", http.MethodPatch, map[string]any{"leadTimeDays": 9}},
		{"patch to another supplier", http.MethodPatch, map[string]any{"supplierId": valid}},
		{"put with a supplier", http.MethodPut, map[string]any{"variantId": "bonnet", "supplierId": valid, "madeToOrder": true}},
	} {
		if code, b := call(t, app, c.method, path, c.body, nil); code == http.StatusBadRequest {
			t.Errorf("%s = 400: %s", c.name, b)
		}
	}
}

// TestPlanOrder_BadSourceDoesNotHideAValidOne: a stale source (its company is not
// a supplier) never wins over a valid one, whatever the order of their ids.
func TestPlanOrder_BadSourceDoesNotHideAValidOne(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme")
	db := dbFor("acme")
	plain := plainCompany(t, "acme")
	for range 6 { // enough that some sort ahead of the valid one
		bad := supplysource.New(db)
		bad.VariantId = "bonnet"
		bad.SupplierId = plain
		bad.MadeToOrder = true
		if err := bad.Create(); err != nil {
			t.Fatal(err)
		}
	}
	code, out := plan(t, "acme", fx.order.Id(), nil)
	if code != 201 || len(out.Created) != 1 || out.Created[0].SourceId != fx.source.Id() {
		t.Fatalf("plan = %d %+v, want one job through the valid source", code, out.Created)
	}
}

// TestPlanOrder_BadLineLeavesNoPartialPlan: when one line cannot be planned the
// order gets no jobs at all, not the lines before it.
func TestPlanOrder_BadLineLeavesNoPartialPlan(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	fx := seedFixture(t, "acme") // line 0 (bonnet) has a valid source
	db := dbFor("acme")

	stale := supplysource.New(db)
	stale.VariantId = "sticker" // line 1
	stale.SupplierId = plainCompany(t, "acme")
	stale.MadeToOrder = true
	if err := stale.Create(); err != nil {
		t.Fatal(err)
	}

	if code, _ := plan(t, "acme", fx.order.Id(), nil); code != http.StatusConflict {
		t.Fatalf("plan with an unusable line = %d, want 409", code)
	}
	if jobs, _ := loadJobs(db, fx.order.Id()); len(jobs) != 0 {
		t.Fatalf("a refused plan left %d jobs", len(jobs))
	}
}

// TestSupplierLead_NotFoundIsNotSupplier: a missing company and a non-supplier
// are the caller's to fix.
func TestSupplierLead_NotFoundIsNotSupplier(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("acme")
	for _, id := range []string{"", "no-such-company", plainCompany(t, "acme")} {
		if _, err := supplierLead(db, id); err != errNotSupplier {
			t.Fatalf("supplierLead(%q) = %v, want errNotSupplier", id, err)
		}
	}
	if n, err := supplierLead(db, mkSupplier(t, "acme")); err != nil || n != 0 {
		t.Fatalf("supplierLead of a supplier = %d %v", n, err)
	}
}
