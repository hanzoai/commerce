package coupon

import (
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/util/fake"
)

func Fake(db *datastore.Datastore) *Redemption {
	r := New(db)
	r.Code = fake.Word()
	return r
}
