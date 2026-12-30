package order

import (
	"net/http"
	"strings"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/zipclient"
)

// What a checkout saw happen is not a field anybody edits.
func TestPatchCannotSetTheCheckoutState(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	org := organization.New(datastore.New(ctx))
	org.Name = "patchshop"
	if err := org.Create(); err != nil {
		t.Fatal(err)
	}
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	o := order.New(db)
	o.Currency = "eur"
	o.Metadata = map[string]any{"_checkout": "pending", "note": "a"}
	if err := o.Create(); err != nil {
		t.Fatal(err)
	}

	cl := zipclient.New(ctx)
	cl.Router.Use(zip.H(func(c *zip.Ctx) error {
		c.Locals("organization", org)
		return c.Next()
	}))
	cl.Router.Raw(http.MethodPatch, "/order/:orderid", Patch)

	body := `{"paymentStatus":"paid","paid":500,"metadata":{"_checkout":"confirmed","_pi":"pi_x","retail":"{}","note":"b"}}`
	resp, err := cl.App().Test(cl.NewRequest(http.MethodPatch, "/order/"+o.Id(), strings.NewReader(body)))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("patch: %v %v", resp, err)
	}
	got := order.New(db)
	if err := got.GetById(o.Id()); err != nil {
		t.Fatal(err)
	}
	m := got.Metadata
	if got.PaymentStatus != payment.Unpaid || got.Paid != 0 || m["_checkout"] != "pending" || m["_pi"] != nil || m["retail"] != nil {
		t.Errorf("payment state was edited: %s %d %v", got.PaymentStatus, got.Paid, m)
	}
	if m["note"] != "b" {
		t.Errorf("the merchant's own metadata was not: %v", m)
	}
}
