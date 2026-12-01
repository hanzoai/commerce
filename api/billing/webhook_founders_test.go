package billing

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/billingevent"
	"github.com/hanzoai/commerce/models/entitlement"
	ordermodel "github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/plan"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/util/test/ae"
)

func seedFoundersOrder(t *testing.T, ctx context.Context, org *organization.Organization, orderID, userSub, plan string) *ordermodel.Order {
	t.Helper()
	db := datastore.New(org.Namespaced(ctx))
	ord := ordermodel.New(db)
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

func foundersPaymentCompletedBody(eventID, paymentID, orderID string, amountCents int64, cur string) []byte {
	return []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.completed",
		"event_id": %q,
		"created_at": %q,
		"data": {
			"type": "payment",
			"id": %q,
			"object": {
				"payment": {
					"id": %q,
					"status": "COMPLETED",
					"reference_id": %q,
					"amount_money": {"amount": %d, "currency": %q}
				}
			}
		}
	}`, eventID, time.Now().UTC().Format(time.RFC3339), paymentID, paymentID, orderID, amountCents, cur))
}

func foundersRefundUpdatedBody(eventID, refundID, paymentID, status string, amountCents int64) []byte {
	return []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "refund.updated",
		"event_id": %q,
		"created_at": %q,
		"data": {
			"type": "refund",
			"id": %q,
			"object": {
				"refund": {
					"id": %q,
					"status": %q,
					"payment_id": %q,
					"amount_money": {"amount": %d, "currency": "USD"}
				}
			}
		}
	}`, eventID, time.Now().UTC().Format(time.RFC3339), refundID, refundID, status, paymentID, amountCents))
}

func readRespBody(r *http.Response) string {
	if r == nil || r.Body == nil {
		return ""
	}
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

func TestFoundersEdition_GrantOnValidPayment(t *testing.T) {
	const secret = "whsec_fe_grant"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-grant", true)

	orderID := "sq_order_grant_123"
	userSub := "sub_grant_user"
	seedFoundersOrder(t, ctx, org, orderID, userSub, "founders-edition")

	body := foundersPaymentCompletedBody("evt_grant_"+orderID, "pay_grant_"+orderID, orderID, 9900, "USD")
	resp := deliverWebhook(ctx, "fe-grant", secret, body, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.StatusCode, readRespBody(resp))
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active {
		t.Fatalf("expected active entitlement after grant: active=%v err=%v", active, err)
	}

	evt := billingevent.New(datastore.New(org.Namespaced(ctx)))
	found, err := evt.Query().Filter("Type=", "purchase_completed").Filter("ObjectId=", orderID).Get()
	if err != nil || !found {
		t.Fatalf("purchase_completed event not found: err=%v found=%v", err, found)
	}
}

func TestFoundersEdition_NoGrant_WrongAmount(t *testing.T) {
	const secret = "whsec_fe_noamt"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-noamt", true)

	orderID := "sq_order_noamt_456"
	userSub := "sub_noamt"
	seedFoundersOrder(t, ctx, org, orderID, userSub, "founders-edition")

	body := foundersPaymentCompletedBody("evt_noamt_"+orderID, "pay_noamt_"+orderID, orderID, 9901, "USD")
	resp := deliverWebhook(ctx, "fe-noamt", secret, body, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.StatusCode, readRespBody(resp))
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active {
		t.Fatalf("expected NO entitlement for wrong amount: active=%v err=%v", active, err)
	}
}

func TestFoundersEdition_NoGrant_WrongCurrency(t *testing.T) {
	const secret = "whsec_fe_nocur"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-nocur", true)

	orderID := "sq_order_nocur_789"
	userSub := "sub_nocur"
	seedFoundersOrder(t, ctx, org, orderID, userSub, "founders-edition")

	body := foundersPaymentCompletedBody("evt_nocur_"+orderID, "pay_nocur_"+orderID, orderID, 9900, "EUR")
	resp := deliverWebhook(ctx, "fe-nocur", secret, body, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.StatusCode, readRespBody(resp))
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active {
		t.Fatalf("expected NO entitlement for wrong currency: active=%v err=%v", active, err)
	}
}

func TestFoundersEdition_NoGrant_WrongPlan(t *testing.T) {
	const secret = "whsec_fe_noplan"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-noplan", true)

	orderID := "sq_order_noplan_999"
	userSub := "sub_noplan"
	seedFoundersOrder(t, ctx, org, orderID, userSub, "some-other-plan")

	body := foundersPaymentCompletedBody("evt_noplan_"+orderID, "pay_noplan_"+orderID, orderID, 9900, "USD")
	resp := deliverWebhook(ctx, "fe-noplan", secret, body, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.StatusCode, readRespBody(resp))
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active {
		t.Fatalf("expected NO entitlement for wrong plan: active=%v err=%v", active, err)
	}
}

func TestFoundersEdition_NoGrant_UnknownUser(t *testing.T) {
	const secret = "whsec_fe_nouser"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-nouser", true)

	orderID := "sq_order_nouser_111"
	db := datastore.New(org.Namespaced(ctx))
	ord := ordermodel.New(db)
	ord.SetId(orderID)
	ord.Metadata = map[string]interface{}{
		"hanzo_org": org.Name,
		"plan":      "founders-edition",
	}
	ord.MustCreate()

	body := foundersPaymentCompletedBody("evt_nouser_"+orderID, "pay_nouser_"+orderID, orderID, 9900, "USD")
	resp := deliverWebhook(ctx, "fe-nouser", secret, body, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.StatusCode, readRespBody(resp))
	}

	rows, err := entitlement.FindByOrder(ctx, orderID)
	if err != nil || len(rows) > 0 {
		t.Fatalf("expected NO entitlement for missing user: rows=%d err=%v", len(rows), err)
	}
}

