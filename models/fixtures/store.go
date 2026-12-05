package fixtures

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/types/currency"

	. "hanzo.ai/commerce/types"
)

var Store = New("store", func(c *zip.Ctx) *store.Store {
	// Get namespaced db
	db := getNamespaceDb(c)

	stor := store.New(db)
	stor.Slug = "suchtees"
	stor.GetOrCreate("Slug=", stor.Slug)

	stor.Name = "JPY Store"
	stor.Domain = "suchtees.com"
	stor.Prefix = "/"
	stor.Currency = currency.JPY
	stor.TaxNexus = []Address{Address{Line1: "123 Such St", City: "Tee City"}, Address{Line1: "456 Noo Ln", City: "Memetown"}}

	// Fetch first product
	prod := Product(c).(*product.Product)
	price := currency.Cents(30000)
	stor.Listings[prod.Id()] = store.Listing{
		ProductId: prod.Id(),
		Price:     &price,
	}

	stor.MustPut()
	return stor
})
