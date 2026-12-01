package fulfillment

import (
	"net/http"
	"testing"

	"github.com/hanzoai/commerce/util/test/ae"
)

// An order the retail checkout placed ships through retail.Service.Fulfil, which
// keys its parcels by its own line ids and moves the stock. This route counts
// lines by position and moves none, so a retail order shipped there would pass
// the cap a second time for goods already gone: it is refused, nothing written.
func TestShipment_RetailOrderIsRefused(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	o := seedOrder(t, "acme")
	o.Metadata["retail"] = `{"stage":"paid"}`
	if err := o.Update(); err != nil {
		t.Fatalf("mark retail: %v", err)
	}

	app := shipmentApp("acme", true)
	code, b := send(t, app, "/orders/"+o.Id()+"/shipments", parcel("p1", item("0", 1)))
	if code != http.StatusConflict {
		t.Fatalf("shipment of a retail order = %d, want 409: %s", code, b)
	}
	if got := parcelsOf(t, "acme", o.Id()); len(got) != 0 {
		t.Fatalf("parcels written for a retail order: %d", len(got))
	}
}
