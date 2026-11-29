// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/taxrate"
	"github.com/hanzoai/commerce/payment/processor"
)

// Limits on one cart, so a request cannot be made to do unbounded work.
const (
	maxLines   = 100
	maxPerLine = 9999
)

// Service is the retail order core. It holds the one thing it does not own, the
// payment processor, and nothing about any request: every call takes its context,
// the organization it acts for and its input, so it can be called from an HTTP
// handler, a protocol adapter or a job alike.
//
// A Service is safe for concurrent use.
type Service struct {
	// Processor takes the payment: the repository's own processor abstraction
	// (payment/processor), whichever processor the host resolved for the org. It
	// is needed by PlaceOrder and Refund, not by Quote, Get or Fulfil.
	Processor processor.PaymentProcessor

	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// scope opens the organization's own store. Every record this core reads or
// writes lives in it, so one organization can never see another's orders, stock
// or prices: there is no other store to read.
func scope(ctx context.Context, org *organization.Organization) (*datastore.Datastore, error) {
	if org == nil || strings.TrimSpace(org.Name) == "" {
		return nil, fmt.Errorf("%w: an organization is required", ErrInvalid)
	}
	return datastore.NewNamespaced(org.Namespaced(ctx)), nil
}

// Quote prices a cart: every line from the catalog, in the market's currency,
// with promotions, tax and shipping, and checks that stock can cover it. It
// writes nothing and holds nothing.
func (s *Service) Quote(ctx context.Context, org *organization.Organization, in QuoteIn) (*Quote, error) {
	db, err := scope(ctx, org)
	if err != nil {
		return nil, err
	}
	return s.quote(db, in)
}

// mergeLines validates the lines and merges those of one variant.
func mergeLines(in []Line) ([]Line, error) {
	if len(in) == 0 {
		return nil, fmt.Errorf("%w: no lines", ErrInvalid)
	}
	var out []Line
	at := map[string]int{}
	for _, l := range in {
		id := strings.TrimSpace(l.VariantID)
		if id == "" {
			return nil, fmt.Errorf("%w: a line has no variantId", ErrInvalid)
		}
		if l.Quantity < 1 {
			return nil, fmt.Errorf("%w: quantity of %s must be at least 1", ErrInvalid, id)
		}
		if i, ok := at[id]; ok {
			out[i].Quantity += l.Quantity
		} else {
			at[id] = len(out)
			out = append(out, Line{VariantID: id, Quantity: l.Quantity})
		}
	}
	if len(out) > maxLines {
		return nil, fmt.Errorf("%w: more than %d lines", ErrInvalid, maxLines)
	}
	for _, l := range out {
		if l.Quantity > maxPerLine {
			return nil, fmt.Errorf("%w: quantity of %s is over %d", ErrInvalid, l.VariantID, maxPerLine)
		}
	}
	return out, nil
}

// taxOf is the tax of base minor units at rate: the part of base that is tax when
// the price includes it, the amount to add to base when it does not. It is exact,
// not floating point: the rate is read as the decimal it was written as (0.0725),
// the product is formed in rationals and rounded half away from zero to a whole
// minor unit. 7.25% of 200 is 14.5, which rounds to 15; a float holds it at 14.499...
func taxOf(base int64, rate float64, inclusive bool) int64 {
	if base <= 0 || rate <= 0 {
		return 0
	}
	r, ok := new(big.Rat).SetString(strconv.FormatFloat(rate, 'f', -1, 64))
	if !ok {
		return 0
	}
	if inclusive {
		// base x r / (1 + r)
		r.Quo(r, new(big.Rat).Add(big.NewRat(1, 1), r))
	}
	x := r.Mul(r, new(big.Rat).SetInt64(base))
	// Half away from zero: floor(x + 1/2) for the positive amounts here.
	x.Add(x, big.NewRat(1, 2))
	return new(big.Int).Quo(x.Num(), x.Denom()).Int64()
}

// quote is Quote on an open store.
func (s *Service) quote(db *datastore.Datastore, in QuoteIn) (*Quote, error) {
	now := s.now()
	lines, err := mergeLines(in.Lines)
	if err != nil {
		return nil, err
	}

	m, err := resolveMarket(db, in.ShippingAddress.Country, in.RegionID)
	if err != nil {
		return nil, err
	}
	country := strings.ToUpper(strings.TrimSpace(in.ShippingAddress.Country))
	province := strings.TrimSpace(in.ShippingAddress.State)

	q := &Quote{
		Currency:     m.code(),
		RegionID:     m.region.Id(),
		Country:      country,
		TaxInclusive: m.taxInclusive,
	}

	for i, l := range lines {
		v, err := variantFor(db, l.VariantID, now)
		if err != nil {
			return nil, err
		}
		unit, err := unitPrice(db, v, m, l.Quantity, now)
		if err != nil {
			return nil, err
		}
		items, err := inventoryItems(db, v.Id())
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			free, err := freeOf(db, item)
			if err != nil {
				return nil, err
			}
			if free < l.Quantity {
				return nil, fmt.Errorf("%w: %s (%d wanted, %d left)", ErrOutOfStock, v.Id(), l.Quantity, free)
			}
		}
		title := strings.TrimSpace(v.Name)
		if title == "" {
			title = v.SKU
		}
		q.Lines = append(q.Lines, QuoteLine{
			LineID:           fmt.Sprintf("l%d", i+1),
			VariantID:        v.Id(),
			ProductID:        v.ProductId,
			SKU:              v.SKU,
			Title:            title,
			Quantity:         l.Quantity,
			UnitCents:        unit,
			ListCents:        unit * int64(l.Quantity),
			InventoryItemIDs: items,
		})
	}

	q.Shipping, err = shippingFor(db, in.ShippingOptionID, country, province, m, now)
	if err != nil {
		return nil, err
	}

	q.Promotions, err = applyPromotions(db, in.PromoCodes, q.Lines, &q.Shipping, m, country, now)
	if err != nil {
		return nil, err
	}

	// Tax. A market that taxes automatically must have a tax region for the
	// destination: a taxable destination is never silently untaxed. A market that
	// does not tax states so, and owes none.
	rate := 0.0
	if m.autoTax {
		r, found, err := taxrate.EffectiveRate(db, country, province)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("%w: %s", ErrNoTaxRegion, country)
		}
		if r < 0 || r > 1 {
			return nil, fmt.Errorf("%w: %s has a rate of %v", ErrNoTaxRegion, country, r)
		}
		rate = r
	}

	for i := range q.Lines {
		l := &q.Lines[i]
		base := l.ListCents - l.DiscountCents
		l.TaxRate = rate
		l.TaxCents = taxOf(base, rate, m.taxInclusive)
		l.TotalCents = base
		if !m.taxInclusive {
			l.TotalCents += l.TaxCents
		}
	}
	q.Shipping.TaxCents = taxOf(q.Shipping.PriceCents-q.Shipping.DiscountCents, rate, m.taxInclusive)

	for _, l := range q.Lines {
		q.SubtotalCents += l.ListCents
		q.DiscountCents += l.DiscountCents
		q.TaxCents += l.TaxCents
	}
	q.ShippingCents = q.Shipping.PriceCents
	q.DiscountCents += q.Shipping.DiscountCents
	q.TaxCents += q.Shipping.TaxCents
	q.TotalCents = q.SubtotalCents - q.DiscountCents + q.ShippingCents
	if !m.taxInclusive {
		q.TotalCents += q.TaxCents
	}
	if q.TotalCents < 0 {
		return nil, fmt.Errorf("%w: the total is negative", ErrInternal)
	}
	return q, nil
}
