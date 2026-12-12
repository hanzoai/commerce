package store

import (
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/types/fulfillment"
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
