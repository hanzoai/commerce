package middleware

import (
	"errors"
	"strings"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/types/accesstoken"
	"hanzo.ai/commerce/util/permission"
)

// A database that is away must never read as a rejected token: a storefront
// takes 401 to mean the shopper is signed out.
func TestTokenFailureStatus(t *testing.T) {
	tok := accesstoken.New("storefront", "org_1", permission.Published)
	good := tok.Encode([]byte("test-secret"))

	for _, rejected := range []error{
		mixin.ErrorExpiredToken, mixin.TokenNotFound,
		datastore.ErrNoSuchEntity, datastore.ErrInvalidKey,
	} {
		if status, _ := tokenFailure(good, rejected); status != 401 {
			t.Errorf("%v: status %d, want 401", rejected, status)
		}
	}
	if status, _ := tokenFailure("not-a-token", errors.New("unreadable")); status != 401 {
		t.Errorf("malformed token: status %d, want 401", status)
	}

	cause := errors.New("pq: connection refused at 192.0.2.1:5432")
	status, msg := tokenFailure(good, cause)
	if status != 503 {
		t.Errorf("database failure: status %d, want 503", status)
	}
	if strings.Contains(msg, "192.0.2.1") {
		t.Errorf("the cause reaches the client: %q", msg)
	}
}
