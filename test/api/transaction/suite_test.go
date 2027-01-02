package test

import (
	"net/http"
	"testing"

	transactionApi "hanzo.ai/commerce/api/transaction"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/fixtures"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/tokens"
	"hanzo.ai/commerce/util/test/zipclient"
	"hanzo.ai/commerce/util/zipctx"

	. "hanzo.ai/commerce/util/test/ginkgo"
)

func Test(t *testing.T) {
	Setup("api/transaction", t)
}

var (
	ctx          ae.Context
	db           *datastore.Datastore
	org          *organization.Organization
	cl           *zipclient.Client
	accessToken  string
	pAccessToken string
)

// Setup test context
var _ = BeforeSuite(func() {
	// Create new test context
	ctx = ae.NewContext()

	// Mock gin context that we can use with fixtures
	c := zipctx.New(ctx)

	// Run default fixtures to setup organization and default store
	org = fixtures.Organization(c).(*organization.Organization)
	tokens.Add(org)
	tok1, _ := org.GetTokenByName("test-secret-key")
	tok2, _ := org.GetTokenByName("test-published-key")
	org.MustUpdate()

	accessToken = tok1.String
	pAccessToken = tok2.String

	// Save namespaced db
	db = datastore.New(org.Namespaced(ctx))

	// Create client so we can make requests
	cl = zipclient.New(ctx)

	// Set authorization header for subsequent requests
	cl.Defaults(func(r *http.Request) {
		r.Header.Set("Authorization", accessToken)
	})

	cl.IgnoreErrors(true)

	// Add API routes to client
	transactionApi.Route(cl.Router)
})

// Tear-down test context
var _ = AfterSuite(func() {
	ctx.Close()
})
