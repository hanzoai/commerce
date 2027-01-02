package mixin_test

import (
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/test/ae"
)

// Saving an organization keeps the stored columns nothing reads.
func TestSaveKeepsStoredTokenColumns(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(ctx)

	o := organization.New(db)
	o.Name = "kept"
	o.SecretKey = []byte("stored key")
	o.Tokens = []byte(`[{"name":"storefront"}]`)
	if err := o.Create(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got := organization.New(db)
		if err := got.GetById(o.Id()); err != nil {
			t.Fatal(err)
		}
		if string(got.SecretKey) != "stored key" || string(got.Tokens) != `[{"name":"storefront"}]` {
			t.Fatalf("stored columns read back as %q and %s", got.SecretKey, got.Tokens)
		}
		if err := got.Update(); err != nil {
			t.Fatal(err)
		}
	}
}
