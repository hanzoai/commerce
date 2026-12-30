package store

import (
	"context"
	"strconv"
	"strings"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/util/json/http"
)

// paidOrder is the order the cart was paid as, on whichever attempt.
func paidOrder(db *datastore.Datastore, car *cart.Cart) (*order.Order, bool) {
	base := "ord_" + strings.TrimPrefix(car.Id(), "cart_") + "_"
	for n := cartAttempt(car); n >= 1; n-- {
		if o, ok := loadOrder(db, base+strconv.Itoa(n)); ok && stateOf(o) == stConfirmed {
			return o, true
		}
	}
	return nil, false
}

// settleCart marks a paid cart as ordered. Once paid it stays finished, whatever
// a stale write or a missed effect left on it.
func settleCart(ctx context.Context, db *datastore.Datastore, car *cart.Cart) {
	if car.Status == cart.Ordered && car.OrderId != "" {
		return
	}
	o, ok := paidOrder(db, car)
	if !ok {
		return
	}
	car.Status, car.OrderId = cart.Ordered, o.Id()
	if err := car.Update(); err != nil {
		log.Error("cart %s: paid order %s not recorded on it: %v", car.Id(), o.Id(), err, ctx)
	}
}

// alreadyOrdered refuses a change to a finished cart and says which order it
// became.
func alreadyOrdered(c *zip.Ctx, db *datastore.Datastore, car *cart.Cart) error {
	if o, ok := loadOrder(db, car.OrderId); ok {
		body := orderEnvelope(o)
		body["message"] = "Cart is already completed"
		return http.Render(c, 409, body)
	}
	return http.Fail(c, 409, "Cart is already completed", nil)
}
