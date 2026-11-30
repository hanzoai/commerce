package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/billingevent"
	"github.com/hanzoai/commerce/models/entitlement"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/paymentorg"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/payment/processor"
	squareprovider "github.com/hanzoai/commerce/payment/providers/square"
	. "github.com/hanzoai/commerce/types"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

// squareSign computes the HMAC-SHA256 signature as Square does.
func squareSign(secret, url string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(url))
	mac.Write(body)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

const testWebhookURL = "https://api.test.example/v1/commerce/webhooks/square"

func registerSquare(t *testing.T, secret string) {
	t.Helper()
	prev, _ := processor.Global().Get(processor.Square)
	t.Cleanup(func() {
		if prev != nil {
			processor.Global().Register(prev)
		}
	})
	processor.Global().Register(squareprovider.NewProvider(squareprovider.Config{
		AccessToken:         "test-token",
		LocationID:          "L1",
		WebhookSignatureKey: secret,
		WebhookURL:          testWebhookURL,
		Environment:         "sandbox",
	}))
}

func webhookOrg(t *testing.T, ctx context.Context, name string, live bool) *organization.Organization {
	t.Helper()
	o := organization.New(datastore.New(ctx))
	o.Name = name
	if err := o.GetOrCreate("Name=", name); err != nil {
		t.Fatalf("seed org %q: %v", name, err)
	}
	o.Live = live
	o.MustUpdate()
	return o
}

func seedOrder(t *testing.T, ctx context.Context, org *organization.Organization, orderID, userSub, plan string) *order.Order {
	t.Helper()
	db := datastore.New(org.Namespaced(ctx))
	ord := order.New(db)
	ord.SetId(orderID)
	ord.UserId = userSub
	ord.Email = userSub + "@example.com"
	ord.Currency = currency.USD
	ord.Total = 9900
	ord.Metadata = map[string]interface{}{
		"hanzo_user_sub": userSub,
		"hanzo_org":      org.Name,
		"plan":           plan,
	}
	ord.MustCreate()
	return ord
}

func newTestEngine() *zip.App {
	app := zip.New(zip.Config{DisableStartupMessage: true})
	app.Raw(http.MethodPost, "/v1/commerce/webhooks/:provider", HandleProviderWebhook)
	return app
}

func deliverWebhook(ctx context.Context, orgName, secret string, body []byte, sig string) *httptest.ResponseRecorder {
	r := newTestEngine()
	req := httptest.NewRequest(http.MethodPost, "/v1/commerce/webhooks/square", strings.NewReader(string(body)))
	req.Header.Set("X-Square-Hmacsha256-Signature", sig)
	req = req.WithContext(datastore.New(org.Namespaced(ctx)))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// TestFoundersEdition_GrantOnValidPayment verifies that a valid Square payment.completed
// for the correct amount/currency/plan grants the entitlement.
func TestFoundersEdition_GrantOnValidPayment(t *testing.T) {
	const secret = "whsec_fe_grant"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-grant", true)

	orderID := "sq_order_grant_123"
	userSub := "sub_grant_user"
	seedOrder(t, ctx, org, orderID, userSub, "founders-edition")

	// Build a Square payment.completed event for the order
	body := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_grant_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_grant_%s",
			"object": {
				"id": "pay_grant_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	sig := squareSign(secret, testWebhookURL, body)

	resp := deliverWebhook(ctx, "fe-grant", secret, body, sig)
	if resp.Code != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.Code, resp.Body.String())
	}

	// Verify entitlement was created and is active
	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active {
		t.Fatalf("expected active entitlement after grant: active=%v err=%v", active, err)
	}

	// Verify purchase_completed event was emitted
	evt := billingevent.New(datastore.New(org.Namespaced(ctx)))
	found, err := evt.Query().Filter("Type=", "purchase_completed").Filter("ObjectId=", orderID).Get()
	if err != nil || !found {
		t.Fatalf("purchase_completed event not found: err=%v found=%v", err, found)
	}
}

// TestFoundersEdition_NoGrant_WrongAmount rejects grant when amount != 9900.
func TestFoundersEdition_NoGrant_WrongAmount(t *testing.T) {
	const secret = "whsec_fe_noamt"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-noamt", true)

	orderID := "sq_order_noamt_456"
	userSub := "sub_noamt"
	seedOrder(t, ctx, org, orderID, userSub, "founders-edition")

	// Wrong amount (9901 instead of 9900)
	body := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_noamt_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_noamt_%s",
			"object": {
				"id": "pay_noamt_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9901, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	sig := squareSign(secret, testWebhookURL, body)

	resp := deliverWebhook(ctx, "fe-noamt", secret, body, sig)
	if resp.Code != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.Code, resp.Body.String())
	}

	// Should NOT grant
	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active {
		t.Fatalf("expected NO entitlement for wrong amount: active=%v err=%v", active, err)
	}
}

