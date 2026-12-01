package billing

import (
	"net/http"
	"testing"
	"time"

	"github.com/hanzoai/commerce/billing/engine"
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/entitlement"
	"github.com/hanzoai/commerce/models/subscription"
	"github.com/hanzoai/commerce/payment/processor"
	"github.com/hanzoai/commerce/util/test/ae"
)

func TestFoundersEdition_SubscribeWithCard_OneTimeLifetimeAndNoAutoReload(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	org := moneyOrg("fe-card")
	m := squareMock("cust_fe1", "ccof_fe1", "sqpay_fe1")
	withFakeSquare(t, m)

	// Reject recurring intervals on a one-time SKU BEFORE touching the card.
	for _, badInterval := range []string{"month", "year"} {
		bad := invokeSubscribeCard(org, ctx, `{"sourceId":"cnon:ok","planId":"founders-edition","interval":"`+badInterval+`"}`, nil)
		if bad.StatusCode != http.StatusBadRequest {
			t.Fatalf("interval=%s status=%d, want 400", badInterval, bad.StatusCode)
		}
	}
	if m.chargeCalls != 0 {
		t.Fatalf("expected 0 card charges after invalid intervals, got %d", m.chargeCalls)
	}

	// Explicit interval="one_time" succeeds, charges exactly $99.00, arms NO auto-reload,
	// grants durable entitlement, confirms via ReadOrder, and is never due for renewal.
	hdr := map[string]string{"X-Idempotency-Key": "fe-idem-1"}
	resp := invokeSubscribeCard(org, ctx, `{"sourceId":"cnon:ok","planId":"founders-edition","interval":"one_time"}`, hdr)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("founders-edition checkout status=%d, want 201", resp.StatusCode)
	}
	body := jsonBody(t, resp)
	if got := int64(body["amountCents"].(float64)); got != 9900 {
		t.Fatalf("amountCents=%d, want 9900", got)
	}
	if got := body["interval"]; got != "one_time" {
		t.Fatalf("interval=%v, want one_time", got)
	}
	if _, hasReload := body["reload"]; hasReload && body["reload"] != nil {
		t.Fatalf("founders-edition must NOT arm auto-reload, got reload=%v", body["reload"])
	}
	subID, _ := body["subscriptionId"].(string)
	if subID == "" {
		t.Fatal("missing subscriptionId in Founders receipt")
	}

	db := datastore.New(org.Namespaced(ctx))
	sub := parentSub(t, db, "fe-card", "founders-edition")
	if sub == nil || sub.Status != subscription.Active {
		t.Fatalf("expected active founders-edition row, got %+v", sub)
	}
	if !sub.PeriodEnd.IsZero() {
		t.Fatalf("one-time founders-edition PeriodEnd=%v, want zero", sub.PeriodEnd)
	}
	if engine.IsDue(sub, time.Now().Add(400*24*time.Hour)) {
		t.Fatal("one-time founders-edition must NEVER become due for renewal")
	}
	if !Unlocks(ctx, sub, time.Now().Add(400*24*time.Hour)) {
		t.Fatal("active payment-backed founders-edition should unlock perpetually")
	}

	active, err := entitlement.IsActive(ctx, org.Name, "fe-card", "founders-edition")
	if err != nil || !active {
		t.Fatalf("entitlement.IsActive = (%v, %v), want (true, nil)", active, err)
	}

	// Authoritative order receipt read (used by hanzo-inc/cloud ResolveCallerEntitlement).
	ord, fault := ReadOrder(ctx, org, "fe-card", subID)
	if fault != nil || ord == nil {
		t.Fatalf("ReadOrder(%s) failed: %+v", subID, fault)
	}
	if ord.Status != "paid" || ord.Plan != "founders-edition" || ord.TotalCents != 9900 || ord.Currency != "usd" {
		t.Fatalf("ReadOrder = %+v, want paid founders-edition 9900 usd", ord)
	}

	// Same idempotency key replays receipt with zero extra charge.
	replay := invokeSubscribeCard(org, ctx, `{"sourceId":"cnon:ok2","planId":"founders-edition","interval":"one_time"}`, hdr)
	if replay.StatusCode != http.StatusOK {
		t.Fatalf("idempotent replay status=%d, want 200", replay.StatusCode)
	}
	if m.chargeCalls != 1 {
		t.Fatalf("idempotent replay charged card %d times, want 1", m.chargeCalls)
	}

	// New idempotency key for same user who already holds Founders Edition is refused 409 before charge.
	dup := invokeSubscribeCard(org, ctx, `{"sourceId":"cnon:ok3","planId":"founders-edition"}`, map[string]string{"X-Idempotency-Key": "fe-idem-2"})
	if dup.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate Founders purchase status=%d, want 409", dup.StatusCode)
	}
	if m.chargeCalls != 1 {
		t.Fatalf("duplicate purchase charged card %d times, want 1", m.chargeCalls)
	}
}