func TestFoundersEdition_GrantPersistsOnReRead(t *testing.T) {
	const secret = "whsec_fe_persist"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-persist", true)

	orderID := "sq_order_persist_222"
	userSub := "sub_persist"
	seedFoundersOrder(t, ctx, org, orderID, userSub, "founders-edition")

	body := foundersPaymentCompletedBody("evt_persist_"+orderID, "pay_persist_"+orderID, orderID, 9900, "USD")
	resp := deliverWebhook(ctx, "fe-persist", secret, body, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.StatusCode, readRespBody(resp))
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active {
		t.Fatalf("expected active after grant: active=%v err=%v", active, err)
	}

	ctx2 := ae.NewContext()
	defer ctx2.Close()
	active2, err := entitlement.IsActive(ctx2, org.Name, userSub, "founders-edition")
	if err != nil || !active2 {
		t.Fatalf("expected active on fresh read: active=%v err=%v", active2, err)
	}
}

func TestFoundersEdition_PartialRefundStaysActive(t *testing.T) {
	const secret = "whsec_fe_partial"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-partial", true)

	orderID := "sq_order_partial_333"
	userSub := "sub_partial"
	seedFoundersOrder(t, ctx, org, orderID, userSub, "founders-edition")

	paymentID := "pay_grant_" + orderID
	grantBody := foundersPaymentCompletedBody("evt_grant_"+orderID, paymentID, orderID, 9900, "USD")
	resp := deliverWebhook(ctx, "fe-partial", secret, grantBody, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("grant webhook returned %d: %s", resp.StatusCode, readRespBody(resp))
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active {
		t.Fatalf("expected active after grant: active=%v err=%v", active, err)
	}

	refundBody := foundersRefundUpdatedBody("evt_refund_partial_"+orderID, "ref_partial_"+orderID, paymentID, "COMPLETED", 1000)
	resp2 := deliverWebhook(ctx, "fe-partial", secret, refundBody, "")
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("refund webhook returned %d: %s", resp2.StatusCode, readRespBody(resp2))
	}

	active2, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active2 {
		t.Fatalf("expected STILL active after partial refund: active=%v err=%v", active2, err)
	}
}