// TestFoundersEdition_NoGrant_WrongCurrency rejects grant when currency != USD.
func TestFoundersEdition_NoGrant_WrongCurrency(t *testing.T) {
	const secret = "whsec_fe_nocur"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-nocur", true)

	orderID := "sq_order_nocur_789"
	userSub := "sub_nocur"
	seedOrder(t, ctx, org, orderID, userSub, "founders-edition")

	// Wrong currency (EUR instead of USD)
	body := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_nocur_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_nocur_%s",
			"object": {
				"id": "pay_nocur_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9900, "currency": "EUR"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	sig := squareSign(secret, testWebhookURL, body)

	resp := deliverWebhook(ctx, "fe-nocur", secret, body, sig)
	if resp.Code != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.Code, resp.Body.String())
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active {
		t.Fatalf("expected NO entitlement for wrong currency: active=%v err=%v", active, err)
	}
}

// TestFoundersEdition_NoGrant_WrongPlan rejects grant when order plan != founders-edition.
func TestFoundersEdition_NoGrant_WrongPlan(t *testing.T) {
	const secret = "whsec_fe_noplan"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-noplan", true)

	orderID := "sq_order_noplan_999"
	userSub := "sub_noplan"
	seedOrder(t, ctx, org, orderID, userSub, "some-other-plan")

	body := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_noplan_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_noplan_%s",
			"object": {
				"id": "pay_noplan_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	sig := squareSign(secret, testWebhookURL, body)

	resp := deliverWebhook(ctx, "fe-noplan", secret, body, sig)
	if resp.Code != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.Code, resp.Body.String())
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active {
		t.Fatalf("expected NO entitlement for wrong plan: active=%v err=%v", active, err)
	}
}

// TestFoundersEdition_NoGrant_UnknownUser rejects grant when hanzo_user_sub is missing.
func TestFoundersEdition_NoGrant_UnknownUser(t *testing.T) {
	const secret = "whsec_fe_nouser"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-nouser", true)

	orderID := "sq_order_nouser_111"
	// Order with missing hanzo_user_sub
	db := datastore.New(org.Namespaced(ctx))
	ord := order.New(db)
	ord.SetId(orderID)
	ord.Metadata = map[string]interface{}{
		"hanzo_org": org.Name,
		"plan":      "founders-edition",
	}
	ord.MustCreate()

	body := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_nouser_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_nouser_%s",
			"object": {
				"id": "pay_nouser_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	sig := squareSign(secret, testWebhookURL, body)

	resp := deliverWebhook(ctx, "fe-nouser", secret, body, sig)
	if resp.Code != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.Code, resp.Body.String())
	}

	// Should not grant (no user to grant to)
	rows, err := entitlement.FindByOrder(ctx, orderID)
	if err != nil || len(rows) > 0 {
		t.Fatalf("expected NO entitlement for missing user: rows=%d err=%v", len(rows), err)
	}
}

// TestFoundersEdition_GrantPersistsOnReRead verifies the grant survives a fresh read.
func TestFoundersEdition_GrantPersistsOnReRead(t *testing.T) {
	const secret = "whsec_fe_persist"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-persist", true)

	orderID := "sq_order_persist_222"
	userSub := "sub_persist"
	seedOrder(t, ctx, org, orderID, userSub, "founders-edition")

	body := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_persist_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_persist_%s",
			"object": {
				"id": "pay_persist_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	sig := squareSign(secret, testWebhookURL, body)

	// Deliver webhook
	resp := deliverWebhook(ctx, "fe-persist", secret, body, sig)
	if resp.Code != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.Code, resp.Body.String())
	}

	// Verify active
	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active {
		t.Fatalf("expected active after grant: active=%v err=%v", active, err)
	}

	// Create a NEW context (simulates fresh re-read)
	ctx2 := ae.NewContext()
	defer ctx2.Close()

	active2, err := entitlement.IsActive(ctx2, org.Name, userSub, "founders-edition")
	if err != nil || !active2 {
		t.Fatalf("expected active on fresh read: active=%v err=%v", active2, err)
	}
}

