// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/applicationmethod"
	"github.com/hanzoai/commerce/models/campaignbudget"
	"github.com/hanzoai/commerce/models/promotion"
	"github.com/hanzoai/commerce/models/promotionrule"
	"github.com/hanzoai/commerce/models/types/currency"
)

// Promotions are read from models/promotion: a promotion is found by its Code and
// must be active and inside its window; its ApplicationMethod says what it takes
// off and from what; its PromotionRules say which carts and lines it is for.
//
// What is evaluated is bounded, and anything past the bound is refused with
// ErrPromotion rather than applied as though the rule were not there:
//
//   - method type: "percentage" (Value in basis points, 1..10000: 1500 is 15.00%,
//     as api/promotion reads it) and "fixed" (Value in minor units,
//     in the method's own CurrencyCode, which must be the market's);
//   - target: "items" and "order" (eligible lines) and "shipping_methods";
//   - allocation: "each" (per unit, at most MaxQuantity units a line when set) and
//     "across" (a fixed amount shared over the eligible lines by what each costs);
//   - rule operators eq, ne, in, nin; rule attributes items.variant.id,
//     items.product.id, items.variant.sku (which lines), currency_code and
//     shipping_address.country_code (whether the cart qualifies).
//
// A promotion this core cannot bound is refused too: one of a campaign whose budget
// states a limit (spend or usage cannot be counted here), one of a type other than
// "standard" (or unstated), and one that states tax-inclusive amounts.
//
// Promotions apply in the order their codes were sent, each against what the
// earlier ones left, so a line is never discounted below zero. Automatic
// promotions, usage limits and campaign budgets are not evaluated.

// applyPromotions takes the promotions named by codes off lines and shipping.
func applyPromotions(db *datastore.Datastore, codes []string, lines []QuoteLine, ship *QuoteShipping, m market, country string, now time.Time) ([]AppliedPromotion, error) {
	var applied []AppliedPromotion
	seen := map[string]bool{}
	for _, raw := range codes {
		code := strings.TrimSpace(raw)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true

		p := promotion.New(db)
		ok, err := p.Query().Filter("Code=", code).Get()
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%w: code %q is not known", ErrPromotion, code)
		}
		if p.Status != "active" ||
			(p.StartsAt != nil && now.Before(*p.StartsAt)) ||
			(p.EndsAt != nil && !now.Before(*p.EndsAt)) {
			return nil, fmt.Errorf("%w: code %q is not active", ErrPromotion, code)
		}

		if err := boundable(db, p, code); err != nil {
			return nil, err
		}

		am := applicationmethod.New(db)
		ok, err = am.Query().Filter("PromotionId=", p.Id()).Get()
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%w: code %q takes nothing off", ErrPromotion, code)
		}

		eligible, err := eligibleLines(db, p.Id(), code, lines, m, country)
		if err != nil {
			return nil, err
		}

		took, err := takeOff(am, code, lines, ship, eligible, m)
		if err != nil {
			return nil, err
		}
		if took == 0 {
			return nil, fmt.Errorf("%w: code %q does not take anything off this cart", ErrPromotion, code)
		}
		applied = append(applied, AppliedPromotion{Code: code, PromotionID: p.Id(), DiscountCents: took})
	}
	return applied, nil
}

// boundable refuses a promotion this core cannot evaluate: a type other than
// standard, tax-inclusive amounts, or a campaign budget with a limit, whose use it
// does not count.
func boundable(db *datastore.Datastore, p *promotion.Promotion, code string) error {
	if t := strings.ToLower(strings.TrimSpace(p.Type)); t != "" && t != "standard" {
		return fmt.Errorf("%w: code %q is a %q promotion, which this core does not evaluate", ErrPromotion, code, p.Type)
	}
	if p.IsTaxInclusive {
		return fmt.Errorf("%w: code %q states tax-inclusive amounts, which this core does not evaluate", ErrPromotion, code)
	}
	if p.CampaignId == "" {
		return nil
	}
	var budgets []*campaignbudget.CampaignBudget
	if _, err := campaignbudget.Query(db).Filter("CampaignId=", p.CampaignId).GetAll(&budgets); err != nil {
		return err
	}
	for _, b := range budgets {
		if b.Limit > 0 {
			return fmt.Errorf("%w: code %q belongs to a campaign with a budget limit, which this core does not count", ErrPromotion, code)
		}
	}
	return nil
}

// eligibleLines evaluates a promotion's rules: the cart-level ones decide whether
// it applies at all, the line-level ones which lines it is for.
func eligibleLines(db *datastore.Datastore, promotionID, code string, lines []QuoteLine, m market, country string) ([]bool, error) {
	var rules []*promotionrule.PromotionRule
	if _, err := promotionrule.Query(db).Filter("PromotionId=", promotionID).GetAll(&rules); err != nil {
		return nil, err
	}
	eligible := make([]bool, len(lines))
	for i := range eligible {
		eligible[i] = true
	}
	for _, r := range rules {
		switch r.Attribute {
		case "currency_code", "shipping_address.country_code":
			got := m.code()
			if r.Attribute == "shipping_address.country_code" {
				got = country
			}
			ok, err := matches(code, r.Attribute, r.Operator, r.Values, got)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, fmt.Errorf("%w: code %q is not valid for this cart", ErrPromotion, code)
			}
		case "items.variant.id", "items.product.id", "items.variant.sku":
			for i, l := range lines {
				got := l.VariantID
				switch r.Attribute {
				case "items.product.id":
					got = l.ProductID
				case "items.variant.sku":
					got = l.SKU
				}
				ok, err := matches(code, r.Attribute, r.Operator, r.Values, got)
				if err != nil {
					return nil, err
				}
				if !ok {
					eligible[i] = false
				}
			}
		default:
			return nil, fmt.Errorf("%w: code %q has a rule on %q, which this core does not evaluate", ErrPromotion, code, r.Attribute)
		}
	}
	return eligible, nil
}