func TestFoundersEdition_FailedRefundStaysActive(t *testing.T) {
	const secret = "whsec_fe_failed"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-failed", true)

	orderID := "sq_order_failed_444"
	userSub := "sub_failed"
	seedFoundersOrder(t, ctx, org, orderID, userSub, "founders-edition")

	paymentID := "pay_grant_" + orderID
	grantBody := foundersPaymentCompletedBody("evt_grant_"+orderID, paymentID, orderID, 9900, "USD")
	resp := deliverWebhook(ctx, "fe-failed", secret, grantBody, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("grant webhook returned %d: %s", resp.StatusCode, readRespBody(resp))
	}

	refundBody := foundersRefundUpdatedBody("evt_refund_failed_"+orderID, "ref_failed_"+orderID, paymentID, "FAILED", 9900)
	resp2 := deliverWebhook(ctx, "fe-failed", secret, refundBody, "")
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("refund webhook returned %d: %s", resp2.StatusCode, readRespBody(resp2))
	}

	active2, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active2 {
		t.Fatalf("expected STILL active after failed refund: active=%v err=%v", active2, err)
	}
}

func TestFoundersEdition_FullRefundRevokes(t *testing.T) {
	const secret = "whsec_fe_full"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-full", true)

	orderID := "sq_order_full_555"
	userSub := "sub_full"
	seedFoundersOrder(t, ctx, org, orderID, userSub, "founders-edition")

	paymentID := "pay_grant_" + orderID
	grantBody := foundersPaymentCompletedBody("evt_grant_"+orderID, paymentID, orderID, 9900, "USD")
	resp := deliverWebhook(ctx, "fe-full", secret, grantBody, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("grant webhook returned %d: %s", resp.StatusCode, readRespBody(resp))
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || !active {
		t.Fatalf("expected active after grant: active=%v err=%v", active, err)
	}

	refundBody := foundersRefundUpdatedBody("evt_refund_full_"+orderID, "ref_full_"+orderID, paymentID, "COMPLETED", 9900)
	resp2 := deliverWebhook(ctx, "fe-full", secret, refundBody, "")
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("refund webhook returned %d: %s", resp2.StatusCode, readRespBody(resp2))
	}

	active2, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active2 {
		t.Fatalf("expected REVOKED after full refund: active=%v err=%v", active2, err)
	}

	evt := billingevent.New(datastore.New(org.Namespaced(ctx)))
	found, err := evt.Query().Filter("Type=", "refund_completed").Filter("ObjectId=", orderID).Get()
	if err != nil || !found {
		t.Fatalf("refund_completed event not found: err=%v found=%v", err, found)
	}

	// Subsequent payment.updated / replayed payment.completed after full refund must NOT resurrect the grant.
	replayBody := []byte(fmt.Sprintf(`{
		"merchant_id": "M1",
		"type": "payment.updated",
		"event_id": %q,
		"created_at": %q,
		"data": {
			"type": "payment",
			"id": %q,
			"object": {
				"payment": {
					"id": %q,
					"status": "COMPLETED",
					"reference_id": %q,
					"amount_money": {"amount": 9900, "currency": "USD"}
				}
			}
		}
	}`, "evt_replay_after_refund_"+orderID, time.Now().UTC().Format(time.RFC3339), paymentID, paymentID, orderID))
	resp3 := deliverWebhook(ctx, "fe-full", secret, replayBody, "")
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("post-refund payment.updated returned %d: %s", resp3.StatusCode, readRespBody(resp3))
	}
	active3, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active3 {
		t.Fatalf("expected STILL REVOKED after post-refund payment.updated: active=%v err=%v", active3, err)
	}
}

