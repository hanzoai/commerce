// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/shippingoption"
)

// ShippingOptions lists the shipping options that serve a destination, priced in
// the destination's market currency, cheapest first (then by id). It applies the
// rule Quote applies to the option a buyer chose: an option this core cannot
// price (calculated rates, rules), one whose zone does not cover the destination
// and one with no price in the market's currency are left out, never guessed at.
//
// country is ISO 3166-1 alpha-2, province the code tax and provinces zones are
// keyed by, regionID optional as in QuoteIn. An empty answer is not an error: the
// market exists and nothing ships there.
func (s *Service) ShippingOptions(ctx context.Context, org *organization.Organization, country, province, regionID string) ([]QuoteShipping, error) {
	db, err := scope(ctx, org)
	if err != nil {
		return nil, err
	}
	m, err := resolveMarket(db, country, regionID)
	if err != nil {
		return nil, err
	}
	var all []*shippingoption.ShippingOption
	if _, err := shippingoption.Query(db).GetAll(&all); err != nil {
		return nil, err
	}
	country = strings.ToUpper(strings.TrimSpace(country))
	province = strings.TrimSpace(province)
	now := s.now()
	var out []QuoteShipping
	for _, so := range all {
		q, err := shippingFor(db, so.Id(), country, province, m, now)
		switch {
		case err == nil:
			out = append(out, q)
		case errors.Is(err, ErrShippingUnavailable):
		default:
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PriceCents != out[j].PriceCents {
			return out[i].PriceCents < out[j].PriceCents
		}
		return out[i].OptionID < out[j].OptionID
	})
	return out, nil
}
