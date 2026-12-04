package tokensale

import (
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/util/fake"
)

func Fake(db *datastore.Datastore) *TokenSale {
	ts := New(db)
	ts.Name = fake.ProductName()
	ts.TotalTokens = fake.Number(100000)

	return ts
}
