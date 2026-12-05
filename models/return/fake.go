package return_

import (
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/types/fulfillment"
	"hanzo.ai/commerce/util/fake"
)

func Fake(db *datastore.Datastore, userId string) *Return {
	r := New(db)
	r.Fulfillment.Type = "shipwire"
	r.Fulfillment.Status = fulfillment.Pending
	r.Fulfillment.ExternalId = fake.Id()
	return r
}
