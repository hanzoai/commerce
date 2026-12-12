package store

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/mail"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
)

// replayApprover models Hanzo Auto's exact same-key receipt replay semantics:
// once approved, Consume returns true on every retry for the same (org, key, digest).
// This proves that approval receipt replay NEVER authorizes a blind second external send.
type replayApprover struct {
	mu           sync.Mutex
	allowedOrg   string
	allowedKey   string
	allowedDig   string
	consumeCalls int
	onConsume    func(call int)
}

func (a *replayApprover) Request(_ context.Context, org *organization.Organization, r ApprovalRequest) (ApprovalRef, error) {
	if org == nil || org.Name == "" || r.Key == "" || r.Digest == "" {
		return ApprovalRef{}, errors.New("invalid approval request")
	}
	return ApprovalRef{ID: r.Key, Digest: r.Digest}, nil
}

func (a *replayApprover) Consume(_ context.Context, org *organization.Organization, ref ApprovalRef, scope string) (bool, error) {
	a.mu.Lock()
	a.consumeCalls++
	call := a.consumeCalls
	hook := a.onConsume
	allowed := org != nil && org.Name == a.allowedOrg && scope == msgScope &&
		(a.allowedKey == "" || ref.ID == a.allowedKey) &&
		(a.allowedDig == "" || ref.Digest == a.allowedDig)
	a.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	return allowed, nil
}

func (a *replayApprover) calls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.consumeCalls
}

// fakeOrderMailer is an offline fake-transport OrderMailer that records every
// external send attempt and lets tests inject acceptance, timeouts, or delays.
type fakeOrderMailer struct {
	mu       sync.Mutex
	received []OrderMailMessage
	decide   func(ctx context.Context, msg OrderMailMessage) (OrderMailReceipt, error)
}

func (m *fakeOrderMailer) SendOrderMail(ctx context.Context, msg OrderMailMessage) (OrderMailReceipt, error) {
	m.mu.Lock()
	m.received = append(m.received, msg)
	fn := m.decide
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, msg)
	}
	return OrderMailReceipt{Provider: "fake-mail", MessageID: "msg_" + msg.EffectID[:12]}, nil
}

func (m *fakeOrderMailer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.received)
}

func (m *fakeOrderMailer) msgs() []OrderMailMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]OrderMailMessage(nil), m.received...)
}

// setupPaidOrderWithQueuedConfirmation creates a paid order with a queued,
// un-dispatched confirmation message and installs deterministic clock/hook cleanup.
func setupPaidOrderWithQueuedConfirmation(t *testing.T) (*fx, string, *atomic.Int64) {
	t.Helper()
	f := checkoutEnv(t, 5)
	prevOrderMail := OrderMail
	prevOnReconcile := OnOrderMailReconcile
	prevNow := mailNow
	prevMutate := mailMutate
	t.Cleanup(func() {
		OrderMail = prevOrderMail
		OnOrderMailReconcile = prevOnReconcile
		mailNow = prevNow
		mailMutate = prevMutate
	})

	clock := &atomic.Int64{}
	clock.Store(time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC).Unix())
	mailNow = func() time.Time { return time.Unix(clock.Load(), 0).UTC() }

	// Withhold during checkout so the confirmation is queued in `pending` state.
	Approvals = fnApprover(func(context.Context, *organization.Organization, string, string, string) (bool, error) {
		return false, nil
	})
	r := f.complete(f.shopper(1), `{"payment_method_id":"pm_card_visa"}`)
	if r.code != 200 {
		t.Fatalf("complete checkout: %d %s", r.code, r.body)
	}
	orderID := r.orderID()
	intent, ok := OrderMailIntentOf(f.order(orderID), "confirmation")
	if !ok || intent.State != OrderMailPending || intent.EffectID == "" || intent.Tenant != "carbon" {
		t.Fatalf("initial queued intent = (%+v, %v), want pending with effect_id and tenant=carbon", intent, ok)
	}
	return f, orderID, clock
}

