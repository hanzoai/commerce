package fixtures

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/models/deprecated/plan"
	"hanzo.ai/commerce/models/types/currency"

	. "hanzo.ai/commerce/types"
)

var Plan = New("plan", func(c *zip.Ctx) *plan.Plan {
	// Get namespaced db
	db := getNamespaceDb(c)

	// Doge shirt
	pln := plan.New(db)
	pln.Slug = "much-shirts"
	pln.GetOrCreate("Slug=", pln.Slug)
	pln.Name = "Much Monthly Shirt"
	pln.Description = `wow
	　　　　　　such shirt
	much tee

			nice shop

	　so hip

	　　　　so doge
	`
	pln.Price = 2000
	pln.Currency = currency.USD
	pln.Interval = Monthly
	pln.IntervalCount = 1
	// manually configured in test environment

	pln.MustPut()

	return pln
})
