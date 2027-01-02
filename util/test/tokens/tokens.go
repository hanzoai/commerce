// Package tokens gives a test organization the access tokens that stored
// organizations hold.
package tokens

import (
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/permission"
)

// Add stores the four tokens on o.
func Add(o *organization.Organization) {
	if o.SecretKey == nil {
		o.SecretKey = []byte("test signing key")
	}
	o.AddToken("live-secret-key", permission.Admin|permission.Live)
	o.AddToken("live-published-key", permission.Published|permission.Live|permission.ReadCoupon|permission.ReadProduct|permission.WriteReferrer)
	o.AddToken("test-secret-key", permission.Admin|permission.Test)
	o.AddToken("test-published-key", permission.Published|permission.Test|permission.ReadCoupon|permission.ReadProduct|permission.WriteReferrer)
	o.MustUpdate()
}