// Scenario (a): Provider accepts, then worker crashes/SIGKILLs before completion
// checkpoint -> stale lease recovery sees `dispatching`, moves to `reconcile_required`,
// provider send count == 1 (ZERO duplicate send even though Auto replays true).
func TestCustomerMailRecovery_ProviderAcceptsThenSIGKILLBeforeCheckpoint(t *testing.T) {
	f, orderID, clock := setupPaidOrderWithQueuedConfirmation(t)
	initialIntent, _ := OrderMailIntentOf(f.order(orderID), "confirmation")

	ap := &replayApprover{allowedOrg: "carbon", allowedKey: orderID + ":confirmation", allowedDig: initialIntent.Digest}
	Approvals = ap

	mailer := &fakeOrderMailer{}
	OrderMail = mailer

	var reconcileHooks atomic.Int32
	OnOrderMailReconcile = func(_ context.Context, intent OrderMailIntent) {
		if intent.State == OrderMailReconcileRequired {
			reconcileHooks.Add(1)
		}
	}

	// Simulate worker SIGKILL immediately after provider accepts: confirm and
	// fallback reconcile writes never execute, leaving `dispatching` on disk.
	var simulateCrash atomic.Bool
	simulateCrash.Store(true)
	mailMutate = func(db *datastore.Datastore, id, phase string, fn func(o *order.Order) bool) (*order.Order, bool, error) {
		if simulateCrash.Load() && (phase == "confirm" || phase == "reconcile") {
			return nil, false, errors.New("simulated SIGKILL before checkpoint")
		}
		return mutateOrder(db, id, fn)
	}

	_, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
	if !errors.Is(err, ErrMailReconcileRequired) {
		t.Fatalf("crashed worker err = %v, want ErrMailReconcileRequired", err)
	}
	if mailer.count() != 1 {
		t.Fatalf("provider sends after first dispatch = %d, want 1", mailer.count())
	}
	afterCrash, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
	if afterCrash.State != OrderMailDispatching {
		t.Fatalf("state after SIGKILL = %s, want dispatching", afterCrash.State)
	}

	// Process restarts (no longer crashing).
	simulateCrash.Store(false)

	// Retry BEFORE lease expiry -> in-flight, ZERO second send.
	if _, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation"); !errors.Is(err, ErrMailInFlight) {
		t.Fatalf("retry before lease expiry = %v, want ErrMailInFlight", err)
	}
	if mailer.count() != 1 {
		t.Fatalf("provider sends before lease expiry = %d, want 1", mailer.count())
	}

	// Advance clock past fxLease (2m + 5s) and run concurrent recovery sweeps.
	// Auto approver WOULD replay `true` on same key, yet recovery MUST fence
	// `dispatching` -> `reconcile_required` and NEVER call the mail provider again.
	clock.Add(int64((fxLease + 5*time.Second) / time.Second))
	f.racers(8, func(int) {
		_, _ = DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
		_, _ = SweepCheckouts(f.env.ctx, time.Unix(clock.Load(), 0).UTC())
	})

	finalIntent, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
	if finalIntent.State != OrderMailReconcileRequired {
		t.Fatalf("final state = %s, want reconcile_required", finalIntent.State)
	}
	if finalIntent.ReconcileReason != "stale_dispatching_lease" {
		t.Fatalf("reconcile_reason = %q, want stale_dispatching_lease", finalIntent.ReconcileReason)
	}
	if mailer.count() != 1 {
		t.Fatalf("provider send count after stale lease recovery = %d, want 1 (ZERO duplicate send)", mailer.count())
	}
	if reconcileHooks.Load() != 1 {
		t.Fatalf("OnOrderMailReconcile notifications = %d, want 1", reconcileHooks.Load())
	}

	// Verify reconciliation event was emitted without customer PII.
	f.mu.Lock()
	var recEvents []map[string]any
	for _, ev := range f.events {
		if ev["state"] == string(OrderMailReconcileRequired) {
			recEvents = append(recEvents, ev)
		}
	}
	f.mu.Unlock()
	if len(recEvents) != 1 {
		t.Fatalf("reconcile events = %d, want 1", len(recEvents))
	}
	if _, hasEmail := recEvents[0]["email"]; hasEmail {
		t.Fatalf("reconcile event leaked email PII: %+v", recEvents[0])
	}
}

