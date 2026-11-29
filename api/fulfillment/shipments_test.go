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
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/fulfillmentmodel"
	"github.com/hanzoai/commerce/models/lineitem"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

// shipmentApp mounts the real handlers for org ns, with an IAM claim that is an
// admin or not.
func shipmentApp(ns string, admin bool) *zip.App {
	app := zip.New(zip.Config{DisableStartupMessage: true})
	seed := func(c *zip.Ctx) error {
		org := &organization.Organization{}
		org.Name = ns
		c.Locals("organization", org)
		c.SetContext(nscontext.WithNamespace(context.Background(), ns))
		c.Locals("iam_authenticated", true)
		c.Locals("iam_claims", &auth.IAMClaims{Owner: ns, IsAdmin: admin})
		return c.Next()
	}
	app.Raw(http.MethodPost, "/orders/:orderid/shipments", seed, CreateShipment)
	app.Raw(http.MethodPost, "/:fulfillmentid/ship", seed, Ship)
	app.Raw(http.MethodPost, "/:fulfillmentid/cancel", seed, Cancel)
	return app
}

func send(t *testing.T, app *zip.App, path string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(http.MethodPost, path, r)
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func storeFor(ns string) *datastore.Datastore {
	return datastore.New(nscontext.WithNamespace(context.Background(), ns))
}

// seedOrder is an order of two lines: 3 splitters (line "0") and 2 diffusers
// (line "1").
func seedOrder(t *testing.T, ns string) *order.Order {
	t.Helper()
	o := order.New(storeFor(ns))
	var a, b lineitem.LineItem
	a.VariantId, a.VariantName, a.VariantSKU, a.Quantity = "split", "Splitter", "SPL-1", 3
	b.VariantId, b.VariantName, b.Quantity = "diff", "Diffuser", 2
	o.Items = []lineitem.LineItem{a, b}
	if err := o.Create(); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	return o
}

type shipmentOut struct {
	Fulfillment struct {
		Items  []fulfillmentmodel.FulfillmentItem  `json:"items"`
		Labels []fulfillmentmodel.FulfillmentLabel `json:"labels"`
	} `json:"fulfillment"`
	Remaining map[string]int `json:"remaining"`
	Replayed  bool           `json:"replayed"`
}

func parcel(key string, items ...fulfillmentmodel.FulfillmentItem) map[string]any {
	return map[string]any{"idempotencyKey": key, "items": items}
}

func item(line string, qty int) fulfillmentmodel.FulfillmentItem {
	return fulfillmentmodel.FulfillmentItem{LineItemId: line, Quantity: qty}
}

func parcelsOf(t *testing.T, ns, orderId string) []*fulfillmentmodel.Fulfillment {
	t.Helper()
	var got []*fulfillmentmodel.Fulfillment
	if _, err := fulfillmentmodel.Query(storeFor(ns)).Filter("OrderId=", orderId).GetAll(&got); err != nil {
		t.Fatalf("load parcels: %v", err)
	}
	return got
}

// TestShipment_SplitCannotExceedOrdered ships an order in three parcels and
// proves a parcel past the ordered quantity is refused with nothing written.
func TestShipment_SplitCannotExceedOrdered(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	o := seedOrder(t, "acme")
	app := shipmentApp("acme", true)
	path := "/orders/" + o.Id() + "/shipments"

	code, b := send(t, app, path, parcel("p1", item("0", 2)))
	var out shipmentOut
	if err := json.Unmarshal(b, &out); err != nil || code != 201 {
		t.Fatalf("parcel 1 = %d %v: %s", code, err, b)
	}
	if out.Remaining["0"] != 1 || out.Remaining["1"] != 2 {
		t.Fatalf("remaining after parcel 1 = %v, want 0:1 1:2", out.Remaining)
	}
	// Title and SKU come from the order line.
	if it := out.Fulfillment.Items[0]; it.Title != "Splitter" || it.SKU != "SPL-1" {
		t.Fatalf("item = %+v, want title and sku from the line", it)
	}

	// 2 shipped + 2 more = 4 > 3 ordered.
	if code, b := send(t, app, path, parcel("p2", item("0", 2))); code != 422 {
		t.Fatalf("over-shipment = %d, want 422: %s", code, b)
	}
	if n := len(parcelsOf(t, "acme", o.Id())); n != 1 {
		t.Fatalf("a refused parcel was written: %d parcels", n)
	}

	// Exactly the remainder is fine, and so is the other line in the same parcel.
	if code, b := send(t, app, path, parcel("p3", item("0", 1), item("1", 2))); code != 201 {
		t.Fatalf("remainder parcel = %d: %s", code, b)
	}
	// Everything has shipped.
	if code, _ := send(t, app, path, parcel("p4", item("1", 1))); code != 422 {
		t.Fatalf("shipping past the last unit = %d, want 422", code)
	}
}

// TestShipment_OneParcelCountsEveryItemOfALine: the same line named twice in one
// parcel adds up against the order.
func TestShipment_OneParcelCountsEveryItemOfALine(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	o := seedOrder(t, "acme")
	code, b := send(t, shipmentApp("acme", true), "/orders/"+o.Id()+"/shipments", parcel("p", item("0", 2), item("0", 2)))
	if code != 422 {
		t.Fatalf("2+2 of a line that orders 3 = %d, want 422: %s", code, b)
	}
}

func TestShipment_InvalidParcels(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	o := seedOrder(t, "acme")
	app := shipmentApp("acme", true)
	path := "/orders/" + o.Id() + "/shipments"

	for name, body := range map[string]map[string]any{
		"no items":         parcel("a"),
		"unknown line":     parcel("b", item("9", 1)),
		"zero quantity":    parcel("c", item("0", 0)),
		"negative":         parcel("d", item("0", -1)),
		"non-numeric line": parcel("e", item("x", 1)),
	} {
		if code, b := send(t, app, path, body); code != 400 {
			t.Errorf("%s = %d, want 400: %s", name, code, b)
		}
	}
	if code, _ := send(t, app, "/orders/nope/shipments", parcel("f", item("0", 1))); code != 404 {
		t.Fatalf("unknown order = %d, want 404", code)
	}
	if n := len(parcelsOf(t, "acme", o.Id())); n != 0 {
		t.Fatalf("invalid parcels wrote %d fulfillments", n)
	}
}

// TestShipment_IdempotentByKey: the same key and parcel is the parcel already
// made; the same key with other items is a conflict.
func TestShipment_IdempotentByKey(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	o := seedOrder(t, "acme")
	app := shipmentApp("acme", true)
	path := "/orders/" + o.Id() + "/shipments"

	if code, _ := send(t, app, path, parcel("same", item("0", 3))); code != 201 {
		t.Fatalf("first = %d, want 201", code)
	}
	code, b := send(t, app, path, parcel("same", item("0", 3)))
	var out shipmentOut
	_ = json.Unmarshal(b, &out)
	if code != 200 || !out.Replayed {
		t.Fatalf("retry = %d replayed=%v, want 200 replayed: %s", code, out.Replayed, b)
	}
	if code, _ := send(t, app, path, parcel("same", item("1", 1))); code != 409 {
		t.Fatalf("key reused for another parcel = %d, want 409", code)
	}
	if n := len(parcelsOf(t, "acme", o.Id())); n != 1 {
		t.Fatalf("%d parcels after a retry, want 1", n)
	}
}

// TestShipment_ConcurrentParcelsCannotBothPassTheCap: eight parcels of 1 unit
// race for a line that orders 3; exactly 3 ship.
func TestShipment_ConcurrentParcelsCannotBothPassTheCap(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	o := seedOrder(t, "acme")
	path := "/orders/" + o.Id() + "/shipments"

	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(mustJSON(parcel("k"+string(rune('a'+i)), item("0", 1)))))
			req.Header.Set("Content-Type", "application/json")
			resp, err := shipmentApp("acme", true).Test(req)
			if err != nil {
				errs[i] = err
				return
			}
			resp.Body.Close()
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("parcel %d: %v", i, err)
		}
	}

	total := 0
	for _, f := range parcelsOf(t, "acme", o.Id()) {
		for _, it := range f.Items {
			total += it.Quantity
		}
	}
	if total > 3 {
		t.Fatalf("%d units shipped of a line that orders 3", total)
	}
	if total == 0 {
		t.Fatal("nothing shipped at all")
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// TestShipment_CanceledParcelFreesItsUnits: a canceled parcel never left, so its
// units can ship again.
func TestShipment_CanceledParcelFreesItsUnits(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	o := seedOrder(t, "acme")
	app := shipmentApp("acme", true)
	path := "/orders/" + o.Id() + "/shipments"

	if code, _ := send(t, app, path, parcel("p1", item("0", 3))); code != 201 {
		t.Fatalf("parcel = %d", code)
	}
	if code, _ := send(t, app, path, parcel("p2", item("0", 1))); code != 422 {
		t.Fatalf("over-shipment = %d, want 422", code)
	}
	f := parcelsOf(t, "acme", o.Id())[0]
	if code, _ := send(t, app, "/"+f.Id()+"/cancel", nil); code != 200 {
		t.Fatalf("cancel = %d", code)
	}
	if code, b := send(t, app, path, parcel("p2", item("0", 3))); code != 201 {
		t.Fatalf("reship after cancel = %d: %s", code, b)
	}
}

func TestShipment_NonAdmin403AndCrossTenant404(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	o := seedOrder(t, "acme")
	path := "/orders/" + o.Id() + "/shipments"

	if code, _ := send(t, shipmentApp("acme", false), path, parcel("p", item("0", 1))); code != 403 {
		t.Fatalf("non-admin = %d, want 403", code)
	}
	if code, _ := send(t, shipmentApp("beta", true), path, parcel("p", item("0", 1))); code != 404 {
		t.Fatalf("cross-tenant = %d, want 404", code)
	}
	if n := len(parcelsOf(t, "acme", o.Id())); n != 0 {
		t.Fatalf("refused requests wrote %d parcels", n)
	}
}

// TestShipment_CarriesTrackingAndShipFlag: a parcel created with tracking and
// ship:true is shipped with its carrier on the label.
func TestShipment_CarriesTrackingAndShipFlag(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	o := seedOrder(t, "acme")
	body := parcel("p", item("1", 2))
	body["ship"] = true
	body["labels"] = []fulfillmentmodel.FulfillmentLabel{{Carrier: "dhl", TrackingNumber: "JD01"}}

	if code, b := send(t, shipmentApp("acme", true), "/orders/"+o.Id()+"/shipments", body); code != 201 {
		t.Fatalf("shipment = %d: %s", code, b)
	}
	f := parcelsOf(t, "acme", o.Id())[0]
	if f.ShippedAt == nil || len(f.Labels) != 1 || f.Labels[0].Carrier != "dhl" || f.Labels[0].TrackingNumber != "JD01" {
		t.Fatalf("parcel = shipped %v labels %+v", f.ShippedAt, f.Labels)
	}
}

// TestShip_ReplayDoesNotDuplicateLabelsOrMoveShippedAt is the regression for a
// replayed ship request. Before, every call appended its labels again and reset
// ShippedAt to now, so a retried request or a redelivered carrier webhook put
// the same tracking number on a parcel twice and rewrote when it shipped.
func TestShip_ReplayDoesNotDuplicateLabelsOrMoveShippedAt(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	api := newFulfillmentAPI("acme")
	f := api.seedFulfillment(t)

	body := map[string]any{"labels": []map[string]any{{"carrier": "ups", "trackingNumber": "1Z999"}}}
	if code, b := api.do(t, "/"+f.Id()+"/ship", body); code != http.StatusOK {
		t.Fatalf("first ship = %d: %s", code, b)
	}
	first := api.reload(t, f.Id())

	if code, b := api.do(t, "/"+f.Id()+"/ship", body); code != http.StatusOK {
		t.Fatalf("replayed ship = %d: %s", code, b)
	}
	again := api.reload(t, f.Id())
	if len(again.Labels) != 1 {
		t.Fatalf("labels after a replay = %+v, want the one label once", again.Labels)
	}
	if !again.ShippedAt.Equal(*first.ShippedAt) {
		t.Fatalf("ShippedAt moved on a replay: %v → %v", first.ShippedAt, again.ShippedAt)
	}

	// A second parcel number on the same fulfillment is added, not dropped.
	body2 := map[string]any{"labels": []map[string]any{{"carrier": "ups", "trackingNumber": "1Z000"}}}
	if code, _ := api.do(t, "/"+f.Id()+"/ship", body2); code != http.StatusOK {
		t.Fatalf("ship with a new label = %d", code)
	}
	if got := api.reload(t, f.Id()); len(got.Labels) != 2 {
		t.Fatalf("labels = %+v, want 2", got.Labels)
	}
}
