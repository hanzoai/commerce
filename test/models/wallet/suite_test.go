package test

import (
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/fixtures"
	"hanzo.ai/commerce/util/nscontext"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/zipctx"

	. "hanzo.ai/commerce/util/test/ginkgo"
)

func Test(t *testing.T) {
	Setup("models/mixin", t)
}

var (
	ctx  ae.Context
	db   *datastore.Datastore
	bcDb *datastore.Datastore
)

// Setup test context
var _ = BeforeSuite(func() {
	ctx = ae.NewContext()
	c := zipctx.New(ctx)

	// Create the suchtees org and namespace for realism
	fixtures.Organization(c)

	// Create dbs for the two namespaces
	nsCtx := nscontext.WithNamespace(ctx, "suchtees")
	db = datastore.New(nsCtx)

	nsCtx = nscontext.WithNamespace(ctx, "_blockchains")
	bcDb = datastore.New(nsCtx)
})

// Tear-down test context
var _ = AfterSuite(func() {
	ctx.Close()
})