func TestFoundersEdition_DuplicateWebhookIdempotent(t *testing.T) {
	const secret = "whsec_fe_dup"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-dup", true)

	orderID := "sq_order_dup_666"
	userSub := "sub_dup"
	seedFoundersOrder(t, ctx, org, orderID, userSub, "founders-edition")

	for _, evtID := range []string{"evt_dup_1_" + orderID, "evt_dup_1_" + orderID, "evt_dup_2_" + orderID} {
		body := foundersPaymentCompletedBody(evtID, "pay_dup_"+orderID, orderID, 9900, "USD")
		resp := deliverWebhook(ctx, "fe-dup", secret, body, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("delivery %s returned %d: %s", evtID, resp.StatusCode, readRespBody(resp))
		}
	}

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

func TestFoundersEdition_ForgedSignatureRejected(t *testing.T) {
	const secret = "whsec_fe_forge"
	registerSquare(t, secret)
	ctx := ae.NewContext()
	defer ctx.Close()
	org := webhookOrg(t, ctx, "fe-forge", true)

	orderID := "sq_order_forge_777"
	userSub := "sub_forge"
	seedFoundersOrder(t, ctx, org, orderID, userSub, "founders-edition")

	body := foundersPaymentCompletedBody("evt_forge_"+orderID, "pay_forge_"+orderID, orderID, 9900, "USD")
	badSig := squareSign("wrong-secret", testWebhookURL, body)

	resp := deliverWebhook(ctx, "fe-forge", secret, body, badSig)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for forged signature, got %d: %s", resp.StatusCode, readRespBody(resp))
	}

	active, err := entitlement.IsActive(ctx, org.Name, userSub, "founders-edition")
	if err != nil || active {
		t.Fatalf("expected NO grant with forged signature: active=%v err=%v", active, err)
	}
}

func TestFoundersEdition_PlanListExactFields(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	if _, _, err := SeedPlans(ctx); err != nil {
		t.Fatalf("SeedPlans: %v", err)
	}

	plans, err := ReadPlans(ctx, "pay.hanzo.ai", "personal", nil)
	if err != nil {
		t.Fatalf("ReadPlans: %v", err)
	}

	var fe *PlanView
	for i := range plans {
		if plans[i].Slug == "founders-edition" {
			fe = &plans[i]
			break
		}
	}
	if fe == nil {
		t.Fatal("founders-edition not found in plan list")
	}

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

func TestFoundersEdition_SeededIntoExistingAuthority(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	// Simulate an already-seeded production authority predating founders-edition.
	db := plan.AuthorityDB(ctx)
	var preFounders []*plan.Plan
	for _, r := range SeedRows() {
		if r.Slug != "founders-edition" {
			preFounders = append(preFounders, r)
		}
	}
	if _, _, err := plan.Seed(db, preFounders); err != nil {
		t.Fatalf("pre-seed: %v", err)
	}

	// Boot SeedPlans on the held authority: founders-edition must be inserted once.
	created, _, err := SeedPlans(ctx)
	if err != nil {
		t.Fatalf("SeedPlans on existing authority: %v", err)
	}
	if created != 1 {
		t.Fatalf("created = %d, want 1 (founders-edition)", created)
	}

	plans, err := ReadPlans(ctx, "pay.hanzo.ai", "personal", nil)
	if err != nil {
		t.Fatalf("ReadPlans: %v", err)
	}
	found := false
	for _, p := range plans {
		if p.Slug == "founders-edition" && p.Interval == "one_time" && p.Price == 9900 {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("founders-edition missing from ReadPlans after SeedPlans on existing authority")
	}

	// If a SuperAdmin later archives founders-edition, re-running SeedPlans must NOT resurrect it.
	row := plan.New(db)
	ok, err := row.Query().Filter("Slug=", "founders-edition").Get()
	if err != nil || !ok {
		t.Fatalf("load founders-edition: ok=%v err=%v", ok, err)
	}
	row.Status = plan.StatusArchived
	if err := row.Update(); err != nil {
		t.Fatalf("archive founders-edition: %v", err)
	}
	created2, _, err := SeedPlans(ctx)
	if err != nil {
		t.Fatalf("re-seed after archive: %v", err)
	}
	if created2 != 0 {
		t.Fatalf("created after archive = %d, want 0", created2)
	}
	row2 := plan.New(db)
	if ok, err := row2.Query().Filter("Slug=", "founders-edition").Get(); err != nil || !ok || row2.Status != plan.StatusArchived {
		t.Fatalf("archived founders-edition must stay archived: ok=%v status=%q err=%v", ok, row2.Status, err)
	}
}