// Scenario (b): Ambiguous provider timeout / uncertain transport error -> moves
// immediately to `reconcile_required`, provider send count == 1 (ZERO blind resend).
func TestCustomerMailRecovery_AmbiguousProviderTimeoutNeverBlindResends(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{name: "context_deadline_exceeded", err: context.DeadlineExceeded},
		{name: "net_io_timeout", err: &net.OpError{Op: "read", Net: "tcp", Err: errors.New("i/o timeout")}},
		{name: "transport_reset", err: errors.New("unexpected EOF from mail provider")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, orderID, clock := setupPaidOrderWithQueuedConfirmation(t)
			initialIntent, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
			Approvals = &replayApprover{allowedOrg: "carbon", allowedKey: orderID + ":confirmation", allowedDig: initialIntent.Digest}

			mailer := &fakeOrderMailer{
				decide: func(context.Context, OrderMailMessage) (OrderMailReceipt, error) {
					return OrderMailReceipt{}, tc.err
				},
			}
			OrderMail = mailer

			intent, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
			if !errors.Is(err, ErrMailReconcileRequired) {
				t.Fatalf("ambiguous provider error = %v, want ErrMailReconcileRequired", err)
			}
			if intent.State != OrderMailReconcileRequired || !strings.Contains(intent.ReconcileReason, "ambiguous_provider_error") {
				t.Fatalf("intent = %+v, want reconcile_required with ambiguous_provider_error", intent)
			}

			// Repeated retries and sweeps past lease expiry must NEVER blind-resend.
			clock.Add(int64((fxLease + time.Minute) / time.Second))
			f.racers(6, func(int) {
				_, _ = DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
				_, _ = SweepCheckouts(f.env.ctx, time.Unix(clock.Load(), 0).UTC())
			})
			if mailer.count() != 1 {
				t.Fatalf("provider send count = %d, want 1 (ZERO blind resend)", mailer.count())
			}
		})
	}
}

// Contrast for (b): A definitive pre-submission failure (mail.ErrNoSender, zero
// bytes sent) safely releases back to pending so dispatch succeeds once wired.
func TestCustomerMailRecovery_DefinitivePreSendFailureAllowsSafeRetry(t *testing.T) {
	f, orderID, _ := setupPaidOrderWithQueuedConfirmation(t)
	initialIntent, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
	Approvals = &replayApprover{allowedOrg: "carbon", allowedKey: orderID + ":confirmation", allowedDig: initialIntent.Digest}

	var calls atomic.Int32
	OrderMail = &fakeOrderMailer{
		decide: func(context.Context, OrderMailMessage) (OrderMailReceipt, error) {
			if calls.Add(1) == 1 {
				return OrderMailReceipt{}, mail.ErrNoSender
			}
			return OrderMailReceipt{Provider: "postbox", MessageID: "msg_retry_ok"}, nil
		},
	}

	if _, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation"); !errors.Is(err, mail.ErrNoSender) {
		t.Fatalf("first attempt err = %v, want mail.ErrNoSender", err)
	}
	mid, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
	if mid.State != OrderMailPending {
		t.Fatalf("state after pre-send ErrNoSender = %s, want pending", mid.State)
	}

	confirmed, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
	if err != nil || confirmed.State != OrderMailConfirmed || confirmed.ProviderMessageID != "msg_retry_ok" {
		t.Fatalf("second attempt = (%+v, %v), want confirmed with msg_retry_ok", confirmed, err)
	}
}