func TestFoundersEdition_CoexistsWithRecurringAISubscriptionBothDirections(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	// Direction 1: Existing Pro subscriber buys Founders Edition -> Pro stays active and serves allotment.
	org1 := moneyOrg("fe-coexist-1")
	m1 := squareMock("cust_c1", "ccof_c1", "sqpay_c1_pro")
	withFakeSquare(t, m1)

	rPro := invokeSubscribeCard(org1, ctx, `{"sourceId":"cnon:pro","planId":"pro-3x"}`, map[string]string{"X-Idempotency-Key": "c1-pro"})
	if rPro.StatusCode != http.StatusCreated {
		t.Fatalf("pro-3x status=%d, want 201", rPro.StatusCode)
	}
	m1.chargeRef = "sqpay_c1_fe"
	rFE := invokeSubscribeCard(org1, ctx, `{"sourceId":"cnon:fe","planId":"founders-edition"}`, map[string]string{"X-Idempotency-Key": "c1-fe"})
	if rFE.StatusCode != http.StatusCreated {
		t.Fatalf("founders-edition after pro-3x status=%d, want 201", rFE.StatusCode)
	}

	db1 := datastore.New(org1.Namespaced(ctx))
	proSub := parentSub(t, db1, "fe-coexist-1", "pro-3x")
	if proSub == nil || proSub.Status != subscription.Active {
		t.Fatalf("pro-3x was canceled or missing after Founders purchase: %+v", proSub)
	}
	if got := subscriptionPlanSlug(db1, "fe-coexist-1", org1.TestMode()); got != "pro-3x" {
		t.Fatalf("subscriptionPlanSlug = %q, want pro-3x (Founders must not shadow AI allotment)", got)
	}
	if active, err := entitlement.IsActive(ctx, org1.Name, "fe-coexist-1", "founders-edition"); err != nil || !active {
		t.Fatalf("founders entitlement = (%v, %v), want active", active, err)
	}

	// Direction 2: Founders holder later buys Pro -> Founders stays active & entitled alongside Pro.
	org2 := moneyOrg("fe-coexist-2")
	m2 := squareMock("cust_c2", "ccof_c2", "sqpay_c2_fe")
	withFakeSquare(t, m2)

	rFE2 := invokeSubscribeCard(org2, ctx, `{"sourceId":"cnon:fe2","planId":"founders-edition"}`, map[string]string{"X-Idempotency-Key": "c2-fe"})
	if rFE2.StatusCode != http.StatusCreated {
		t.Fatalf("founders-edition first status=%d, want 201", rFE2.StatusCode)
	}
	m2.chargeRef = "sqpay_c2_pro"
	rPro2 := invokeSubscribeCard(org2, ctx, `{"sourceId":"cnon:pro2","planId":"pro-3x"}`, map[string]string{"X-Idempotency-Key": "c2-pro"})
	if rPro2.StatusCode != http.StatusCreated {
		t.Fatalf("pro-3x after founders status=%d, want 201", rPro2.StatusCode)
	}

	db2 := datastore.New(org2.Namespaced(ctx))
	feSub2 := parentSub(t, db2, "fe-coexist-2", "founders-edition")
	if feSub2 == nil || feSub2.Status != subscription.Active {
		t.Fatalf("founders-edition was canceled after pro-3x purchase: %+v", feSub2)
	}
	if active, err := entitlement.IsActive(ctx, org2.Name, "fe-coexist-2", "founders-edition"); err != nil || !active {
		t.Fatalf("founders entitlement lost after pro-3x purchase: (%v, %v)", active, err)
	}
	if got := subscriptionPlanSlug(db2, "fe-coexist-2", org2.TestMode()); got != "pro-3x" {
		t.Fatalf("subscriptionPlanSlug = %q, want pro-3x", got)
	}
}

