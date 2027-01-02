package organization

import (
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/types/accesstoken"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
)

// A new organization holds no signing key and no token.
func TestCreateIssuesNoToken(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	o := New(datastore.New(ctx))
	o.Name = "keyless"
	if err := o.Create(); err != nil {
		t.Fatal(err)
	}
	if o.SecretKey != nil || len(o.Tokens) != 0 {
		t.Fatalf("a new org holds a signing key or %d tokens", len(o.Tokens))
	}
}

// A key held by a record is honoured until revoked.
func TestStorefrontKeyRecord(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	o := New(datastore.New(ctx))
	o.Name = "recorded"
	o.SecretKey = []byte("signing key")
	if err := o.Create(); err != nil {
		t.Fatal(err)
	}
	key := accesstoken.New("storefront/shop", o.Id(), permission.Published)
	key.Encode(o.SecretKey)
	k, _, err := o.record("shop")
	if err != nil {
		t.Fatal(err)
	}
	k.JTI = key.JTI
	if err := k.Put(); err != nil {
		t.Fatal(err)
	}

	honoured := func() error {
		_, err := New(datastore.New(ctx)).GetWithAccessToken(key.String)
		return err
	}
	if err := honoured(); err != nil {
		t.Fatalf("held key: %v", err)
	}
	if err := o.RevokeStorefrontKey("shop"); err != nil {
		t.Fatal(err)
	}
	if honoured() == nil {
		t.Fatal("a revoked key is honoured")
	}
}
