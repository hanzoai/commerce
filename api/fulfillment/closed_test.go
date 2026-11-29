package fulfillment

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/auth"
	"github.com/hanzoai/commerce/models/fulfillmentmodel"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/util/bit"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/permission"
	"github.com/hanzoai/commerce/util/test/ae"
)

// routedApp mounts the real Route, CRUD included, as an admin of org ns.
func routedApp(ns string) *zip.App {
	app := zip.New(zip.Config{DisableStartupMessage: true})
	seed := func(c *zip.Ctx) error {
		org := &organization.Organization{}
		org.Name = ns
		c.Locals("organization", org)
		c.SetContext(nscontext.WithNamespace(context.Background(), ns))
		c.Locals("iam_authenticated", true)
		c.Locals("iam_claims", &auth.IAMClaims{Owner: ns, IsAdmin: true})
		c.Locals("permissions", bit.Field(permission.Admin|permission.Live))
		return c.Next()
	}
	Route(app.Group("/v1"), seed)
	return app
}

func shippedParcel(t *testing.T, a *fulfillmentAPI) *fulfillmentmodel.Fulfillment {
	t.Helper()
	f := a.seedFulfillment(t)
	if code, b := a.do(t, "/"+f.Id()+"/ship", nil); code != http.StatusOK {
		t.Fatalf("ship = %d: %s", code, b)
	}
	return a.reload(t, f.Id())
}

// A parcel that left cannot be canceled: its units would ship again.
func TestCancel_ShippedParcelRefused(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	a := newFulfillmentAPI("acme")
	f := shippedParcel(t, a)

	if code, b := a.do(t, "/"+f.Id()+"/cancel", nil); code != http.StatusConflict {
		t.Fatalf("cancel of a shipped parcel = %d, want 409: %s", code, b)
	}
	got := a.reload(t, f.Id())
	if got.CanceledAt != nil || got.ShippedAt == nil {
		t.Fatalf("shipped parcel after refused cancel: canceled=%v shipped=%v", got.CanceledAt, got.ShippedAt)
	}
}

// Ship and Cancel race on one parcel: whichever the store accepted first stands,
// and the loser is told so. A 200 from one never ends with the other's mark.
func TestShipAndCancel_RaceNeverContradicts(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	a := newFulfillmentAPI("acme")

	for i := 0; i < 20; i++ {
		f := a.seedFulfillment(t)
		var wg sync.WaitGroup
		var shipCode, cancelCode int
		wg.Add(2)
		go func() { defer wg.Done(); shipCode, _ = a.do(t, "/"+f.Id()+"/ship", nil) }()
		go func() { defer wg.Done(); cancelCode, _ = a.do(t, "/"+f.Id()+"/cancel", nil) }()
		wg.Wait()

		got := a.reload(t, f.Id())
		if got.ShippedAt != nil && got.CanceledAt != nil {
			t.Fatalf("round %d: parcel both shipped and canceled", i)
		}
		if shipCode == http.StatusOK && got.ShippedAt == nil {
			t.Fatalf("round %d: ship answered 200 but the parcel is not shipped (cancel %d)", i, cancelCode)
		}
		if cancelCode == http.StatusOK && got.CanceledAt == nil {
			t.Fatalf("round %d: cancel answered 200 but the parcel is not canceled (ship %d)", i, shipCode)
		}
	}
}

// A parcel is made only by CreateShipment, which checks the order's cap under its
// lease. The generic CRUD would let an admin write items or clear canceledAt.
func TestFulfillmentCRUDWrites_Refused(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	a := newFulfillmentAPI("acme")
	f := a.seedFulfillment(t)
	app := routedApp("acme")

	body := map[string]any{"orderId": "order-1", "items": []map[string]any{{"lineItemId": "0", "quantity": 99}}}
	for _, m := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if code, _ := send2(t, app, m, "/v1/fulfillment/"+f.Id(), body); code != http.StatusMethodNotAllowed {
			t.Fatalf("admin %s fulfillment = %d, want 405", m, code)
		}
	}
	if code, _ := send2(t, app, http.MethodPost, "/v1/fulfillment", body); code != http.StatusMethodNotAllowed {
		t.Fatalf("admin create fulfillment = %d, want 405", code)
	}
	if code, _ := send2(t, app, http.MethodGet, "/v1/fulfillment/"+f.Id(), nil); code != http.StatusOK {
		t.Fatalf("admin read fulfillment = %d, want 200", code)
	}
	if got := a.reload(t, f.Id()); len(got.Items) != 0 {
		t.Fatalf("items written around the shipment lease: %+v", got.Items)
	}
}

func send2(t *testing.T, app *zip.App, method, path string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}