// Scenario (c): Provider accepts, then completion checkpoint write fails ->
// recovery does NOT blindly resend; state held for reconciliation, send count == 1.
func TestCustomerMailRecovery_ProviderAcceptsThenCompletionCheckpointWriteFails(t *testing.T) {
	t.Run("transient_confirm_error_records_reconcile_with_receipt", func(t *testing.T) {
		f, orderID, clock := setupPaidOrderWithQueuedConfirmation(t)
		initialIntent, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
		Approvals = &replayApprover{allowedOrg: "carbon", allowedKey: orderID + ":confirmation", allowedDig: initialIntent.Digest}

		mailer := &fakeOrderMailer{
			decide: func(context.Context, OrderMailMessage) (OrderMailReceipt, error) {
				return OrderMailReceipt{Provider: "ses", MessageID: "ses_accepted_99"}, nil
			},
		}
		OrderMail = mailer

		mailMutate = func(db *datastore.Datastore, id, phase string, fn func(o *order.Order) bool) (*order.Order, bool, error) {
			if phase == "confirm" {
				return nil, false, errors.New("datastore confirm checkpoint write failed")
			}
			return mutateOrder(db, id, fn)
		}

		intent, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
		if !errors.Is(err, ErrMailReconcileRequired) {
			t.Fatalf("err = %v, want ErrMailReconcileRequired", err)
		}
		if intent.State != OrderMailReconcileRequired || !strings.Contains(intent.ReconcileReason, "completion_checkpoint_failed") {
			t.Fatalf("intent = %+v, want reconcile_required with completion_checkpoint_failed", intent)
		}
		if intent.Provider != "ses" || intent.ProviderMessageID != "ses_accepted_99" {
			t.Fatalf("lost provider receipt on reconcile: %+v", intent)
		}

		clock.Add(int64((fxLease + time.Minute) / time.Second))
		for i := 0; i < 4; i++ {
			_, _ = SweepCheckouts(f.env.ctx, time.Unix(clock.Load(), 0).UTC())
		}
		if mailer.count() != 1 {
			t.Fatalf("provider send count = %d, want 1", mailer.count())
		}
	})

	t.Run("persistent_checkpoint_outage_then_stale_recovery", func(t *testing.T) {
		f, orderID, clock := setupPaidOrderWithQueuedConfirmation(t)
		initialIntent, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
		Approvals = &replayApprover{allowedOrg: "carbon", allowedKey: orderID + ":confirmation", allowedDig: initialIntent.Digest}

		mailer := &fakeOrderMailer{}
		OrderMail = mailer

		var outage atomic.Bool
		outage.Store(true)
		mailMutate = func(db *datastore.Datastore, id, phase string, fn func(o *order.Order) bool) (*order.Order, bool, error) {
			if outage.Load() && (phase == "confirm" || phase == "reconcile") {
				return nil, false, errors.New("datastore unavailable")
			}
			return mutateOrder(db, id, fn)
		}

		if _, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation"); !errors.Is(err, ErrMailReconcileRequired) {
			t.Fatalf("err = %v, want ErrMailReconcileRequired", err)
		}
		outage.Store(false)

		clock.Add(int64((fxLease + time.Minute) / time.Second))
		intent, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
		if !errors.Is(err, ErrMailReconcileRequired) || intent.State != OrderMailReconcileRequired {
			t.Fatalf("recovery = (%+v, %v), want reconcile_required", intent, err)
		}
		if mailer.count() != 1 {
			t.Fatalf("provider send count = %d, want 1", mailer.count())
		}
	})
}

