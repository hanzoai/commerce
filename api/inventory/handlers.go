package inventory

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	inventoryModel "hanzo.ai/commerce/models/inventory"
	"hanzo.ai/commerce/models/inventorylevel"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/reservation"
	"hanzo.ai/commerce/models/variantinventorylink"
	"hanzo.ai/commerce/util/json"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/rest"
)

func Route(router *zip.Group, args ...zip.Handler) {
	namespaced := middleware.Namespace()
	// These act on the org's records: they need a principal of the org. Each
	// money or staff action checks its own authority inside.
	principal := middleware.Principal()

	// Inventory Items - standard CRUD
	rest.New(inventoryModel.InventoryItem{}).Route(router, args...)

	// Inventory Levels with stock adjustment endpoint
	levelApi := rest.New(inventorylevel.InventoryLevel{})
	levelApi.POST("/:inventorylevelid/adjust", principal, namespaced, AdjustStock)
	levelApi.Route(router, args...)

	// Reservations
	rest.New(reservation.ReservationItem{}).Route(router, args...)

	// Variant-Inventory Links
	rest.New(variantinventorylink.VariantInventoryLink{}).Route(router, args...)
}

// adjustRequest represents a stock adjustment request body.
type adjustRequest struct {
	StockedQuantity  *int `json:"stockedQuantity"`
	ReservedQuantity *int `json:"reservedQuantity"`
	IncomingQuantity *int `json:"incomingQuantity"`
}

// AdjustStock adjusts StockedQuantity, ReservedQuantity, and/or IncomingQuantity
// on an InventoryLevel by the delta values provided in the request body.
func AdjustStock(c *zip.Ctx) error {
	ctx := c.Context()
	// The organization's own store, as the order core and the REST CRUD open it.
	db := datastore.NewNamespaced(ctx)
	id := c.Param("inventorylevelid")

	// Parse adjustment
	var adj adjustRequest
	if err := json.DecodeBytes(c.Body(), &adj); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}

	// A read-modify-write of a counter other writers also change (order holds
	// reserve and ship stock through the same level) is a swap: it lands only while
	// the level is still the one that was read, else it is read again. A blind
	// Update would write back a stale reserved quantity over a hold made in between.
	var level *inventorylevel.InventoryLevel
	for range mixin.Rounds() {
		level = inventorylevel.New(db)
		if err := level.GetById(id); err != nil {
			return http.Fail(c, 404, "Inventory level not found", err)
		}

		// Compute the post-adjustment values WITHOUT mutating yet, so a rejected
		// oversell leaves the stored level untouched.
		stocked := level.StockedQuantity
		reserved := level.ReservedQuantity
		incoming := level.IncomingQuantity
		if adj.StockedQuantity != nil {
			stocked += *adj.StockedQuantity
		}
		if adj.ReservedQuantity != nil {
			reserved += *adj.ReservedQuantity
		}
		if adj.IncomingQuantity != nil {
			incoming += *adj.IncomingQuantity
		}

		// Oversell guard: available (stocked − reserved) must never go negative.
		// Reserving more than is on hand — or stocking down below what is already
		// reserved — would sell inventory that does not exist. Refuse and DO NOT
		// persist. Incoming/restock (positive stocked) and releasing a reservation
		// (negative reserved) stay allowed because they keep available ≥ 0.
		if stocked-reserved < 0 {
			return http.Fail(c, 409, "insufficient available stock", nil)
		}

		level.StockedQuantity = stocked
		level.ReservedQuantity = reserved
		level.IncomingQuantity = incoming
		// Keep what the level's metadata holds (the stock holds of open orders): it
		// is rewritten from this map on save.
		level.Metadata = level.Meta()

		ok, err := level.Swap()
		if err != nil {
			return http.Fail(c, 500, "Failed to adjust inventory level", err)
		}
		if ok {
			return http.Render(c, 200, level)
		}
	}
	return http.Fail(c, 409, "inventory level changed under repeated reads", nil)
}