func TestFoundersEdition_FullRefundRevokesCardEntitlementAndAllowsRepurchase(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	org := moneyOrg("fe-refund")
	m := squareMock("cust_ref", "ccof_ref", "sqpay_ref_1")
	withFakeSquare(t, m)

	resp := invokeSubscribeCard(org, ctx, `{"sourceId":"cnon:ok","planId":"founders-edition"}`, map[string]string{"X-Idempotency-Key": "ref-buy-1"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("initial buy status=%d, want 201", resp.StatusCode)
	}
	subID := jsonBody(t, resp)["subscriptionId"].(string)
	db := datastore.New(org.Namespaced(ctx))

	// Partial refund ($20 of $99) leaves entitlement active.
	partialEvt := &processor.WebhookEvent{
		ID:        "evt_ref_partial",
		Type:      "refund.updated",
		Processor: processor.Square,
		Data: map[string]interface{}{
			"refund": map[string]interface{}{
				"id":           "rf_partial_1",
				"status":       "COMPLETED",
				"payment_id":   "sqpay_ref_1",
				"amount_money": map[string]interface{}{"amount": float64(2000), "currency": "USD"},
			},
		},
	}
	if err := applyClawbackEvent(ctx, db, org, partialEvt); err != nil {
		t.Fatalf("partial refund clawback: %v", err)
	}
	if active, err := entitlement.IsActive(ctx, org.Name, "fe-refund", "founders-edition"); err != nil || !active {
		t.Fatalf("partial refund must keep Founders active: (%v, %v)", active, err)
	}

	// Remaining refund ($79 -> cumulative $99 == AmountPaid) revokes entitlement and flips ReadOrder to refunded.
	restEvt := &processor.WebhookEvent{
		ID:        "evt_ref_rest",
		Type:      "refund.updated",
		Processor: processor.Square,
		Data: map[string]interface{}{
			"refund": map[string]interface{}{
				"id":           "rf_rest_2",
				"status":       "COMPLETED",
				"payment_id":   "sqpay_ref_1",
				"amount_money": map[string]interface{}{"amount": float64(7900), "currency": "USD"},
			},
		},
	}
	if err := applyClawbackEvent(ctx, db, org, restEvt); err != nil {
		t.Fatalf("full refund clawback: %v", err)
	}
	if active, err := entitlement.IsActive(ctx, org.Name, "fe-refund", "founders-edition"); err != nil || active {
		t.Fatalf("full refund must revoke Founders entitlement: (%v, %v)", active, err)
	}
	ord, fault := ReadOrder(ctx, org, "fe-refund", subID)
	if fault != nil || ord == nil || ord.Status != "refunded" {
		t.Fatalf("ReadOrder after full refund = (%+v, %+v), want status=refunded", ord, fault)
	}

	// Legitimate repurchase under a new idempotency key succeeds and mints a fresh active entitlement.
	m.chargeRef = "sqpay_ref_2"
	rebuy := invokeSubscribeCard(org, ctx, `{"sourceId":"cnon:ok2","planId":"founders-edition"}`, map[string]string{"X-Idempotency-Key": "ref-buy-2"})
	if rebuy.StatusCode != http.StatusCreated {
		t.Fatalf("repurchase after refund status=%d, want 201", rebuy.StatusCode)
	}
	if active, err := entitlement.IsActive(ctx, org.Name, "fe-refund", "founders-edition"); err != nil || !active {
		t.Fatalf("repurchase should re-activate Founders entitlement: (%v, %v)", active, err)
	}
}
