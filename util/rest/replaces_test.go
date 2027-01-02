package rest

import (
	"strings"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/json"
	"hanzo.ai/commerce/util/test/ae"
)

// An organization read and saved back whole keeps its secrets and shows none.
func TestReplacingAnOrganizationKeepsItsSecrets(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(ctx)

	o := organization.New(db)
	o.Name = "replaced"
	o.SecretKey = []byte("signs tokens")
	o.WalletPassphrase = "opens the wallet"
	o.Mailchimp.APIKey = "mail key"
	o.Tokens = []byte(`[{"name":"test"}]`)
	if err := o.Create(); err != nil {
		t.Fatal(err)
	}

	body := json.EncodeBytes(shown(o))
	for _, secret := range []string{"secretKey", "tokens", "opens the wallet", "mail key"} {
		if strings.Contains(string(body), secret) {
			t.Errorf("%q is shown: %s", secret, body)
		}
	}

	next := organization.New(db)
	if err := next.SetKey(o.Key()); err != nil {
		t.Fatal(err)
	}
	if err := next.Replaces(); err != nil {
		t.Fatal(err)
	}
	if err := decode([]byte(`{"name":"replaced","fullName":"New","secretKey":"c2VudA=="}`), next); err != nil {
		t.Fatal(err)
	}
	if err := next.Update(); err != nil {
		t.Fatal(err)
	}

	got := organization.New(db)
	if err := got.GetById(o.Id()); err != nil {
		t.Fatal(err)
	}
	if got.FullName != "New" {
		t.Errorf("the name was not replaced: %q", got.FullName)
	}
	if string(got.SecretKey) != "signs tokens" || string(got.Tokens) != `[{"name":"test"}]` ||
		got.WalletPassphrase != "opens the wallet" || got.Mailchimp.APIKey != "mail key" {
		t.Error("a stored secret was erased or replaced")
	}
}

func TestReplacingAUserKeepsWhatIsHidden(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(ctx)

	u := user.New(db)
	u.Email = "kept@example.com"
	u.PasswordHash = []byte("hash")
	u.WalletPassphrase = "opens the wallet"
	if err := u.Create(); err != nil {
		t.Fatal(err)
	}

	next := user.New(db)
	if err := next.SetKey(u.Key()); err != nil {
		t.Fatal(err)
	}
	if err := next.Replaces(); err != nil {
		t.Fatal(err)
	}
	if err := decode([]byte(`{"email":"kept@example.com","firstName":"New"}`), next); err != nil {
		t.Fatal(err)
	}
	if err := next.Update(); err != nil {
		t.Fatal(err)
	}

	got := user.New(db)
	if err := got.GetById(u.Id()); err != nil {
		t.Fatal(err)
	}
	if got.FirstName != "New" || string(got.PasswordHash) != "hash" || got.WalletPassphrase != "opens the wallet" {
		t.Errorf("name %q, hash %d bytes, passphrase kept %v", got.FirstName, len(got.PasswordHash), got.WalletPassphrase != "")
	}
}
