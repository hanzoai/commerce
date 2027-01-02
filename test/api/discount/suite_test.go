package test

import (
	"net/http"
	"testing"

	"hanzo.ai/commerce/api"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/fixtures"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/identity"
	"hanzo.ai/commerce/util/test/zipclient"
	"hanzo.ai/commerce/util/zipctx"

	. "hanzo.ai/commerce/util/test/ginkgo"
)

func Test(t *testing.T) {
	Setup("api/discount", t)
}

var (
	ctx ae.Context
	db  *datastore.Datastore
	org *organization.Organization
	cl  *zipclient.Client
)

// Setup test context
var _ = BeforeSuite(func() {
	// Create new test context
	ctx = ae.NewContext()

	// Mock gin context that we can use with fixtures
	c := zipctx.New(ctx)

	// Run default fixtures to setup organization and default store
	org = fixtures.Organization(c).(*organization.Organization)

	// Admit the org through the billing paywall. Without it every request in
	// this suite gets 402 subscription_required — the gate doing its job, not
	// a fault in the test.
	fixtures.ProSubscription(c)
	org.MustUpdate()

	// Save namespaced db
	db = datastore.New(org.Namespaced(ctx))

	// Create client so we can make requests
	cl = zipclient.New(ctx)

	// Set authorization header for subsequent requests
	cl.Defaults(func(r *http.Request) {
		identity.Set(r, org.Name, permission.Admin|permission.Test)
	})

	// Add API routes to client
	cl.Router.Use(iammiddleware.IAMTokenRequired())
	api.Route(cl.Router, cl.Router)
})

// Tear-down test context
var _ = AfterSuite(func() {
	ctx.Close()
})
