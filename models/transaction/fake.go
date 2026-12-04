package transaction

import (
	"math/rand"

	"hanzo.ai/commerce/models/types/currency"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/util/fake"
)

func Fake(db *datastore.Datastore) *Transaction {
	t := New(db)
	t.DestinationId = fake.Id()
	t.DestinationKind = "user"
	t.SourceId = fake.Id()
	t.Test = true
	t.Type = Deposit
	t.Amount = currency.Cents(rand.Intn(10000))
	t.Currency = currency.Fake()
	return t
}