// TestFoundersEdition_PartialRefundStaysActive verifies partial refund does NOT revoke.
func TestFoundersEdition_PartialRefundStaysActive(t *testing.T) {
	const secret = "whsec_fe_partial"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-partial", true)

	orderID := "sq_order_partial_333"
	userSub := "sub_partial"
	seedOrder(t, ctx, org, orderID, userSub, "founders-edition")

	// First, grant the entitlement
	grantBody := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_grant_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_grant_%s",
			"object": {
				"id": "pay_grant_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	grantSig := squareSign(secret, testWebhookURL, grantBody)
	resp := deliverWebhook(ctx, "fe-partial", secret, grantBody, grantSig)
	if resp.Code != http.StatusOK {
		t.Fatalf("grant webhook returned %d: %s", resp.Code, resp.Body.String())
	}

	// Verify grant active
	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active {
		t.Fatalf("expected active after grant: active=%v err=%v", active, err)
	}

	// Now deliver a PARTIAL refund (amount < 9900)
	refundBody := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "refund.updated",
		"event_id": "evt_refund_partial_%s",
		"created_at": "%s",
		"data": {
			"type": "refund",
			"id": "ref_partial_%s",
			"object": {
				"id": "ref_partial_%s",
				"status": "COMPLETED",
				"payment_id": "pay_grant_%s",
				"amount_money": {"amount": 1000, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	refundSig := squareSign(secret, testWebhookURL, refundBody)

	resp2 := deliverWebhook(ctx, "fe-partial", secret, refundBody, refundSig)
	if resp2.Code != http.StatusOK {
		t.Fatalf("refund webhook returned %d: %s", resp2.Code, resp2.Body.String())
	}

	// Should STILL be active
	active2, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active2 {
		t.Fatalf("expected STILL active after partial refund: active=%v err=%v", active2, err)
	}
}

// TestFoundersEdition_FailedRefundStaysActive verifies failed/pending refund does NOT revoke.
func TestFoundersEdition_FailedRefundStaysActive(t *testing.T) {
	const secret = "whsec_fe_failed"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-failed", true)

	orderID := "sq_order_failed_444"
	userSub := "sub_failed"
	seedOrder(t, ctx, org, orderID, userSub, "founders-edition")

	// Grant first
	grantBody := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_grant_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_grant_%s",
			"object": {
				"id": "pay_grant_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	grantSig := squareSign(secret, testWebhookURL, grantBody)
	resp := deliverWebhook(ctx, "fe-failed", secret, grantBody, grantSig)
	if resp.Code != http.StatusOK {
		t.Fatalf("grant webhook returned %d: %s", resp.Code, resp.Body.String())
	}

	// Deliver a FAILED refund (status != COMPLETED)
	refundBody := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "refund.updated",
		"event_id": "evt_refund_failed_%s",
		"created_at": "%s",
		"data": {
			"type": "refund",
			"id": "ref_failed_%s",
			"object": {
				"id": "ref_failed_%s",
				"status": "FAILED",
				"payment_id": "pay_grant_%s",
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	refundSig := squareSign(secret, testWebhookURL, refundBody)

	resp2 := deliverWebhook(ctx, "fe-failed", secret, refundBody, refundSig)
	if resp2.Code != http.StatusOK {
		t.Fatalf("refund webhook returned %d: %s", resp2.Code, resp2.Body.String())
	}

	active2, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active2 {
		t.Fatalf("expected STILL active after failed refund: active=%v err=%v", active2, err)
	}
}

// TestFoundersEdition_FullRefundRevokes verifies COMPLETED full refund REVOKES.
func TestFoundersEdition_FullRefundRevokes(t *testing.T) {
	const secret = "whsec_fe_full"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-full", true)

	orderID := "sq_order_full_555"
	userSub := "sub_full"
	seedOrder(t, ctx, org, orderID, userSub, "founders-edition")

	// Grant first
	grantBody := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_grant_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_grant_%s",
			"object": {
				"id": "pay_grant_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	grantSig := squareSign(secret, testWebhookURL, grantBody)
	resp := deliverWebhook(ctx, "fe-full", secret, grantBody, grantSig)
	if resp.Code != http.StatusOK {
		t.Fatalf("grant webhook returned %d: %s", resp.Code, resp.Body.String())
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active {
		t.Fatalf("expected active after grant: active=%v err=%v", active, err)
	}

	// Deliver COMPLETED FULL refund (amount == 9900)
	refundBody := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "refund.updated",
		"event_id": "evt_refund_full_%s",
		"created_at": "%s",
		"data": {
			"type": "refund",
			"id": "ref_full_%s",
			"object": {
				"id": "ref_full_%s",
				"status": "COMPLETED",
				"payment_id": "pay_grant_%s",
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	refundSig := squareSign(secret, testWebhookURL, refundBody)

	resp2 := deliverWebhook(ctx, "fe-full", secret, refundBody, refundSig)
	if resp2.Code != http.StatusOK {
		t.Fatalf("refund webhook returned %d: %s", resp2.Code, resp2.Body.String())
	}

	// Should be REVOKED
	active2, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active2 {
		t.Fatalf("expected REVOKED after full refund: active=%v err=%v", active2, err)
	}

	// Verify refund_completed event emitted
	evt := billingevent.New(datastore.New(org.Namespaced(ctx)))
	found, err := evt.Query().Filter("Type=", "refund_completed").Filter("ObjectId=", orderID).Get()
	if err != nil || !found {
		t.Fatalf("refund_completed event not found: err=%v found=%v", err, found)
	}
}

// TestFoundersEdition_DuplicateWebhookIdempotent verifies duplicate payment.completed is idempotent.
func TestFoundersEdition_DuplicateWebhookIdempotent(t *testing.T) {
	const secret = "whsec_fe_dup"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-dup", true)

	orderID := "sq_order_dup_666"
	userSub := "sub_dup"
	seedOrder(t, ctx, org, orderID, userSub, "founders-edition")

	body := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_dup_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_dup_%s",
			"object": {
				"id": "pay_dup_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))
	sig := squareSign(secret, testWebhookURL, body)

	// Deliver twice
	for i := 0; i < 2; i++ {
		resp := deliverWebhook(ctx, "fe-dup", secret, body, sig)
		if resp.Code != http.StatusOK {
			t.Fatalf("delivery %d returned %d: %s", i+1, resp.Code, resp.Body.String())
		}
	}

	// Should only have ONE entitlement
	rows, err := entitlement.FindByOrder(ctx, orderID)
	if err != nil {
		t.Fatalf("find by order: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 entitlement row, got %d", len(rows))
	}
	if !rows[0].Active {
		t.Fatal("expected entitlement to be active")
	}
}

// TestFoundersEdition_ForgedSignatureRejected verifies invalid signature is rejected.
func TestFoundersEdition_ForgedSignatureRejected(t *testing.T) {
	const secret = "whsec_fe_forge"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-forge", true)

	orderID := "sq_order_forge_777"
	userSub := "sub_forge"
	seedOrder(t, ctx, org, orderID, userSub, "founders-edition")

	body := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": "evt_forge_%s",
		"created_at": "%s",
		"data": {
			"type": "payment",
			"id": "pay_forge_%s",
			"object": {
				"id": "pay_forge_%s",
				"status": "COMPLETED",
				"reference_id": %q,
				"amount_money": {"amount": 9900, "currency": "USD"}
			}
		}
	}`, orderID, time.Now().UTC().Format(time.RFC3339), orderID, orderID, orderID))

	// Wrong signature (tampered)
	badSig := squareSign("wrong-secret", testWebhookURL, body)

	resp := deliverWebhook(ctx, "fe-forge", secret, body, badSig)
	if resp.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for forged signature, got %d: %s", resp.Code, resp.Body.String())
	}

	// Should NOT grant
	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active {
		t.Fatalf("expected NO grant with forged signature: active=%v err=%v", active, err)
	}
}

// TestFoundersEdition_PlanListExactFields verifies the plan catalog has exact fields.
func TestFoundersEdition_PlanListExactFields(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	plans, err := ReadPlans(ctx, "hanzo", "personal", nil)
	if err != nil {
		t.Fatalf("ReadPlans: %v", err)
	}

	var fe *PlanView
	for _, p := range plans {
		if p.Slug == "founders-edition" {
			fe = &p
			break
		}
	}
	if fe == nil {
		t.Fatal("founders-edition not found in plan list")
	}

	// Verify exact fields
	if fe.Interval != "one_time" {
		t.Errorf("Interval = %q, want one_time", fe.Interval)
	}
	if fe.Price != 9900 {
		t.Errorf("Price = %d, want 9900", fe.Price)
	}
	if fe.Currency != "usd" {
		t.Errorf("Currency = %q, want usd", fe.Currency)
	}
	if fe.Category != "personal" {
		t.Errorf("Category = %q, want personal", fe.Category)
	}
	if fe.Licensing == nil {
		t.Fatal("Licensing is nil")
	}
	if len(fe.Licensing.Products) != 1 || fe.Licensing.Products[0] != "founders-edition" {
		t.Errorf("Licensing.Products = %v, want [founders-edition]", fe.Licensing.Products)
	}
	if len(fe.Licensing.Apps) != 1 || fe.Licensing.Apps[0] != "*" {
		t.Errorf("Licensing.Apps = %v, want [*]", fe.Licensing.Apps)
	}
	if len(fe.Licensing.Features) != 2 || fe.Licensing.Features[0] != "apps.first_party" || fe.Licensing.Features[1] != "founders.lifetime" {
		t.Errorf("Licensing.Features = %v, want [apps.first_party, founders.lifetime]", fe.Licensing.Features)
	}
	if fe.Licensing.Seats == nil || *fe.Licensing.Seats != 1 {
		t.Errorf("Licensing.Seats = %v, want 1", fe.Licensing.Seats)
	}
	if !fe.Licensing.EarlyAccess {
		t.Error("Licensing.EarlyAccess = false, want true")
	}
}