// matches evaluates one rule operator against a value.
func matches(code, attr, op string, values []string, got string) (bool, error) {
	has := func() bool {
		for _, v := range values {
			if strings.EqualFold(strings.TrimSpace(v), got) {
				return true
			}
		}
		return false
	}
	switch op {
	case "eq", "in":
		return has(), nil
	case "ne", "nin":
		return !has(), nil
	}
	return false, fmt.Errorf("%w: code %q has a rule operator %q on %s, which this core does not evaluate", ErrPromotion, code, op, attr)
}

// takeOff applies one application method and returns what it took off.
func takeOff(am *applicationmethod.ApplicationMethod, code string, lines []QuoteLine, ship *QuoteShipping, eligible []bool, m market) (int64, error) {
	pct := am.Type == "percentage"
	switch {
	case pct && (am.Value < 1 || am.Value > 10000):
		return 0, fmt.Errorf("%w: code %q has a percentage of %d basis points", ErrPromotion, code, am.Value)
	case !pct && am.Type != "fixed":
		return 0, fmt.Errorf("%w: code %q has method type %q, which this core does not evaluate", ErrPromotion, code, am.Type)
	case !pct && am.Value < 1:
		return 0, fmt.Errorf("%w: code %q has a fixed amount of %d", ErrPromotion, code, am.Value)
	case !pct && !strings.EqualFold(strings.TrimSpace(am.CurrencyCode), m.code()):
		return 0, fmt.Errorf("%w: code %q is a fixed amount in %q, not %s", ErrPromotion, code, am.CurrencyCode, m.code())
	}
	value := int64(am.Value)

	switch am.TargetType {
	case "shipping_methods":
		left := ship.PriceCents - ship.DiscountCents
		var d int64
		if pct {
			d = int64(currency.Cents(left).BasisPoints(am.Value))
		} else {
			d = value
		}
		d = min(d, left)
		ship.DiscountCents += d
		return d, nil

	case "items", "order":
		var took int64
		if !pct && (am.TargetType == "order" || am.Allocation == "across") {
			// One fixed amount shared over the eligible lines by what each still costs.
			var idx []int
			var weights []int64
			for i, l := range lines {
				if eligible[i] {
					idx = append(idx, i)
					weights = append(weights, l.ListCents-l.DiscountCents)
				}
			}
			for k, share := range allocate(value, weights) {
				lines[idx[k]].DiscountCents += share
				took += share
			}
			return took, nil
		}
		for i := range lines {
			if !eligible[i] {
				continue
			}
			l := &lines[i]
			left := l.ListCents - l.DiscountCents
			units := int64(l.Quantity)
			if am.MaxQuantity > 0 {
				units = min(units, int64(am.MaxQuantity))
			}
			var d int64
			if pct {
				// A percentage of the units it covers, out of what the line still costs.
				base := left * units / int64(l.Quantity)
				d = int64(currency.Cents(base).BasisPoints(am.Value))
			} else {
				d = value * units
			}
			d = min(d, left)
			l.DiscountCents += d
			took += d
		}
		return took, nil
	}
	return 0, fmt.Errorf("%w: code %q targets %q, which this core does not evaluate", ErrPromotion, code, am.TargetType)
}

// allocate shares total over weights in proportion to them, in whole minor units
// that sum to exactly total (capped at the sum of the weights): each gets the
// floor of its share and the units left over go, one each, to the largest
// fractional remainders, the earlier index first on a tie.
func allocate(total int64, weights []int64) []int64 {
	out := make([]int64, len(weights))
	var sum int64
	for _, w := range weights {
		if w > 0 {
			sum += w
		}
	}
	if total <= 0 || sum <= 0 {
		return out
	}
	total = min(total, sum)

	type part struct {
		i   int
		rem *big.Int
	}
	parts := make([]part, 0, len(weights))
	var given int64
	for i, w := range weights {
		if w <= 0 {
			continue
		}
		num := new(big.Int).Mul(big.NewInt(total), big.NewInt(w))
		q, r := new(big.Int).QuoRem(num, big.NewInt(sum), new(big.Int))
		out[i] = q.Int64()
		given += out[i]
		parts = append(parts, part{i: i, rem: r})
	}
	sort.SliceStable(parts, func(a, b int) bool { return parts[a].rem.Cmp(parts[b].rem) > 0 })
	for k := 0; given < total && k < len(parts); k++ {
		out[parts[k].i]++
		given++
	}
	return out
}
