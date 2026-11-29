// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/geozone"
	"github.com/hanzoai/commerce/models/price"
	"github.com/hanzoai/commerce/models/pricelist"
	"github.com/hanzoai/commerce/models/pricerule"
	"github.com/hanzoai/commerce/models/region"
	"github.com/hanzoai/commerce/models/shippingoption"
	"github.com/hanzoai/commerce/models/shippingoptionrule"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/models/variant"
	"github.com/hanzoai/commerce/models/variantinventorylink"
)

// market is the region a destination belongs to, and what it fixes: the currency
// and whether prices include tax.
type market struct {
	region       *region.Region
	currency     currency.Type // lower case, as models/types/currency spells it
	taxInclusive bool
	autoTax      bool
}

// code is the currency as ISO 4217 spells it.
func (m market) code() string { return m.currency.Code() }

// knownCurrency reports whether commerce's currency table lists c.
func knownCurrency(c currency.Type) bool {
	for _, t := range currency.Types {
		if t == c {
			return true
		}
	}
	return false
}

// resolveMarket finds the region that sells to country. A country that no region
// lists, or that two regions list, is refused: a destination has one market, and
// the market has one currency. regionID, when set, must list the country.
func resolveMarket(db *datastore.Datastore, country, regionID string) (market, error) {
	var m market
	country = strings.ToUpper(strings.TrimSpace(country))
	if len(country) != 2 {
		return m, fmt.Errorf("%w: shippingAddress.country must be an ISO 3166-1 alpha-2 code", ErrInvalid)
	}

	lists := func(r *region.Region) bool {
		for _, c := range r.Countries {
			if strings.EqualFold(strings.TrimSpace(c.ISO2), country) {
				return true
			}
		}
		return false
	}

	var picked *region.Region
	if regionID = strings.TrimSpace(regionID); regionID != "" {
		r := region.New(db)
		if err := r.GetById(regionID); err != nil {
			if errors.Is(err, datastore.ErrNoSuchEntity) {
				return m, fmt.Errorf("%w: region %q does not exist", ErrNoMarket, regionID)
			}
			return m, err
		}
		if !lists(r) {
			return m, fmt.Errorf("%w: region %q does not sell to %s", ErrNoMarket, regionID, country)
		}
		picked = r
	} else {
		var all []*region.Region
		if _, err := region.Query(db).GetAll(&all); err != nil {
			return m, err
		}
		for _, r := range all {
			if !lists(r) {
				continue
			}
			if picked != nil {
				return m, fmt.Errorf("%w: more than one region lists %s", ErrNoMarket, country)
			}
			picked = r
		}
		if picked == nil {
			return m, fmt.Errorf("%w: no region lists %s", ErrNoMarket, country)
		}
	}

	cur := currency.Type(strings.ToLower(strings.TrimSpace(picked.CurrencyCode)))
	if cur == "" {
		return m, fmt.Errorf("%w: region %q has none", ErrNoCurrency, picked.Name)
	}
	if !knownCurrency(cur) {
		return m, fmt.Errorf("%w: %q is not a currency commerce knows", ErrNoCurrency, picked.CurrencyCode)
	}
	return market{region: picked, currency: cur, taxInclusive: picked.TaxInclusiveEnabled, autoTax: picked.AutomaticTaxes}, nil
}

// priceOf is the price of one unit of something that is priced by Price rows
// (models/price): the rows whose PriceSetId is owner, in the market's currency,
// whose quantity range holds qty. Among those, a row of an active price list
// (models/pricelist) beats a base row; then the row with the highest minimum
// quantity, then the lowest amount. ok is false when no row applies.
//
// A candidate row that carries price rules (models/pricerule: customer group,
// region, ...) is for some buyers and not others, and this core evaluates none of
// them, so it is refused with ErrNoPrice rather than applied to everyone. This is
// not api/pricing's Calculate, which ignores rules and list activity, takes the
// first row of the currency when none holds the quantity, and has no list-over-base
// preference; the two are separate resolvers and this one is the stricter.
func priceOf(db *datastore.Datastore, owner string, cur currency.Type, qty int, now time.Time) (cents int64, ok bool, err error) {
	var rows []*price.Price
	if _, err := price.Query(db).Filter("PriceSetId=", owner).GetAll(&rows); err != nil {
		return 0, false, err
	}

	active := map[string]bool{}
	listed := func(id string) (bool, error) {
		if v, seen := active[id]; seen {
			return v, nil
		}
		l := pricelist.New(db)
		if err := l.GetById(id); err != nil {
			if errors.Is(err, datastore.ErrNoSuchEntity) {
				active[id] = false
				return false, nil
			}
			return false, err
		}
		on := l.Status == "active" &&
			(l.StartsAt == nil || !now.Before(*l.StartsAt)) &&
			(l.EndsAt == nil || now.Before(*l.EndsAt))
		active[id] = on
		return on, nil
	}

	type pick struct {
		cents    int64
		override bool
		min      int
	}
	var best *pick
	ruleBound := 0
	for _, r := range rows {
		if !strings.EqualFold(strings.TrimSpace(r.CurrencyCode), string(cur)) {
			continue
		}
		if qty < r.MinQuantity || (r.MaxQuantity > 0 && qty > r.MaxQuantity) {
			continue
		}
		if r.Amount < 0 {
			continue
		}
		c := pick{cents: int64(r.Amount), min: r.MinQuantity}
		if r.PriceListId != "" {
			on, err := listed(r.PriceListId)
			if err != nil {
				return 0, false, err
			}
			if !on {
				continue
			}
			c.override = true
		}
		var rules []*pricerule.PriceRule
		if _, err := pricerule.Query(db).Filter("PriceId=", r.Id()).GetAll(&rules); err != nil {
			return 0, false, err
		}
		if len(rules) > 0 {
			// A rule-restricted price must not apply to everyone, and this core does
			// not evaluate rules: skip it and choose among the unrestricted ones.
			ruleBound++
			continue
		}
		switch {
		case best == nil,
			c.override && !best.override,
			c.override == best.override && c.min > best.min,
			c.override == best.override && c.min == best.min && c.cents < best.cents:
			cp := c
			best = &cp
		}
	}
	if best == nil {
		if ruleBound > 0 {
			return 0, false, fmt.Errorf("%w: every price of %s has rules, which this core does not evaluate", ErrNoPrice, owner)
		}
		return 0, false, nil
	}
	return best.cents, true, nil
}

