package store

import (
	"context"
	"errors"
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

// replayApprover mirrors Hanzo Auto's real Consume semantics: same-key retries
// replay the consumed approval receipt (returning true), while cross-org or
// wrong-digest requests are refused.
type replayApprover struct {
	mu         sync.Mutex
	org        string
	approved   map[string]bool // digest -> human approved
	consumedBy map[string]string
	consumeN   int
	onConsume  func(org, key, digest string)
}

func newReplayApprover(org string) *replayApprover {
	return &replayApprover{
		org:        org,
		approved:   map[string]bool{},
		consumedBy: map[string]string{},
	}
}

func (a *replayApprover) Request(_ context.Context, org *organization.Organization, r ApprovalRequest) (ApprovalRef, error) {
	return ApprovalRef{ID: r.Key, Digest: r.Digest}, nil
}

func (a *replayApprover) Consume(_ context.Context, org *organization.Organization, ref ApprovalRef, scope string) (bool, error) {
	a.mu.Lock()
	hook := a.onConsume
	a.mu.Unlock()
	if hook != nil {
		hook(org.Name, ref.ID, ref.Digest)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.consumeN++
	if org == nil || org.Name != a.org || scope != msgScope || !a.approved[ref.Digest] {
		return false, nil
	}
	if prev, ok := a.consumedBy[ref.Digest]; ok && prev != ref.ID {
		return false, nil
	}
	a.consumedBy[ref.Digest] = ref.ID
	return true, nil
}

type virtualClock struct {
	mu  sync.Mutex
	now time.Time
}

func newVirtualClock(t *testing.T, start time.Time) *virtualClock {
	t.Helper()
	c := &virtualClock{now: start}
	prev := outboundNow
	outboundNow = c.Now
	t.Cleanup(func() { outboundNow = prev })
	return c
}

func (c *virtualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *virtualClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func setupPaidOrderWithPendingMail(t *testing.T) (*fx, string, *replayApprover) {
	t.Helper()
	f := checkoutEnv(t, 5)
	prevKeyed := SendOrderMailKeyed
	t.Cleanup(func() { SendOrderMailKeyed = prevKeyed })
	SendOrderMailKeyed = nil

	ap := newReplayApprover("carbon")
	Approvals = ap

	r := f.complete(f.shopper(1), `{"payment_method_id":"pm_card_visa"}`)
	if r.code != 200 {
		t.Fatalf("complete failed: %d %s", r.code, r.body)
	}
	id := r.orderID()
	st, ok := OutboxState(f.order(id), "confirmation")
	if !ok || st.State != OutboundStatePending {
		t.Fatalf("expected queued pending confirmation, got ok=%v state=%+v", ok, st)
	}
	return f, id, ap
}

// Case 1: Provider acceptance -> simulated SIGKILL before checkpoint write ->
// recovery does NOT send a second email (transitions stale in_flight to uncertain/held).
func TestOutboundRecovery_ProviderAcceptThenCrashBeforeCheckpointNeverResends(t *testing.T) {
	f, id, ap := setupPaidOrderWithPendingMail(t)
	clk := newVirtualClock(t, time.Unix(1_700_000_000, 0))

	st, _ := OutboxState(f.order(id), "confirmation")
	ap.approved[st.Digest] = true

	var accepted atomic.Int32
	var seenKey string
	var stateDuringSend string
	sigkillSentinel := errors.New("simulated SIGKILL after provider acceptance")

	SendOrderMailKeyed = func(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
		// Verify dispatch intent ("in_flight") was durably persisted BEFORE provider call.
		cur, _ := OutboxState(f.order(id), "confirmation")
		stateDuringSend = cur.State
		seenKey = req.IdempotencyKey
		accepted.Add(1)
		panic(sigkillSentinel)
	}

	func() {
		defer func() {
			r := recover()
			if r != sigkillSentinel {
				t.Fatalf("unexpected panic: %v", r)
			}
		}()
		_, _ = SendApprovedMessages(f.env.ctx, f.env.carbon)
	}()

	if accepted.Load() != 1 {
		t.Fatalf("accepted = %d, want 1", accepted.Load())
	}
	if stateDuringSend != OutboundStateInFlight {
		t.Fatalf("state during transport call = %q, want %q", stateDuringSend, OutboundStateInFlight)
	}
	wantKey := MessageEffectKey("carbon", id, "confirmation", st.Digest)
	if seenKey != wantKey || len(seenKey) > 128 {
		t.Fatalf("effect key = %q (len %d), want %q", seenKey, len(seenKey), wantKey)
	}

	// Right after crash (before lease expiry): still in_flight, recovery sends nothing.
	SendOrderMailKeyed = func(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
		accepted.Add(1)
		return mail.DeliveryReceipt{Provider: "fake", MessageID: "dup", IdempotencyKey: req.IdempotencyKey}, nil
	}
	if sent, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sent != 0 {
		t.Fatalf("recovery before lease expiry: sent=%d err=%v", sent, err)
	}
	if cur, _ := OutboxState(f.order(id), "confirmation"); cur.State != OutboundStateInFlight {
		t.Fatalf("state before lease expiry = %q, want %q", cur.State, OutboundStateInFlight)
	}

	// Advance past 2-minute fxLease: recovery fences stale claim and marks "uncertain",
	// NEVER invoking a blind resend even though Auto replays the approval receipt.
	clk.Advance(fxLease + 5*time.Second)
	for i := 0; i < 3; i++ {
		if sent, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sent != 0 {
			t.Fatalf("recovery pass %d: sent=%d err=%v", i, sent, err)
		}
	}

	if accepted.Load() != 1 {
		t.Fatalf("duplicate send after crash recovery! accepted=%d, want 1", accepted.Load())
	}
	cur, _ := OutboxState(f.order(id), "confirmation")
	if cur.State != OutboundStateUncertain || cur.Attempt < 2 {
		t.Fatalf("post-recovery state = %+v, want state=%q attempt>=2", cur, OutboundStateUncertain)
	}
	if done, _ := fxState(f.order(id), "msg:confirmation"); done {
		t.Fatalf("fxState falsely marked sent for uncertain message")
	}
}

// Case 2: Ambiguous transport timeout or 409 idempotency_key_stuck -> explicit
// uncertain/held state, zero blind resend. Explicit pre-dispatch refusal stays pending.
func TestOutboundRecovery_AmbiguousTimeoutMarksUncertainNoBlindResend(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"transport_timeout", context.DeadlineExceeded},
		{"idempotency_key_stuck", errors.New("409 idempotency_key_stuck: previous send stopped before finishing")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, id, ap := setupPaidOrderWithPendingMail(t)
			clk := newVirtualClock(t, time.Unix(1_700_000_000, 0))
			st, _ := OutboxState(f.order(id), "confirmation")
			ap.approved[st.Digest] = true

			var calls atomic.Int32
			SendOrderMailKeyed = func(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
				calls.Add(1)
				return mail.DeliveryReceipt{}, tc.err
			}

			if sent, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sent != 0 {
				t.Fatalf("initial send: sent=%d err=%v", sent, err)
			}
			cur, _ := OutboxState(f.order(id), "confirmation")
			if cur.State != OutboundStateUncertain || !strings.Contains(cur.LastError, tc.err.Error()) {
				t.Fatalf("state after ambiguous error = %+v, want uncertain with error", cur)
			}

			// Subsequent sweeps (even after lease window) must NEVER resend.
			clk.Advance(fxLease + time.Minute)
			for i := 0; i < 3; i++ {
				if sent, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sent != 0 {
					t.Fatalf("retry %d: sent=%d err=%v", i, sent, err)
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("transport calls = %d, want 1 (zero blind resend)", calls.Load())
			}
		})
	}

	// Explicit pre-dispatch refusal (e.g. mail.ErrNoSender / PreDispatchError) happens
	// BEFORE any provider call and safely remains pending for a subsequent send.
	t.Run("pre_dispatch_refusal_retryable", func(t *testing.T) {
		f, id, ap := setupPaidOrderWithPendingMail(t)
		st, _ := OutboxState(f.order(id), "confirmation")
		ap.approved[st.Digest] = true

		var calls atomic.Int32
		SendOrderMailKeyed = func(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
			if calls.Add(1) == 1 {
				return mail.DeliveryReceipt{}, &mail.PreDispatchError{Err: errors.New("sender unavailable before call")}
			}
			return mail.DeliveryReceipt{Provider: "smtp-fake", MessageID: "msg_after_predispatch", IdempotencyKey: req.IdempotencyKey}, nil
		}

		if sent, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sent != 0 {
			t.Fatalf("first attempt: sent=%d err=%v", sent, err)
		}
		if cur, _ := OutboxState(f.order(id), "confirmation"); cur.State != OutboundStatePending {
			t.Fatalf("after pre-dispatch refusal state = %q, want pending", cur.State)
		}
		if sent, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sent != 1 {
			t.Fatalf("second attempt: sent=%d err=%v", sent, err)
		}
		if cur, _ := OutboxState(f.order(id), "confirmation"); cur.State != OutboundStateSent || cur.Receipt.MessageID != "msg_after_predispatch" {
			t.Fatalf("after retry state = %+v, want sent with receipt", cur)
		}
	})
}

// Case 3: Failed completion write after provider acceptance -> recovery does NOT resend.
func TestOutboundRecovery_FailedCompletionWriteAfterAcceptNeverResends(t *testing.T) {
	f, id, ap := setupPaidOrderWithPendingMail(t)
	clk := newVirtualClock(t, time.Unix(1_700_000_000, 0))
	st, _ := OutboxState(f.order(id), "confirmation")
	ap.approved[st.Digest] = true

	var accepted atomic.Int32
	var failNextSentWrite atomic.Bool
	prevMutate := mutateOutboundOrder
	t.Cleanup(func() { mutateOutboundOrder = prevMutate })

	mutateOutboundOrder = func(db *datastore.Datastore, orderID string, fn func(o *order.Order) bool) (*order.Order, bool, error) {
		if failNextSentWrite.CompareAndSwap(true, false) {
			return nil, false, errors.New("simulated datastore write outage on completion checkpoint")
		}
		return prevMutate(db, orderID, fn)
	}

	SendOrderMailKeyed = func(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
		accepted.Add(1)
		failNextSentWrite.Store(true)
		return mail.DeliveryReceipt{Provider: "smtp-fake", MessageID: "msg_lost_ckpt", IdempotencyKey: req.IdempotencyKey}, nil
	}

	if sent, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sent != 0 {
		t.Fatalf("send with failed checkpoint: sent=%d err=%v", sent, err)
	}
	if accepted.Load() != 1 {
		t.Fatalf("accepted = %d, want 1", accepted.Load())
	}
	// Must remain in_flight (NOT released back to pending).
	if cur, _ := OutboxState(f.order(id), "confirmation"); cur.State != OutboundStateInFlight {
		t.Fatalf("state after failed completion write = %q, want %q", cur.State, OutboundStateInFlight)
	}

	// Recovery past fxLease transitions to uncertain and NEVER resends.
	clk.Advance(fxLease + time.Second)
	if sent, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sent != 0 {
		t.Fatalf("recovery after failed checkpoint: sent=%d err=%v", sent, err)
	}
	if accepted.Load() != 1 {
		t.Fatalf("duplicate send on recovery! accepted=%d, want 1", accepted.Load())
	}
	if cur, _ := OutboxState(f.order(id), "confirmation"); cur.State != OutboundStateUncertain {
		t.Fatalf("state after recovery = %q, want %q", cur.State, OutboundStateUncertain)
	}
}

// Case 4: Slow worker overlapping 2-minute lease expiry -> stale claim fenced,
// at most 1 accepted provider send.
func TestOutboundRecovery_SlowWorkerLeaseOverlapFenced(t *testing.T) {
	t.Run("slow_during_in_flight_send_fenced_on_completion", func(t *testing.T) {
		f, id, ap := setupPaidOrderWithPendingMail(t)
		clk := newVirtualClock(t, time.Unix(1_700_000_000, 0))
		st, _ := OutboxState(f.order(id), "confirmation")
		ap.approved[st.Digest] = true

		entered := make(chan struct{})
		release := make(chan struct{})
		var accepted atomic.Int32

		SendOrderMailKeyed = func(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
			n := accepted.Add(1)
			if n == 1 {
				close(entered)
				<-release
			}
			return mail.DeliveryReceipt{Provider: "smtp-fake", MessageID: "msg_slow_1", IdempotencyKey: req.IdempotencyKey}, nil
		}

		doneW1 := make(chan int, 1)
		go func() {
			sent, _ := SendApprovedMessages(f.env.ctx, f.env.carbon)
			doneW1 <- sent
		}()

		<-entered
		during, _ := OutboxState(f.order(id), "confirmation")
		if during.State != OutboundStateInFlight {
			t.Fatalf("during send: state=%q, want %q", during.State, OutboundStateInFlight)
		}
		// Worker 1 stalls past 2-minute lease; Worker 2 sweeps and fences Worker 1.
		clk.Advance(fxLease + 10*time.Second)
		if sentW2, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sentW2 != 0 {
			t.Fatalf("worker 2 recovery: sent=%d err=%v", sentW2, err)
		}
		if cur, _ := OutboxState(f.order(id), "confirmation"); cur.State != OutboundStateUncertain || cur.Attempt != during.Attempt+1 {
			t.Fatalf("after worker 2 fence: state=%+v want state=%q attempt=%d", cur, OutboundStateUncertain, during.Attempt+1)
		}

		// Now Worker 1 finishes its slow transport call and attempts to write "sent".
		close(release)
		if sentW1 := <-doneW1; sentW1 != 0 {
			t.Fatalf("fenced worker 1 reported sent=%d, want 0", sentW1)
		}
		if accepted.Load() != 1 {
			t.Fatalf("accepted provider sends = %d, want 1", accepted.Load())
		}
		// Fenced Worker 1 must NOT overwrite Worker 2's newer "uncertain" state.
		if cur, _ := OutboxState(f.order(id), "confirmation"); cur.State != OutboundStateUncertain || cur.Attempt != during.Attempt+1 {
			t.Fatalf("stale worker overwrote newer state: %+v", cur)
		}
	})

	t.Run("slow_during_approval_consume_fenced_before_send", func(t *testing.T) {
		f, id, ap := setupPaidOrderWithPendingMail(t)
		clk := newVirtualClock(t, time.Unix(1_700_000_000, 0))
		st, _ := OutboxState(f.order(id), "confirmation")
		ap.approved[st.Digest] = true

		firstConsume := make(chan struct{})
		releaseW1 := make(chan struct{})
		var firstOnce sync.Once
		ap.onConsume = func(_, _, _ string) {
			isFirst := false
			firstOnce.Do(func() { isFirst = true })
			if isFirst {
				close(firstConsume)
				<-releaseW1
			}
		}

		var accepted atomic.Int32
		SendOrderMailKeyed = func(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
			accepted.Add(1)
			return mail.DeliveryReceipt{Provider: "smtp-fake", MessageID: "msg_w2", IdempotencyKey: req.IdempotencyKey}, nil
		}

		doneW1 := make(chan int, 1)
		go func() {
			sent, _ := SendApprovedMessages(f.env.ctx, f.env.carbon)
			doneW1 <- sent
		}()

		<-firstConsume
		// Phase-1 lease expires before Worker 1 ever persisted in_flight.
		clk.Advance(fxLease + 10*time.Second)
		if sentW2, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sentW2 != 1 {
			t.Fatalf("worker 2 send: sent=%d err=%v", sentW2, err)
		}

		// Worker 1 wakes up from Consume with approved=true; MUST be fenced before transport.
		close(releaseW1)
		if sentW1 := <-doneW1; sentW1 != 0 {
			t.Fatalf("stale worker 1 reported sent=%d, want 0", sentW1)
		}
		if accepted.Load() != 1 {
			t.Fatalf("accepted provider sends = %d, want 1", accepted.Load())
		}
		cur, _ := OutboxState(f.order(id), "confirmation")
		if cur.State != OutboundStateSent || cur.Receipt.MessageID != "msg_w2" {
			t.Fatalf("final state = %+v, want sent with msg_w2", cur)
		}
	})
}

// Case 5: Cross-tenant isolation and changed-digest rejection.
func TestOutboundRecovery_CrossTenantIsolationAndChangedDigestRejected(t *testing.T) {
	t.Run("cross_tenant_refused_and_distinct_effect_keys", func(t *testing.T) {
		f, id, ap := setupPaidOrderWithPendingMail(t)
		st, _ := OutboxState(f.order(id), "confirmation")
		ap.approved[st.Digest] = true

		// Effect keys for identical order/kind/digest across two tenants must differ.
		kCarbon := MessageEffectKey("carbon", id, "confirmation", st.Digest)
		kAcme := MessageEffectKey("acme", id, "confirmation", st.Digest)
		if kCarbon == kAcme {
			t.Fatalf("effect keys collided across tenants: %s", kCarbon)
		}

		f.env.acme.PlatformServices = []string{"mail"}
		if err := f.env.acme.Update(); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		SendOrderMailKeyed = func(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
			calls.Add(1)
			return mail.DeliveryReceipt{Provider: "fake", MessageID: "bad"}, nil
		}

		// Passing foreign org (acme) against carbon's order datastore must refuse without sending.
		withheld, err := dispatchMessages(f.env.ctx, f.env.acme, f.db, id)
		if err != nil || withheld != 1 || calls.Load() != 0 {
			t.Fatalf("cross-tenant dispatch: withheld=%d err=%v calls=%d", withheld, err, calls.Load())
		}
		// Carbon's order entry must remain untouched ("pending").
		if cur, _ := OutboxState(f.order(id), "confirmation"); cur.State != OutboundStatePending || cur.Org != "carbon" {
			t.Fatalf("cross-tenant dispatch mutated carbon order: %+v", cur)
		}
	})

	t.Run("changed_digest_rejected_before_send", func(t *testing.T) {
		f, id, ap := setupPaidOrderWithPendingMail(t)
		st, _ := OutboxState(f.order(id), "confirmation")
		ap.approved[st.Digest] = true

		// Tamper with queued message body after queuing (original digest remains recorded).
		_, _, err := mutateOrder(f.db, id, func(o *order.Order) bool {
			raw, _ := orderMeta(o)[omOutbox].(map[string]any)
			m, _ := raw["confirmation"].(map[string]any)
			m["body"] = "TAMPERED PHISHING BODY"
			return true
		})
		if err != nil {
			t.Fatal(err)
		}
		// Even if an attacker also approved the tampered digest, mismatch against stored
		// queued digest must refuse before any send.
		tamperedDigest := OutboundMessageDigest(st.To, st.Subject, "TAMPERED PHISHING BODY")
		ap.approved[tamperedDigest] = true

		var calls atomic.Int32
		SendOrderMailKeyed = func(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
			calls.Add(1)
			return mail.DeliveryReceipt{Provider: "fake", MessageID: "bad"}, nil
		}

		if sent, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || sent != 0 {
			t.Fatalf("tampered dispatch: sent=%d err=%v", sent, err)
		}
		if calls.Load() != 0 {
			t.Fatalf("tampered message was sent %d times", calls.Load())
		}
		cur, _ := OutboxState(f.order(id), "confirmation")
		if cur.State != OutboundStateRefused || !strings.Contains(cur.LastError, "digest") {
			t.Fatalf("tampered message state = %+v, want refused", cur)
		}
	})
}

type fakeKeyedSender struct {
	mu       sync.Mutex
	requests []mail.DispatchRequest
}

func (s *fakeKeyedSender) Send(_ context.Context, _ []string, _, _ string) error {
	return errors.New("unexpected unkeyed Send call")
}

func (s *fakeKeyedSender) SendKeyed(_ context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	return mail.DeliveryReceipt{
		Provider:       "smtp-fake",
		MessageID:      "msg_happy_1",
		IdempotencyKey: req.IdempotencyKey,
	}, nil
}

// Case 6: Normal happy-path approved send executes exactly once through mail.KeyedSender
// and persists the deterministic effect key and provider receipt.
func TestOutboundRecovery_HappyPathExecutesOnceAndPersistsReceipt(t *testing.T) {
	f, id, ap := setupPaidOrderWithPendingMail(t)
	st, _ := OutboxState(f.order(id), "confirmation")
	ap.approved[st.Digest] = true

	// Route through the real default SendOrderMail -> mail.Send -> KeyedSender path.
	ks := &fakeKeyedSender{}
	mail.Set(ks)
	t.Cleanup(func() { mail.Set(nil) })
	SendOrderMail = func(ctx context.Context, to, subject, body string) error {
		return mail.Send(ctx, []string{to}, subject, body)
	}

	var totalSent atomic.Int32
	f.racers(8, func(int) {
		n, err := SendApprovedMessages(f.env.ctx, f.env.carbon)
		if err != nil {
			t.Errorf("SendApprovedMessages: %v", err)
		}
		totalSent.Add(int32(n))
	})
	// Repeat sweeps after completion must be strict no-ops.
	for i := 0; i < 3; i++ {
		if n, err := SendApprovedMessages(f.env.ctx, f.env.carbon); err != nil || n != 0 {
			t.Fatalf("post-sent sweep %d: n=%d err=%v", i, n, err)
		}
	}

	ks.mu.Lock()
	reqCount := len(ks.requests)
	var firstReq mail.DispatchRequest
	if reqCount > 0 {
		firstReq = ks.requests[0]
	}
	ks.mu.Unlock()

	if totalSent.Load() != 1 || reqCount != 1 {
		t.Fatalf("totalSent=%d reqCount=%d, want 1 and 1", totalSent.Load(), reqCount)
	}
	wantKey := MessageEffectKey("carbon", id, "confirmation", st.Digest)
	if firstReq.Org != "carbon" || firstReq.OrderID != id || firstReq.Kind != "confirmation" || firstReq.Digest != st.Digest || firstReq.IdempotencyKey != wantKey {
		t.Fatalf("unexpected DispatchRequest: %+v", firstReq)
	}
	cur, ok := OutboxState(f.order(id), "confirmation")
	if !ok || cur.State != OutboundStateSent || cur.SentAt == 0 {
		t.Fatalf("final state = %+v, want sent", cur)
	}
	if cur.Receipt.Provider != "smtp-fake" || cur.Receipt.MessageID != "msg_happy_1" || cur.Receipt.IdempotencyKey != wantKey {
		t.Fatalf("persisted receipt = %+v, want provider=smtp-fake message_id=msg_happy_1 key=%s", cur.Receipt, wantKey)
	}
	if done, _ := fxState(f.order(id), "msg:confirmation"); !done {
		t.Fatalf("fxState not marked done after sent")
	}
}
