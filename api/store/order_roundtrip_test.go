package store

import (
	"testing"

	"hanzo.ai/commerce/util/permission"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/types/fulfillment"
	"net/http"
)

// A read ran the order's Load hook with nil properties, and Load reset every
// default over the stored entity: status, payment status, fulfillment.
func TestOrder_StateSurvivesStorage(t *testing.T) {
	f := checkoutEnv(t, 5)
	db := datastore.NewNamespaced(f.env.carbon.Namespaced(f.env.ctx))
	o := order.New(db)
	o.Currency = currency.EUR
	o.Status = order.Completed
	o.PaymentStatus = payment.Paid
	o.Fulfillment.Status = fulfillment.Tracked
	o.Notifications.Email.Enabled = false
	o.Metadata["k"] = "v"
	if err := o.Create(); err != nil {
		t.Fatal(err)
	}
	for name, load := range map[string]func(*order.Order) error{
		"GetById": func(g *order.Order) error { return g.GetById(o.Id()) },
		"Get":     func(g *order.Order) error { return g.Get(o.Key()) },
	} {
		g := order.New(db)
		if err := load(g); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if g.Status != order.Completed || g.PaymentStatus != payment.Paid ||
			g.Fulfillment.Status != fulfillment.Tracked || g.Notifications.Email.Enabled || g.Metadata["k"] != "v" {
			t.Fatalf("%s lost state: %q %q %q email=%v meta=%v", name, g.Status, g.PaymentStatus,
				g.Fulfillment.Status, g.Notifications.Email.Enabled, g.Metadata)
		}
	}
	// A query returns the same state.
	var got []*order.Order
	if _, err := order.Query(db).Filter("PaymentStatus=", string(payment.Paid)).GetAll(&got); err != nil || len(got) != 1 {
		t.Fatalf("query by payment status: %d %v", len(got), err)
	}
	if got[0].Status != order.Completed {
		t.Fatalf("query lost status: %q", got[0].Status)
	}
}

// What the merchant's screens read for a native order: the payment under the order,
// the order's payment and fulfillment state, after reading it back from storage.
func TestCheckout_MerchantSeesPaymentAndFulfillment(t *testing.T) {
	f := checkoutEnv(t, 5)
	r := f.complete(f.shopper(1), `{"payment_method_id":"pm_card_visa"}`)
	id := r.orderID()
	o := f.order(id)
	if o.PaymentStatus != payment.Paid || o.Status != order.Open || o.Fulfillment.Status != fulfillment.Pending {
		t.Fatalf("order after pay: %q %q %q", o.Status, o.PaymentStatus, o.Fulfillment.Status)
	}
	var pays []*payment.Payment
	if _, err := payment.Query(f.db).Ancestor(o.Key()).GetAll(&pays); err != nil || len(pays) != 1 {
		t.Fatalf("payments of the order: %d %v", len(pays), err)
	}
	if p := pays[0]; p.Status != payment.Paid || p.Amount != o.Total || p.OrderId != id || !p.Captured || p.AmountRefunded != 0 {
		t.Fatalf("payment: %+v", p)
	}
	tok := f.env.carbon.AddToken("ops", permission.Admin)
	if err := f.env.carbon.Update(); err != nil {
		t.Fatal(err)
	}
	h := map[string]string{"Authorization": "Bearer " + tok}
	w := doJSONReq(f.cl, http.MethodPost, "/store/orders/"+id+"/tracking", "carbon.hanzo.app",
		`{"tracking_number":"EZ1","carrier":"An Post"}`, h)
	if w.Code != 200 {
		t.Fatalf("tracking: %d %s", w.Code, w.Body.String())
	}
	o = f.order(id)
	if o.Fulfillment.Status != fulfillment.Tracked || len(o.Fulfillment.Trackings) != 1 || o.Fulfillment.Trackings[0].Number != "EZ1" {
		t.Fatalf("fulfillment: %+v", o.Fulfillment)
	}
}
