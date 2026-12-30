package commerce

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/user"
)

// Only a request signed with the store's secret is answered, and a signed one
// is answered alike for an address the store knows and one it does not.
func TestReamazeCustomModuleSignature(t *testing.T) {
	s := bootSignedShop(t)
	ctx := context.Background()
	org := organization.New(datastore.New(ctx))
	org.Name, org.Reamaze.Secret = "reamazeshop", "s3cret"
	if err := org.Create(); err != nil {
		t.Fatal(err)
	}
	usr := user.New(datastore.New(org.Namespaced(ctx)))
	usr.Email = "known@example.ie"
	if err := usr.Create(); err != nil {
		t.Fatal(err)
	}

	ask := func(email, secret string) int {
		q := url.Values{"brand": {org.Id()}, "email": {email}}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(q.Encode()))
		if secret != "" {
			q.Set("hmac", hex.EncodeToString(mac.Sum(nil)))
		}
		code, _ := s.get(t, "/v1/commerce/reamaze/custommodule?"+q.Encode(), "")
		return code
	}
	for _, email := range []string{usr.Email, "nobody@example.ie"} {
		for _, secret := range []string{"", "wrong"} {
			if code := ask(email, secret); code != http.StatusUnauthorized {
				t.Errorf("secret %q, %s: %d, want 401", secret, email, code)
			}
		}
		if code := ask(email, "s3cret"); code != http.StatusOK {
			t.Errorf("signed, %s: %d, want 200", email, code)
		}
	}
}