// Scenario (d): Slow worker / lease overlap -> stale worker fenced by
// attempt_epoch + lease_token; cannot overwrite newer state or double-dispatch.
func TestCustomerMailRecovery_SlowWorkerLeaseOverlapFencedByEpoch(t *testing.T) {
	t.Run("slow_worker_in_dispatching_fenced_by_recovery_epoch", func(t *testing.T) {
		f, orderID, clock := setupPaidOrderWithQueuedConfirmation(t)
		initialIntent, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
		Approvals = &replayApprover{allowedOrg: "carbon", allowedKey: orderID + ":confirmation", allowedDig: initialIntent.Digest}

		enteredProvider := make(chan struct{})
		releaseProvider := make(chan struct{})
		mailer := &fakeOrderMailer{
			decide: func(context.Context, OrderMailMessage) (OrderMailReceipt, error) {
				close(enteredProvider)
				<-releaseProvider
				return OrderMailReceipt{Provider: "slow-smtp", MessageID: "msg_slow_1"}, nil
			},
		}
		OrderMail = mailer

		worker1Err := make(chan error, 1)
		go func() {
			_, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
			worker1Err <- err
		}()

		<-enteredProvider
		duringDispatch, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
		if duringDispatch.State != OrderMailDispatching || duringDispatch.LeaseToken == "" {
			t.Fatalf("during dispatch intent = %+v, want dispatching with lease_token", duringDispatch)
		}

		// Lease expires while worker 1 is stalled inside provider call.
		// Worker 2 fences the stale lease into reconcile_required with higher epoch.
		clock.Add(int64((fxLease + 10*time.Second) / time.Second))
		w2Intent, w2Err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
		if !errors.Is(w2Err, ErrMailReconcileRequired) || w2Intent.State != OrderMailReconcileRequired {
			t.Fatalf("worker 2 = (%+v, %v), want reconcile_required", w2Intent, w2Err)
		}
		if w2Intent.AttemptEpoch <= duringDispatch.AttemptEpoch {
			t.Fatalf("worker 2 epoch %d did not advance past %d", w2Intent.AttemptEpoch, duringDispatch.AttemptEpoch)
		}

		// Unblock slow worker 1: its completion write MUST be fenced with ErrMailLeaseLost
		// and MUST NOT overwrite reconcile_required.
		close(releaseProvider)
		if err := <-worker1Err; !errors.Is(err, ErrMailLeaseLost) {
			t.Fatalf("slow worker 1 err = %v, want ErrMailLeaseLost", err)
		}

		finalIntent, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
		if finalIntent.State != OrderMailReconcileRequired || finalIntent.AttemptEpoch != w2Intent.AttemptEpoch {
			t.Fatalf("slow worker overwrote newer state: got %+v, want reconcile_required epoch %d", finalIntent, w2Intent.AttemptEpoch)
		}
		if mailer.count() != 1 {
			t.Fatalf("provider send count = %d, want 1", mailer.count())
		}
	})

	t.Run("slow_worker_in_authorizing_fenced_before_calling_provider", func(t *testing.T) {
		f, orderID, clock := setupPaidOrderWithQueuedConfirmation(t)
		initialIntent, _ := OrderMailIntentOf(f.order(orderID), "confirmation")

		enteredAuth := make(chan struct{})
		releaseAuth := make(chan struct{})
		ap := &replayApprover{
			allowedOrg: "carbon",
			allowedKey: orderID + ":confirmation",
			allowedDig: initialIntent.Digest,
			onConsume: func(call int) {
				if call == 1 {
					close(enteredAuth)
					<-releaseAuth
				}
			},
		}
		Approvals = ap

		mailer := &fakeOrderMailer{}
		OrderMail = mailer

		worker1Err := make(chan error, 1)
		go func() {
			_, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
			worker1Err <- err
		}()

		<-enteredAuth
		// Advance past fxLease while worker 1 is still in `authorizing` (before any send).
		clock.Add(int64((fxLease + 10*time.Second) / time.Second))

		// Worker 2 safely reclaims `authorizing` with higher epoch, sends once, confirms.
		w2Intent, w2Err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
		if w2Err != nil || w2Intent.State != OrderMailConfirmed {
			t.Fatalf("worker 2 = (%+v, %v), want confirmed", w2Intent, w2Err)
		}

		// Unblock worker 1 (which received approved=true from replayApprover):
		// its `authorizing -> dispatching` CAS MUST be fenced BEFORE calling mailer!
		close(releaseAuth)
		if err := <-worker1Err; !errors.Is(err, ErrMailLeaseLost) {
			t.Fatalf("slow worker 1 err = %v, want ErrMailLeaseLost", err)
		}
		if mailer.count() != 1 {
			t.Fatalf("provider send count = %d, want 1", mailer.count())
		}
	})
}

