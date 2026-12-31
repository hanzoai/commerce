package store

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
)

// StoreShopifyEstimate is Shopify's own figure for a cart with discount codes,
// present on a cart of a store that sells on Shopify and holds a code. The
// cart's own totals never include a discount: Shopify sets the price.
type StoreShopifyEstimate struct {
	// Available is false when Shopify gave no figure; the code is then only
	// known to be sent to its checkout.
	Available bool `json:"available"`
	// Before shipping and any tax added at checkout.
	Subtotal      float64 `json:"subtotal,omitempty"`
	DiscountTotal float64 `json:"discount_total,omitempty"`
	Total         float64 `json:"total,omitempty"`
	CurrencyCode  string  `json:"currency_code,omitempty"`
}

// estimates remembers an answer for the same shop, lines and codes, so that
// reading a basket does not ask Shopify again.
var estimates = struct {
	sync.Mutex
	at map[string]asked
}{at: map[string]asked{}}

type asked struct {
	estimate shopify.Estimate
	until    time.Time
}

const (
	estimateTime = time.Minute
	estimateMany = 1000
)

func shopifyEstimate(ctx context.Context, org *organization.Organization, db *datastore.Datastore, car *cart.Cart, codes []StoreCartPromotionDTO) *StoreShopifyEstimate {
	if len(codes) == 0 || org == nil || car.Status == cart.Ordered {
		return nil
	}
	// Where the shop cannot be read, whether Shopify sells it is not known:
	// answer "no figure", which claims nothing about the code.
	none := &StoreShopifyEstimate{}
	sellers, err := hub.ShopifySellers(ctx, org.Name)
	if err != nil {
		return none
	}
	if len(sellers) == 0 {
		return nil
	}
	if len(sellers) != 1 || sellers[0].Status != hub.StatusActive {
		return none
	}
	src := sellers[0]
	in, _, err := shopifyLines(db, src.SourceId, car)
	if err != nil {
		return none
	}
	in.Country = car.ShippingAddress.Country
	in.DiscountCodes = car.CouponCodes

	key := fmt.Sprintf("%s|%s|%q|%v", src.Shop, in.Country, in.DiscountCodes, in.Lines)
	estimates.Lock()
	kept, ok := estimates.at[key]
	estimates.Unlock()
	if !ok || time.Now().After(kept.until) {
		ask, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		got, err := ShopifyCarts.Estimate(ask, src, in)
		if err != nil {
			log.Warn("shopify estimate for cart %s: %v", car.Id(), err, ctx)
			return none
		}
		kept = asked{got, time.Now().Add(estimateTime)}
		estimates.Lock()
		if len(estimates.at) >= estimateMany {
			clear(estimates.at)
		}
		estimates.at[key] = kept
		estimates.Unlock()
	}

	got := kept.estimate
	for i := range codes {
		if applies, ok := got.Applicable[strings.ToLower(codes[i].Code)]; ok {
			codes[i].Applicable = &applies
		}
	}
	cur := strings.ToLower(got.Currency)
	out := &StoreShopifyEstimate{Available: true, CurrencyCode: cur,
		Subtotal: majorAmount(got.Subtotal, cur), Total: majorAmount(got.Total, cur)}
	// Tax added by Shopify can put the total above the lines; no discount is
	// claimed then.
	if off := got.Subtotal - got.Total; off > 0 {
		out.DiscountTotal = majorAmount(off, cur)
	}
	return out
}
