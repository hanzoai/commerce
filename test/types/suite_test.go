package test

import (
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/util/test/ae"
	. "hanzo.ai/commerce/util/test/ginkgo"
)

func Test(t *testing.T) {
	Setup("models/types", t)
}

var (
	ctx ae.Context
	db  *datastore.Datastore
)

// Setup test context
var _ = BeforeSuite(func() {
	ctx = ae.NewContext()
	db = datastore.New(ctx)
})

// Tear-down test context
var _ = AfterSuite(func() {
	ctx.Close()
})
