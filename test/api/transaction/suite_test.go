package test

import (
	"net/http"
	"testing"

	transactionApi "hanzo.ai/commerce/api/transaction"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/fixtures"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/identity"
	"hanzo.ai/commerce/util/test/zipclient"
	"hanzo.ai/commerce/util/zipctx"

	. "hanzo.ai/commerce/util/test/ginkgo"
)

func Test(t *testing.T) {
	Setup("api/transaction", t)
}

var (
	ctx    ae.Context
	db     *datastore.Datastore
	org    *organization.Organization
	cl     *zipclient.Client
	caller bit.Mask
)

// Setup test context
var _ = BeforeSuite(func() {
	// Create new test context
	ctx = ae.NewContext()

	// Mock gin context that we can use with fixtures
	c := zipctx.New(ctx)

	// Run default fixtures to setup organization and default store
	org = fixtures.Organization(c).(*organization.Organization)
	org.MustUpdate()

	caller = permission.Admin | permission.Test

	// Save namespaced db
	db = datastore.New(org.Namespaced(ctx))

	// Create client so we can make requests
	cl = zipclient.New(ctx)

	// Set authorization header for subsequent requests
	cl.Defaults(func(r *http.Request) {
		if caller == 0 {
			r.Header.Set("Authorization", "old-token")
			return
		}
		identity.Set(r, org.Name, caller)
	})

	cl.IgnoreErrors(true)

	// Add API routes to client
	cl.Router.Use(iammiddleware.IAMTokenRequired())
	transactionApi.Route(cl.Router)
})

// Tear-down test context
var _ = AfterSuite(func() {
	ctx.Close()
})