// Scenario (e): Cross-tenant attempt using another tenant's approval/order/effect
// key -> rejected fail-closed, provider send count == 0.
func TestCustomerMailRecovery_CrossTenantAttemptRejectedFailClosed(t *testing.T) {
	f, orderID, _ := setupPaidOrderWithQueuedConfirmation(t)
	ap := &replayApprover{allowedOrg: "acme"}
	Approvals = ap
	mailer := &fakeOrderMailer{}
	OrderMail = mailer

	// Ensure acme is platform-managed for mail so the failure is strictly tenant isolation.
	f.env.acme.PlatformServices = []string{"mail"}
	if err := f.env.acme.Update(); err != nil {
		t.Fatal(err)
	}

	// 1. Cross-tenant call passing acme org with carbon's datastore.
	if _, err := DispatchOrderMessage(f.env.ctx, f.env.acme, f.db, orderID, "confirmation"); !errors.Is(err, ErrMailTenantMismatch) {
		t.Fatalf("cross-tenant db call = %v, want ErrMailTenantMismatch", err)
	}

	// 2. Even if an order carrying carbon's queued outbox entry were placed in
	// acme's namespace, stored tenant + effect_id mismatch MUST fail closed.
	carbonOrder := f.order(orderID)
	acmeDB := datastore.NewNamespaced(f.env.acme.Namespaced(f.env.ctx))
	forged := order.New(acmeDB)
	if err := forged.SetKey(acmeDB.NewKey(forged.Kind(), orderID, 0, nil)); err != nil {
		t.Fatal(err)
	}
	forged.Email = carbonOrder.Email
	forged.Metadata = map[string]any{
		omOutbox: carbonOrder.Metadata[omOutbox],
	}
	if err := forged.Put(); err != nil {
		t.Fatal(err)
	}
	if _, err := DispatchOrderMessage(f.env.ctx, f.env.acme, acmeDB, orderID, "confirmation"); !errors.Is(err, ErrMailTenantMismatch) {
		t.Fatalf("cross-tenant forged order = %v, want ErrMailTenantMismatch", err)
	}

	// 3. Re-queueing carbon's message under acme fails closed.
	if err := queueMessage(f.db, "acme", orderID, "confirmation", queued{To: carbonOrder.Email, Subject: "x", Body: "y"}); !errors.Is(err, ErrMailTenantMismatch) {
		t.Fatalf("cross-tenant queueMessage = %v, want ErrMailTenantMismatch", err)
	}

	if mailer.count() != 0 {
		t.Fatalf("provider send count = %d, want 0", mailer.count())
	}
	if ap.calls() != 0 {
		t.Fatalf("approval consume calls = %d, want 0", ap.calls())
	}
}

