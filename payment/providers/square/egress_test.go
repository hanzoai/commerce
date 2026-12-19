package square

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/thirdparty/egress"
)

func TestSquareProviderRoutesViaEgressWithoutRawAccessToken(t *testing.T) {
	t.Cleanup(func() { egress.ResetFromEnv() })

	var seen []string
	egressSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sq-egress-jwt" {
			t.Errorf("Authorization = %q, want Bearer sq-egress-jwt", got)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		seen = append(seen, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/route/square/v2/locations/LOC_LIVE":
			_, _ = w.Write([]byte(`{"location":{"id":"LOC_LIVE","country":"US","currency":"USD","status":"ACTIVE","capabilities":["CREDIT_CARD_PROCESSING"]}}`))
		case "POST /v1/route/square/v2/payments":
			_, _ = w.Write([]byte(`{"payment":{"id":"pay_egress_1","status":"COMPLETED","amount_money":{"amount":2500,"currency":"USD"}}}`))
		case "GET /v1/route/square-sandbox/v2/locations/LOC_SB":
			_, _ = w.Write([]byte(`{"location":{"id":"LOC_SB","country":"US","currency":"USD","status":"ACTIVE","capabilities":["CREDIT_CARD_PROCESSING"]}}`))
		default:
			t.Errorf("unexpected route: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer egressSrv.Close()

	t.Setenv("HANZO_EGRESS_URL", egressSrv.URL)
	t.Setenv("HANZO_EGRESS_ENFORCE", "true")
	t.Setenv("EGRESS_TOKEN", "sq-egress-jwt")
	t.Setenv("EGRESS_CLIENT_ID", "")
	t.Setenv("EGRESS_CLIENT_SECRET", "")
	t.Setenv("IAM_CLIENT_ID", "")
	t.Setenv("IAM_CLIENT_SECRET", "")
	egress.ResetFromEnv()

	// Production Square provider with ZERO AccessToken routes via /v1/route/square.
	prod := NewProvider(Config{
		LocationID:  "LOC_LIVE",
		Environment: "production",
	})
	if !prod.IsAvailable(context.Background()) {
		t.Fatal("prod.IsAvailable() = false with egress enabled and LocationID set")
	}
	site, ok := prod.Location(context.Background())
	if !ok || !site.Cards || site.ID != "LOC_LIVE" {
		t.Fatalf("prod.Location() = (%+v, %v), want active cards LOC_LIVE", site, ok)
	}
	res, err := prod.Charge(context.Background(), processor.PaymentRequest{
		Amount:   2500,
		Currency: currency.USD,
		Token:    "cnon:card-nonce-ok",
	})
	if err != nil || res == nil || !res.Success || res.TransactionID != "pay_egress_1" {
		t.Fatalf("prod.Charge() = (%+v, %v), want success pay_egress_1", res, err)
	}

	// Sandbox Square provider with ZERO AccessToken routes via /v1/route/square-sandbox.
	sb := NewProvider(Config{
		LocationID:  "LOC_SB",
		Environment: "sandbox",
	})
	sbSite, ok := sb.Location(context.Background())
	if !ok || sbSite.ID != "LOC_SB" {
		t.Fatalf("sb.Location() = (%+v, %v), want LOC_SB", sbSite, ok)
	}
	if len(seen) != 3 {
		t.Fatalf("seen = %v, want 3 egress route calls", seen)
	}
}
