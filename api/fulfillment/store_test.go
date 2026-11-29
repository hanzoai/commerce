package fulfillment

import (
	"context"
	"net/http"
	"testing"

	"github.com/hanzoai/commerce/datastore"
	dbpkg "github.com/hanzoai/commerce/db"
	"github.com/hanzoai/commerce/models/fulfillmentmodel"
	"github.com/hanzoai/commerce/models/lineitem"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

// TestShipCancel_NonAdmin403: ship and cancel change what a customer is told and
// what stock is freed, so they are admin-gated like the shipment route.
func TestShipCancel_NonAdmin403(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	api := newFulfillmentAPI("acme")
	f := api.seedFulfillment(t)
	app := shipmentApp("acme", false)

	if code, _ := send(t, app, "/"+f.Id()+"/ship", nil); code != http.StatusForbidden {
		t.Fatalf("non-admin ship = %d, want 403", code)
	}
	if code, _ := send(t, app, "/"+f.Id()+"/cancel", nil); code != http.StatusForbidden {
		t.Fatalf("non-admin cancel = %d, want 403", code)
	}
	got := api.reload(t, f.Id())
	if got.ShippedAt != nil || got.CanceledAt != nil {
		t.Fatal("a refused request changed the fulfillment")
	}
}

// TestMergeLabels: a label is the same parcel when its tracking number is, the
// carrier's spelling aside; with no number its label URL names it; with neither
// it names nothing and is dropped.
func TestMergeLabels(t *testing.T) {
	type labels = []fulfillmentmodel.FulfillmentLabel
	l := func(carrier, number, labelURL string) fulfillmentmodel.FulfillmentLabel {
		return fulfillmentmodel.FulfillmentLabel{Carrier: carrier, TrackingNumber: number, LabelUrl: labelURL}
	}
	cases := []struct {
		name      string
		have, add labels
		want      int
		added     bool
	}{
		{"new number", labels{l("ups", "1Z", "")}, labels{l("ups", "2Z", "")}, 2, true},
		{"same number", labels{l("ups", "1Z", "")}, labels{l("ups", "1Z", "")}, 1, false},
		{"same number, carrier spelled differently", labels{l("UPS", "1Z", "")}, labels{l("ups", "1Z", "")}, 1, false},
		{"same number, no carrier the second time", labels{l("ups", "1Z", "")}, labels{l("", "1Z", "")}, 1, false},
		{"no number, same label url", labels{l("", "", "https://x/a.pdf")}, labels{l("", "", "https://x/a.pdf")}, 1, false},
		{"no number, other label url", labels{l("", "", "https://x/a.pdf")}, labels{l("", "", "https://x/b.pdf")}, 2, true},
		{"number and url are different keys", labels{l("", "", "https://x/a.pdf")}, labels{l("", "1Z", "")}, 2, true},
		{"neither: dropped", nil, labels{l("ups", "", "")}, 0, false},
		{"duplicates inside one request", nil, labels{l("", "1Z", ""), l("", "1Z", "")}, 1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, added := mergeLabels(c.have, c.add)
			if len(got) != c.want || added != c.added {
				t.Fatalf("mergeLabels = %d labels added=%v, want %d / %v", len(got), added, c.want, c.added)
			}
		})
	}
}

// TestHandlersUseThePerOrgStore: with the per-org resolver installed, orders and
// CRUD-made fulfillments live in the org's own store, never the shared default.
// Ship, Cancel and CreateShipment must read and write that store; built on the
// default store they cannot find the order (404) and a parcel they wrote would be
// invisible to the org's CRUD reads.
func TestHandlersUseThePerOrgStore(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()

	cfg := dbpkg.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.EnableVectorSearch = false
	cfg.EnableDatastore = false
	mgr, err := dbpkg.NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	datastore.SetOrgDBResolver(mgr.Org)
	t.Cleanup(func() { mgr.Close() })
	// Cleanups run last-in first-out: the resolver is removed before its manager
	// closes. Nothing installed one before this test.
	t.Cleanup(func() { datastore.SetOrgDBResolver(nil) })

	ctx := nscontext.WithNamespace(context.Background(), "acme")
	orgStore := datastore.NewNamespaced(ctx)
	sharedStore := datastore.New(ctx)
	if orgStore.DB() == sharedStore.DB() {
		t.Fatal("the org store is the shared store: the test proves nothing")
	}

	o := order.New(orgStore)
	var a lineitem.LineItem
	a.VariantId, a.Quantity = "split", 3
	o.Items = []lineitem.LineItem{a}
	if err := o.Create(); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	f := fulfillmentmodel.New(orgStore)
	f.OrderId = o.Id()
	if err := f.Create(); err != nil {
		t.Fatalf("seed fulfillment: %v", err)
	}
	// A shipped parcel cannot be canceled (CheckCancel), so cancel reaches the
	// org store through a second, unshipped one.
	g := fulfillmentmodel.New(orgStore)
	g.OrderId = o.Id()
	if err := g.Create(); err != nil {
		t.Fatalf("seed fulfillment: %v", err)
	}

	app := shipmentApp("acme", true)
	if code, b := send(t, app, "/orders/"+o.Id()+"/shipments", parcel("p", item("0", 1))); code != 201 {
		t.Fatalf("shipment of an order in the org store = %d: %s", code, b)
	}
	if code, b := send(t, app, "/"+f.Id()+"/ship", nil); code != 200 {
		t.Fatalf("ship of a fulfillment in the org store = %d: %s", code, b)
	}
	if code, b := send(t, app, "/"+g.Id()+"/cancel", nil); code != 200 {
		t.Fatalf("cancel of a fulfillment in the org store = %d: %s", code, b)
	}

	var inOrg, inShared []*fulfillmentmodel.Fulfillment
	if _, err := fulfillmentmodel.Query(orgStore).Filter("OrderId=", o.Id()).GetAll(&inOrg); err != nil {
		t.Fatal(err)
	}
	if _, err := fulfillmentmodel.Query(sharedStore).Filter("OrderId=", o.Id()).GetAll(&inShared); err != nil {
		t.Fatal(err)
	}
	if len(inOrg) != 3 || len(inShared) != 0 {
		t.Fatalf("parcels: %d in the org store, %d in the shared store, want 3 and 0", len(inOrg), len(inShared))
	}
}
