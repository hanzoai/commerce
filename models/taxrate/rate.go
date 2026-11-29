// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package taxrate

import (
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/taxregion"
)

// EffectiveRate is the tax rate a destination owes: the one rule behind both
// api/tax's calculate endpoint and the retail order core (checkout/retail), so a
// quote and a calculation can never disagree.
//
// It finds the TaxRegion for the country and province, falling back to the
// country-level region (empty province), and takes that region's TaxRates: the
// sum of every combinable rate, else the default rate, else the first rate the
// region holds. found is false when no TaxRegion matches the destination, which
// is a different fact from a region whose rate is zero: the caller decides
// whether an untaxed destination is acceptable.
func EffectiveRate(db *datastore.Datastore, countryCode, provinceCode string) (rate float64, found bool, err error) {
	region := taxregion.New(db)
	ok, err := region.Query().
		Filter("CountryCode=", countryCode).
		Filter("ProvinceCode=", provinceCode).
		Get()
	if err != nil {
		return 0, false, err
	}

	// No province-level region: try the country-level one.
	if !ok {
		region = taxregion.New(db)
		ok, err = region.Query().
			Filter("CountryCode=", countryCode).
			Filter("ProvinceCode=", "").
			Get()
		if err != nil {
			return 0, false, err
		}
	}
	if !ok {
		return 0, false, nil
	}

	var rates []*TaxRate
	if _, err := Query(db).Filter("TaxRegionId=", region.Id()).GetAll(&rates); err != nil {
		return 0, true, err
	}

	hasCombined := false
	for _, r := range rates {
		if r.IsCombinable {
			rate += r.Rate
			hasCombined = true
		}
	}
	if !hasCombined {
		for _, r := range rates {
			if r.IsDefault {
				rate = r.Rate
				break
			}
		}
		// Still zero and rates exist: the first one.
		if rate == 0 && len(rates) > 0 {
			rate = rates[0].Rate
		}
	}
	return rate, true, nil
}