// variantFor loads a variant and checks it is for sale at now.
func variantFor(db *datastore.Datastore, id string, now time.Time) (*variant.Variant, error) {
	v := variant.New(db)
	if err := v.GetById(id); err != nil {
		if errors.Is(err, datastore.ErrNoSuchEntity) {
			return nil, fmt.Errorf("%w: %s", ErrVariantUnavailable, id)
		}
		return nil, err
	}
	on := v.Available
	if v.Availability.Active {
		on = (v.Availability.StartDate.IsZero() || !now.Before(v.Availability.StartDate)) &&
			(v.Availability.EndDate.IsZero() || now.Before(v.Availability.EndDate))
	}
	if !on {
		return nil, fmt.Errorf("%w: %s", ErrVariantUnavailable, id)
	}
	return v, nil
}

// unitPrice is the price of one unit of v in the market's currency, from its
// Price rows, or from the variant's own price when that is stated in the same
// currency. A price in another currency is never converted and never used.
func unitPrice(db *datastore.Datastore, v *variant.Variant, m market, qty int, now time.Time) (int64, error) {
	cents, ok, err := priceOf(db, v.Id(), m.currency, qty, now)
	if err != nil {
		return 0, err
	}
	if ok {
		return cents, nil
	}
	if v.Price > 0 && strings.EqualFold(string(v.Currency), string(m.currency)) {
		return int64(v.Price), nil
	}
	return 0, fmt.Errorf("%w: variant %s in %s", ErrNoPrice, v.Id(), m.code())
}

// inventoryItems are the inventory items one unit of a variant consumes, sorted
// and distinct. A variant with none is not stocked.
func inventoryItems(db *datastore.Datastore, variantID string) ([]string, error) {
	var links []*variantinventorylink.VariantInventoryLink
	if _, err := variantinventorylink.Query(db).Filter("VariantId=", variantID).GetAll(&links); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var ids []string
	for _, l := range links {
		if l.InventoryItemId == "" || seen[l.InventoryItemId] {
			continue
		}
		seen[l.InventoryItemId] = true
		ids = append(ids, l.InventoryItemId)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotStocked, variantID)
	}
	sort.Strings(ids)
	return ids, nil
}

// shippingFor prices the chosen shipping option for the destination: a flat-rate
// option, whose service zone covers the destination, in the market's currency.
// Calculated rates need a carrier and an option with rules is not evaluated; both
// are refused rather than guessed at.
func shippingFor(db *datastore.Datastore, optionID, country, province string, m market, now time.Time) (QuoteShipping, error) {
	var out QuoteShipping
	optionID = strings.TrimSpace(optionID)
	if optionID == "" {
		return out, fmt.Errorf("%w: shippingOptionId is required", ErrInvalid)
	}
	so := shippingoption.New(db)
	if err := so.GetById(optionID); err != nil {
		if errors.Is(err, datastore.ErrNoSuchEntity) {
			return out, fmt.Errorf("%w: %s does not exist", ErrShippingUnavailable, optionID)
		}
		return out, err
	}
	if so.PriceType != shippingoption.FlatRate {
		return out, fmt.Errorf("%w: %s is not a flat-rate option", ErrShippingUnavailable, optionID)
	}

	var rules []*shippingoptionrule.ShippingOptionRule
	if _, err := shippingoptionrule.Query(db).Filter("ShippingOptionId=", optionID).GetAll(&rules); err != nil {
		return out, err
	}
	if len(rules) > 0 {
		return out, fmt.Errorf("%w: %s has rules, which this core does not evaluate", ErrShippingUnavailable, optionID)
	}

	if so.ServiceZoneId == "" {
		return out, fmt.Errorf("%w: %s serves no zone", ErrShippingUnavailable, optionID)
	}
	var zones []*geozone.GeoZone
	if _, err := geozone.Query(db).Filter("ServiceZoneId=", so.ServiceZoneId).GetAll(&zones); err != nil {
		return out, err
	}
	covered := false
	for _, z := range zones {
		if z.Type != "country" && z.Type != "province" {
			continue
		}
		if !strings.EqualFold(z.CountryCode, country) {
			continue
		}
		if z.Type == "province" && !strings.EqualFold(z.ProvinceCode, province) {
			continue
		}
		covered = true
		break
	}
	if !covered {
		return out, fmt.Errorf("%w: %s does not serve %s", ErrShippingUnavailable, optionID, country)
	}

	cents, ok, err := priceOf(db, so.Id(), m.currency, 1, now)
	if err != nil {
		return out, err
	}
	if !ok {
		// An option priced the old way: one amount, with the currency it is in
		// stated beside it. An amount with no stated currency is not read.
		if c, _ := so.Metadata["currencyCode"].(string); strings.EqualFold(c, string(m.currency)) {
			cents, ok = int64(so.Amount), true
		}
	}
	if !ok || cents < 0 {
		return out, fmt.Errorf("%w: %s has no price in %s", ErrShippingUnavailable, optionID, m.code())
	}
	return QuoteShipping{OptionID: so.Id(), Name: so.Name, PriceCents: cents}, nil
}