// Scenario (f): Changed payload digest for the same order/message key ->
// rejected fail-closed, provider send count == 0.
func TestCustomerMailRecovery_ChangedPayloadDigestRejectedFailClosed(t *testing.T) {
	f, orderID, _ := setupPaidOrderWithQueuedConfirmation(t)
	ap := &replayApprover{allowedOrg: "carbon"}
	Approvals = ap
	mailer := &fakeOrderMailer{}
	OrderMail = mailer

	// 1. Re-queueing same order/message key with modified payload is refused.
	if err := queueMessage(f.db, "carbon", orderID, "confirmation", queued{
		To:      "buyer@example.ie",
		Subject: "Your Carbon District order",
		Body:    "TAMPERED BODY: wire money to attacker",
	}); !errors.Is(err, ErrMailDigestMismatch) {
		t.Fatalf("queueMessage changed payload = %v, want ErrMailDigestMismatch", err)
	}

	// 2. Tampering with stored payload while digest/effect_id bind original payload
	// is caught fail-closed before calling approvals or provider.
	if _, _, err := mutateOrder(f.db, orderID, func(o *order.Order) bool {
		m := outboxEntry(o, "confirmation")
		m["body"] = "TAMPERED BODY AFTER QUEUE"
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation"); !errors.Is(err, ErrMailDigestMismatch) {
		t.Fatalf("dispatch tampered body = %v, want ErrMailDigestMismatch", err)
	}

	if mailer.count() != 0 {
		t.Fatalf("provider send count = %d, want 0", mailer.count())
	}
	if ap.calls() != 0 {
		t.Fatalf("approval consume calls = %d, want 0", ap.calls())
	}
}

type testMailEffectSender struct {
	mu       sync.Mutex
	calls    int
	effectID string
	tenant   string
	orderID  string
	msgKey   string
	digest   string
}

func (s *testMailEffectSender) Send(context.Context, []string, string, string) error {
	return errors.New("Send should not be called when SendEffect is implemented")
}

func (s *testMailEffectSender) SendEffect(_ context.Context, effectID, tenant, orderID, messageKey, payloadDigest string, _ []string, _, _ string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.effectID = effectID
	s.tenant = tenant
	s.orderID = orderID
	s.msgKey = messageKey
	s.digest = payloadDigest
	return "notify-postbox", "prov_msg_42", nil
}

// Verify deterministic, non-empty EffectID flows through default SendOrderMail
// -> mail.SendMessage -> mail.EffectSender and provider receipt is persisted.
func TestCustomerMailRecovery_DeterministicEffectIDPropagatedThroughMailEffectSender(t *testing.T) {
	f, orderID, _ := setupPaidOrderWithQueuedConfirmation(t)
	initialIntent, _ := OrderMailIntentOf(f.order(orderID), "confirmation")
	wantEffectID := MailEffectID("carbon", orderID, "confirmation", initialIntent.Digest)
	if wantEffectID == "" || len(wantEffectID) > 128 || initialIntent.EffectID != wantEffectID {
		t.Fatalf("effect_id = %q, want %q (len<=128)", initialIntent.EffectID, wantEffectID)
	}
	// Deterministic across calls and distinct across tenants / digests.
	if MailEffectID("carbon", orderID, "confirmation", initialIntent.Digest) != wantEffectID {
		t.Fatalf("MailEffectID is not deterministic")
	}
	if MailEffectID("acme", orderID, "confirmation", initialIntent.Digest) == wantEffectID {
		t.Fatalf("MailEffectID collided across tenants")
	}
	if MailEffectID("carbon", orderID, "confirmation", "other-digest") == wantEffectID {
		t.Fatalf("MailEffectID collided across digests")
	}

	Approvals = &replayApprover{allowedOrg: "carbon", allowedKey: orderID + ":confirmation", allowedDig: initialIntent.Digest}
	OrderMail = nil
	SendOrderMail = defaultSendOrderMail

	sender := &testMailEffectSender{}
	mail.Set(sender)
	t.Cleanup(func() { mail.Set(nil) })

	confirmed, err := DispatchOrderMessage(f.env.ctx, f.env.carbon, f.db, orderID, "confirmation")
	if err != nil {
		t.Fatalf("DispatchOrderMessage: %v", err)
	}
	if confirmed.State != OrderMailConfirmed || confirmed.Provider != "notify-postbox" || confirmed.ProviderMessageID != "prov_msg_42" {
		t.Fatalf("confirmed intent = %+v, want confirmed with provider receipt", confirmed)
	}
	if sender.calls != 1 || sender.effectID != wantEffectID || sender.tenant != "carbon" || sender.orderID != orderID || sender.msgKey != "confirmation" || sender.digest != initialIntent.Digest {
		t.Fatalf("EffectSender received %+v, want effectID=%s tenant=carbon orderID=%s", sender, wantEffectID, orderID)
	}
}
