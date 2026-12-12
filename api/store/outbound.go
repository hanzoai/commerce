package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/mail"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
)

// Customer email is outbound communication: it goes only after a human approved
// that exact message. A confirmation or tracking email is queued on the order with
// its tenant, payload digest, and deterministic effect_id, and dispatched through a
// durable two-phase state machine:
//
//   pending -> authorizing -> dispatching -> confirmed | reconcile_required
//
// Approval receipt replay (e.g. Auto returning an existing signed receipt on a
// same-key retry) is strictly separated from permission to invoke an external mail
// provider again. Once `dispatching` is durably persisted BEFORE calling the
// provider, any crash/SIGKILL, stale lease, ambiguous provider error, or failed
// completion checkpoint transitions to `reconcile_required` (never blind-resending).

// msgScope is the approval policy's action for a message to a customer.
const msgScope = "customer.message"

const omOutbox = "_outbox"

// OrderMailState is the durable dispatch state of one queued customer email.
type OrderMailState string

const (
	OrderMailPending           OrderMailState = "pending"
	OrderMailAuthorizing       OrderMailState = "authorizing"
	OrderMailDispatching       OrderMailState = "dispatching"
	OrderMailConfirmed         OrderMailState = "confirmed"
	OrderMailReconcileRequired OrderMailState = "reconcile_required"
)

var (
	errNotApproved    = errors.New("message not approved")
	errMailNotManaged = errors.New("organization mail is not platform managed")

	// ErrMailReconcileRequired reports that an outbound customer email reached or
	// may have reached the mail provider with an uncertain outcome and is held for
	// reconciliation / owner review rather than blind resend.
	ErrMailReconcileRequired = errors.New("customer mail requires reconciliation before any resend")
	// ErrMailTenantMismatch reports a cross-tenant attempt against an order message.
	ErrMailTenantMismatch = errors.New("customer mail tenant mismatch")
	// ErrMailDigestMismatch reports a payload or approval digest mismatch for a queued message.
	ErrMailDigestMismatch = errors.New("customer mail payload digest mismatch")
	// ErrMailLeaseLost reports that a slow worker's fenced lease was superseded.
	ErrMailLeaseLost = errors.New("customer mail lease fenced by newer attempt")
	// ErrMailInFlight reports that another worker holds an active lease on this message.
	ErrMailInFlight = errors.New("customer mail dispatch already in flight")
)

// OrderMailIntent is the durable dispatch record stored on an order for one
// customer email.
type OrderMailIntent struct {
	Tenant            string         `json:"tenant"`
	OrderID           string         `json:"order_id"`
	MessageKey        string         `json:"message_key"`
	To                string         `json:"to"`
	Subject           string         `json:"subject"`
	Digest            string         `json:"digest"`
	EffectID          string         `json:"effect_id"`
	State             OrderMailState `json:"state"`
	AttemptEpoch      int64          `json:"attempt_epoch"`
	LeaseToken        string         `json:"lease_token,omitempty"`
	ClaimedAt         int64          `json:"claimed_at,omitempty"`
	DispatchStartedAt int64          `json:"dispatch_started_at,omitempty"`
	Provider          string         `json:"provider,omitempty"`
	ProviderMessageID string         `json:"provider_message_id,omitempty"`
	ConfirmedAt       int64          `json:"confirmed_at,omitempty"`
	ReconcileReason   string         `json:"reconcile_reason,omitempty"`
	ReconcileAt       int64          `json:"reconcile_at,omitempty"`
}

// OnOrderMailReconcile is an optional host hook called once when a customer
// email transitions into OrderMailReconcileRequired.
var OnOrderMailReconcile func(ctx context.Context, intent OrderMailIntent)

// Package hooks for deterministic offline tests (clock and CAS fault injection).
var (
	mailNow    = time.Now
	mailMutate = func(db *datastore.Datastore, orderID, _ string, f func(o *order.Order) bool) (*order.Order, bool, error) {
		return mutateOrder(db, orderID, f)
	}
)

// ApprovalRequest asks a person to approve one message to a customer.
type ApprovalRequest struct {
	Scope   string // msgScope
	Key     string // idempotency: one request per order message, whoever asks and however often
	Title   string
	Summary string // what the person is approving: recipient, subject, body
	Digest  string // SHA-256 of that recipient, subject and body
	Meta    map[string]string
}

// ApprovalRef names a requested approval. Digest is what the approval is bound to; the
// approver computes it, so it is kept and presented again to consume.
type ApprovalRef struct {
	ID     string
	Digest string
}

// Approver is the host's approval gate (Hanzo Inbox: a decision card, then
// POST /v1/auto/inbox/{id}/consume). Request is idempotent by Key. Consume reports
// true when the approval is consumed; hosts that replay an existing signed receipt
// on same-key retries MUST NOT be treated as permission to blind-resend — Commerce's
// durable dispatch state machine strictly gates external sends.
type Approver interface {
	Request(ctx context.Context, org *organization.Organization, r ApprovalRequest) (ApprovalRef, error)
	Consume(ctx context.Context, org *organization.Organization, ref ApprovalRef, scope string) (bool, error)
}

// Approvals is the host's gate. nil, the default, approves nothing: a host that has not
// wired its approvals sends no customer mail.
var Approvals Approver

type queued struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// MailEffectID computes the deterministic, collision-resistant effect identifier
// for one customer email, bound strictly to tenant, order ID, message key, and
// payload digest. Output is 70 ASCII characters ("cmail_" + 64 hex chars), safely
// within Notify's 128-character Idempotency-Key bound.
func MailEffectID(orgName, orderID, messageKey, payloadDigest string) string {
	h := sha256.New()
	fmt.Fprintf(h, "commerce.customer.mail.v1\x00%q\x00%q\x00%q\x00%q",
		strings.TrimSpace(orgName),
		strings.TrimSpace(orderID),
		strings.TrimSpace(messageKey),
		strings.TrimSpace(payloadDigest),
	)
	return "cmail_" + hex.EncodeToString(h.Sum(nil))
}

func newMailLeaseToken(epoch int64) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("e%d_%s", epoch, hex.EncodeToString(b[:]))
}

func mapInt64(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

func mapStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func outboxEntry(o *order.Order, key string) map[string]any {
	raw, _ := orderMeta(o)[omOutbox].(map[string]any)
	m, _ := raw[key].(map[string]any)
	return m
}

// refOf is the approval requested for the order message, if one was.
func refOf(o *order.Order, key string) (ApprovalRef, bool) {
	m := outboxEntry(o, key)
	id := mapStr(m, "approval")
	dg := mapStr(m, "approvalDigest")
	return ApprovalRef{ID: id, Digest: dg}, id != ""
}

func (q queued) digest() string {
	b, _ := json.Marshal([]string{q.To, q.Subject, q.Body})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func queuedFromMap(m map[string]any) queued {
	return queued{
		To:      mapStr(m, "to"),
		Subject: mapStr(m, "subject"),
		Body:    mapStr(m, "body"),
	}
}

func outboxOf(o *order.Order) map[string]queued {
	out := map[string]queued{}
	raw, _ := orderMeta(o)[omOutbox].(map[string]any)
	for k, v := range raw {
		m, _ := v.(map[string]any)
		out[k] = queuedFromMap(m)
	}
	return out
}

// OrderMailIntentOf reads the durable dispatch intent record for one queued
// message on order o.
func OrderMailIntentOf(o *order.Order, key string) (OrderMailIntent, bool) {
	if o == nil {
		return OrderMailIntent{}, false
	}
	m := outboxEntry(o, key)
	if m == nil {
		return OrderMailIntent{}, false
	}
	q := queuedFromMap(m)
	st := OrderMailState(mapStr(m, "state"))
	if st == "" {
		if done, _ := fxState(o, "msg:"+key); done {
			st = OrderMailConfirmed
		} else {
			st = OrderMailPending
		}
	}
	digest := mapStr(m, "digest")
	if digest == "" {
		digest = q.digest()
	}
	return OrderMailIntent{
		Tenant:            mapStr(m, "tenant"),
		OrderID:           o.Id(),
		MessageKey:        key,
		To:                q.To,
		Subject:           q.Subject,
		Digest:            digest,
		EffectID:          mapStr(m, "effect_id"),
		State:             st,
		AttemptEpoch:      mapInt64(m, "attempt_epoch"),
		LeaseToken:        mapStr(m, "lease_token"),
		ClaimedAt:         mapInt64(m, "claimed_at"),
		DispatchStartedAt: mapInt64(m, "dispatch_started_at"),
		Provider:          mapStr(m, "provider"),
		ProviderMessageID: mapStr(m, "provider_message_id"),
		ConfirmedAt:       mapInt64(m, "confirmed_at"),
		ReconcileReason:   mapStr(m, "reconcile_reason"),
		ReconcileAt:       mapInt64(m, "reconcile_at"),
	}, true
}

// queueMessage records the message under key bound to tenant, digest, and
// deterministic effect_id. Re-queueing the identical message for the same tenant
// is a no-op; re-queueing with a different tenant or payload digest fails closed.
func queueMessage(db *datastore.Datastore, tenant, orderID, key string, q queued) error {
	tenant = strings.TrimSpace(tenant)
	if tenant == "" {
		return ErrMailTenantMismatch
	}
	if ns := strings.TrimSpace(db.GetNamespace()); ns != "" && ns != tenant {
		return ErrMailTenantMismatch
	}
	dg := q.digest()
	eid := MailEffectID(tenant, orderID, key, dg)
	var conflict error
	_, _, err := mutateOrder(db, orderID, func(o *order.Order) bool {
		conflict = nil
		raw, _ := orderMeta(o)[omOutbox].(map[string]any)
		if existing, ok := raw[key]; ok {
			m, _ := existing.(map[string]any)
			if st := mapStr(m, "tenant"); st != "" && st != tenant {
				conflict = ErrMailTenantMismatch
				return false
			}
			existingDigest := mapStr(m, "digest")
			if existingDigest == "" {
				existingDigest = queuedFromMap(m).digest()
			}
			if existingDigest != dg {
				conflict = ErrMailDigestMismatch
				return false
			}
			return false
		}
		if raw == nil {
			raw = map[string]any{}
		}
		raw[key] = map[string]any{
			"to":            q.To,
			"subject":       q.Subject,
			"body":          q.Body,
			"tenant":        tenant,
			"digest":        dg,
			"effect_id":     eid,
			"state":         string(OrderMailPending),
			"attempt_epoch": int64(0),
		}
		orderMeta(o)[omOutbox] = raw
		return true
	})
	if conflict != nil {
		return conflict
	}
	return err
}

func validateMailBindings(org *organization.Organization, db *datastore.Datastore, orderID, key string, m map[string]any) (queued, string, string, error) {
	if org == nil || strings.TrimSpace(org.Name) == "" {
		return queued{}, "", "", ErrMailTenantMismatch
	}
	if ns := strings.TrimSpace(db.GetNamespace()); ns != "" && ns != org.Namespace() {
		return queued{}, "", "", ErrMailTenantMismatch
	}
	if m == nil {
		return queued{}, "", "", fmt.Errorf("order %s: message %s not found", orderID, key)
	}
	if storedTenant := mapStr(m, "tenant"); storedTenant != "" && storedTenant != org.Name {
		return queued{}, "", "", ErrMailTenantMismatch
	}
	q := queuedFromMap(m)
	actualDigest := q.digest()
	if storedDigest := mapStr(m, "digest"); storedDigest != "" && storedDigest != actualDigest {
		return queued{}, "", "", ErrMailDigestMismatch
	}
	if approvalDigest := mapStr(m, "approvalDigest"); approvalDigest != "" && approvalDigest != actualDigest {
		return queued{}, "", "", ErrMailDigestMismatch
	}
	expectedEffectID := MailEffectID(org.Name, orderID, key, actualDigest)
	if storedEffectID := mapStr(m, "effect_id"); storedEffectID != "" && storedEffectID != expectedEffectID {
		return queued{}, "", "", ErrMailDigestMismatch
	}
	return q, actualDigest, expectedEffectID, nil
}

// isDefinitivePreSendFailure reports whether err is guaranteed to have occurred
// strictly BEFORE any submission to an external mail provider. Every other error
// (network timeouts, EOF, 5xx, 409 stuck, unknown errors) is treated as ambiguous
// and fails closed into OrderMailReconcileRequired rather than blind resend.
func isDefinitivePreSendFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, mail.ErrNoSender) {
		return true
	}
	var pre interface{ PreSendRejection() bool }
	return errors.As(err, &pre) && pre.PreSendRejection()
}

func dispatchOrderMail(ctx context.Context, msg OrderMailMessage) (OrderMailReceipt, error) {
	if m := OrderMail; m != nil {
		return m.SendOrderMail(ctx, msg)
	}
	var rcpt OrderMailReceipt
	mctx := context.WithValue(ctx, orderMailCtxKey{}, msg)
	mctx = context.WithValue(mctx, orderMailReceiptSinkKey{}, &rcpt)
	mctx = mail.WithEffectID(mctx, msg.EffectID)
	err := SendOrderMail(mctx, msg.To, msg.Subject, msg.Body)
	return rcpt, err
}

func notifyMailReconcile(ctx context.Context, orgName string, intent OrderMailIntent) {
	if hook := OnOrderMailReconcile; hook != nil {
		hook(ctx, intent)
	}
	// Emit structured reconciliation event without customer PII (no address/body).
	if EmitOrderEvent != nil {
		_ = EmitOrderEvent(ctx, orgName, "order.mail.reconcile_required", map[string]any{
			"order_id":         intent.OrderID,
			"message_key":      intent.MessageKey,
			"effect_id":        intent.EffectID,
			"digest":           intent.Digest,
			"state":            string(intent.State),
			"attempt_epoch":    intent.AttemptEpoch,
			"reconcile_reason": intent.ReconcileReason,
			"reconcile_at":     intent.ReconcileAt,
			"tenant":           intent.Tenant,
		})
	}
}

// DispatchOrderMessage advances one queued customer email through the durable
// two-phase state machine:
//
//  1. Verify tenant, order, message key, payload digest, and effect_id bindings.
//  2. Claim an `authorizing` lease (fenced by monotonic attempt_epoch + lease_token).
//     If an existing `dispatching` lease is stale (crash/SIGKILL after commit),
//     fence it directly into `reconcile_required` and never resend.
//  3. Request / consume the human approval while in `authorizing`.
//  4. Durably commit `dispatching` (fenced CAS) BEFORE calling the mail provider.
//  5. Invoke the mail provider with deterministic `effect_id`.
//  6. On provider acceptance, fenced-CAS `dispatching -> confirmed` with receipt;
//     on confirm write failure or ambiguous provider error, hold in
//     `reconcile_required` (never release back to `pending`).
func DispatchOrderMessage(ctx context.Context, org *organization.Organization, db *datastore.Datastore, orderID, key string) (OrderMailIntent, error) {
	if org == nil || strings.TrimSpace(org.Name) == "" {
		return OrderMailIntent{}, ErrMailTenantMismatch
	}
	if ns := strings.TrimSpace(db.GetNamespace()); ns != "" && ns != org.Namespace() {
		return OrderMailIntent{}, ErrMailTenantMismatch
	}
	// The sender is the platform's: an org sends through it only when it names
	// "mail" in PlatformServices.
	if !org.PlatformManaged("mail") {
		return OrderMailIntent{}, errMailNotManaged
	}

	leaseSec := int64(fxLease / time.Second)
	now := mailNow().Unix()

	var (
		bindingErr       error
		alreadyConfirmed bool
		alreadyReconcile bool
		movedToReconcile bool
		inFlight         bool
		claimedAuth      bool
		authEpoch        int64
		authToken        string
		msgQueued        queued
		msgDigest        string
		msgEffectID      string
		existingRef      ApprovalRef
		hasRef           bool
		latestIntent     OrderMailIntent
	)

	o, _, err := mailMutate(db, orderID, "claim", func(o *order.Order) bool {
		bindingErr = nil
		alreadyConfirmed = false
		alreadyReconcile = false
		movedToReconcile = false
		inFlight = false
		claimedAuth = false
		authEpoch = 0
		authToken = ""
		existingRef = ApprovalRef{}
		hasRef = false
		latestIntent = OrderMailIntent{}

		m := outboxEntry(o, key)
		q, dg, eid, berr := validateMailBindings(org, db, orderID, key, m)
		if berr != nil {
			bindingErr = berr
			return false
		}
		msgQueued, msgDigest, msgEffectID = q, dg, eid

		st := OrderMailState(mapStr(m, "state"))
		epoch := mapInt64(m, "attempt_epoch")
		claimedAt := mapInt64(m, "claimed_at")

		// Legacy pre-upgrade order record without explicit state machine fields.
		if st == "" {
			legacyDone, legacyAt := fxState(o, "msg:"+key)
			if legacyDone {
				alreadyConfirmed = true
				latestIntent, _ = OrderMailIntentOf(o, key)
				return false
			}
			if legacyAt != 0 {
				m["tenant"] = org.Name
				m["digest"] = dg
				m["effect_id"] = eid
				m["state"] = string(OrderMailReconcileRequired)
				m["attempt_epoch"] = epoch + 1
				m["lease_token"] = ""
				m["claimed_at"] = int64(0)
				m["reconcile_reason"] = "legacy_unsettled_claim"
				m["reconcile_at"] = now
				movedToReconcile = true
				latestIntent, _ = OrderMailIntentOf(o, key)
				return true
			}
			st = OrderMailPending
		}

		switch st {
		case OrderMailConfirmed:
			alreadyConfirmed = true
			latestIntent, _ = OrderMailIntentOf(o, key)
			return false

		case OrderMailReconcileRequired:
			alreadyReconcile = true
			latestIntent, _ = OrderMailIntentOf(o, key)
			return false

		case OrderMailDispatching:
			if claimedAt != 0 && now-claimedAt < leaseSec {
				inFlight = true
				latestIntent, _ = OrderMailIntentOf(o, key)
				return false
			}
			// Stale `dispatching` lease: previous worker committed external dispatch
			// intent and died or stalled past fxLease before checkpointing. Never
			// blind-resend — fence the stale lease and hold for reconciliation.
			m["state"] = string(OrderMailReconcileRequired)
			m["attempt_epoch"] = epoch + 1
			m["lease_token"] = ""
			m["claimed_at"] = int64(0)
			m["reconcile_reason"] = "stale_dispatching_lease"
			m["reconcile_at"] = now
			movedToReconcile = true
			latestIntent, _ = OrderMailIntentOf(o, key)
			return true

		case OrderMailAuthorizing:
			if claimedAt != 0 && now-claimedAt < leaseSec {
				inFlight = true
				latestIntent, _ = OrderMailIntentOf(o, key)
				return false
			}
			// Stale `authorizing` lease: no external mail provider call has been made,
			// so reclaiming with a higher epoch + new lease token is safe (any slow
			// previous worker will be fenced before transitioning to `dispatching`).
		case OrderMailPending:
		default:
			// Unknown persisted state: fail closed to reconciliation.
			m["state"] = string(OrderMailReconcileRequired)
			m["attempt_epoch"] = epoch + 1
			m["lease_token"] = ""
			m["claimed_at"] = int64(0)
			m["reconcile_reason"] = "unknown_dispatch_state:" + string(st)
			m["reconcile_at"] = now
			movedToReconcile = true
			latestIntent, _ = OrderMailIntentOf(o, key)
			return true
		}

		nextEpoch := epoch + 1
		tok := newMailLeaseToken(nextEpoch)
		m["tenant"] = org.Name
		m["digest"] = dg
		m["effect_id"] = eid
		m["state"] = string(OrderMailAuthorizing)
		m["attempt_epoch"] = nextEpoch
		m["lease_token"] = tok
		m["claimed_at"] = now
		claimedAuth = true
		authEpoch = nextEpoch
		authToken = tok
		existingRef, hasRef = refOf(o, key)
		latestIntent, _ = OrderMailIntentOf(o, key)
		return true
	})

	if bindingErr != nil {
		return latestIntent, bindingErr
	}
	if err != nil {
		return latestIntent, err
	}
	if alreadyConfirmed {
		return latestIntent, nil
	}
	if movedToReconcile {
		notifyMailReconcile(ctx, org.Name, latestIntent)
		return latestIntent, fmt.Errorf("%w: %s", ErrMailReconcileRequired, latestIntent.ReconcileReason)
	}
	if alreadyReconcile {
		return latestIntent, fmt.Errorf("%w: %s", ErrMailReconcileRequired, latestIntent.ReconcileReason)
	}
	if inFlight {
		return latestIntent, ErrMailInFlight
	}
	if !claimedAuth {
		return latestIntent, nil
	}

	releaseAuth := func() {
		_, _, _ = mailMutate(db, orderID, "release_auth", func(o *order.Order) bool {
			m := outboxEntry(o, key)
			if m == nil {
				return false
			}
			if OrderMailState(mapStr(m, "state")) != OrderMailAuthorizing ||
				mapInt64(m, "attempt_epoch") != authEpoch ||
				mapStr(m, "lease_token") != authToken {
				return false
			}
			m["state"] = string(OrderMailPending)
			m["attempt_epoch"] = authEpoch + 1
			m["lease_token"] = ""
			m["claimed_at"] = int64(0)
			return true
		})
	}

	// Phase A: Approval gate while holding fenced `authorizing` lease.
	ap := Approvals
	if ap == nil {
		releaseAuth()
		return latestIntent, errNotApproved
	}
	ref := existingRef
	if !hasRef {
		var rerr error
		ref, rerr = ap.Request(ctx, org, ApprovalRequest{
			Scope: msgScope, Key: orderID + ":" + key, Digest: msgDigest,
			Title:   "Send order email to a customer",
			Summary: "To: " + msgQueued.To + "\nSubject: " + msgQueued.Subject + "\n\n" + msgQueued.Body,
			Meta:    map[string]string{"org": org.Name, "order": orderID, "message": key, "effect_id": msgEffectID},
		})
		if rerr != nil {
			releaseAuth()
			return latestIntent, rerr
		}
		if ref.Digest != "" && ref.Digest != msgDigest {
			releaseAuth()
			return latestIntent, ErrMailDigestMismatch
		}
		fenced := false
		_, _, serr := mailMutate(db, orderID, "set_ref", func(o *order.Order) bool {
			fenced = false
			m := outboxEntry(o, key)
			if m == nil {
				fenced = true
				return false
			}
			if OrderMailState(mapStr(m, "state")) != OrderMailAuthorizing ||
				mapInt64(m, "attempt_epoch") != authEpoch ||
				mapStr(m, "lease_token") != authToken {
				fenced = true
				return false
			}
			if _, ok := m["approval"]; ok {
				return false
			}
			m["approval"], m["approvalDigest"] = ref.ID, ref.Digest
			return true
		})
		if fenced {
			return latestIntent, ErrMailLeaseLost
		}
		if serr != nil {
			releaseAuth()
			return latestIntent, serr
		}
	}

	approved, cerr := ap.Consume(ctx, org, ref, msgScope)
	if cerr != nil {
		releaseAuth()
		return latestIntent, cerr
	}
	if !approved {
		releaseAuth()
		return latestIntent, errNotApproved
	}

	// Phase B: Durably commit `dispatching` intent BEFORE calling the external
	// mail provider, fenced by (authEpoch, authToken) + tenant + payload digest.
	dispatchEpoch := authEpoch + 1
	dispatchToken := newMailLeaseToken(dispatchEpoch)
	dispatchAt := mailNow().Unix()
	fenced := false
	bindingErr = nil
	_, _, derr := mailMutate(db, orderID, "dispatching", func(o *order.Order) bool {
		fenced = false
		bindingErr = nil
		m := outboxEntry(o, key)
		if _, _, _, berr := validateMailBindings(org, db, orderID, key, m); berr != nil {
			bindingErr = berr
			return false
		}
		if OrderMailState(mapStr(m, "state")) != OrderMailAuthorizing ||
			mapInt64(m, "attempt_epoch") != authEpoch ||
			mapStr(m, "lease_token") != authToken {
			fenced = true
			return false
		}
		m["state"] = string(OrderMailDispatching)
		m["attempt_epoch"] = dispatchEpoch
		m["lease_token"] = dispatchToken
		m["claimed_at"] = dispatchAt
		m["dispatch_started_at"] = dispatchAt
		latestIntent, _ = OrderMailIntentOf(o, key)
		return true
	})
	if bindingErr != nil {
		return latestIntent, bindingErr
	}
	if fenced {
		return latestIntent, ErrMailLeaseLost
	}
	if derr != nil {
		return latestIntent, derr
	}
	_ = o

	// Phase C: Invoke the external mail provider with stable deterministic EffectID.
	rcpt, sendErr := dispatchOrderMail(ctx, OrderMailMessage{
		Tenant:         org.Name,
		OrderID:        orderID,
		MessageKey:     key,
		To:             msgQueued.To,
		Subject:        msgQueued.Subject,
		Body:           msgQueued.Body,
		EffectID:       msgEffectID,
		IdempotencyKey: msgEffectID,
		PayloadDigest:  msgDigest,
	})

	// Helper to atomically transition our active `dispatching` lease into
	// `reconcile_required`, fenced by (dispatchEpoch, dispatchToken).
	markReconcile := func(reason string, r OrderMailReceipt) (OrderMailIntent, bool, bool, error) {
		var (
			wasFenced  bool
			didMark    bool
			nextIntent OrderMailIntent
		)
		recAt := mailNow().Unix()
		_, _, merr := mailMutate(db, orderID, "reconcile", func(o *order.Order) bool {
			wasFenced = false
			didMark = false
			m := outboxEntry(o, key)
			if m == nil {
				wasFenced = true
				return false
			}
			if OrderMailState(mapStr(m, "state")) != OrderMailDispatching ||
				mapInt64(m, "attempt_epoch") != dispatchEpoch ||
				mapStr(m, "lease_token") != dispatchToken {
				wasFenced = true
				nextIntent, _ = OrderMailIntentOf(o, key)
				return false
			}
			m["state"] = string(OrderMailReconcileRequired)
			m["attempt_epoch"] = dispatchEpoch + 1
			m["lease_token"] = ""
			m["claimed_at"] = int64(0)
			if r.Provider != "" {
				m["provider"] = r.Provider
			}
			if r.MessageID != "" {
				m["provider_message_id"] = r.MessageID
			}
			m["reconcile_reason"] = reason
			m["reconcile_at"] = recAt
			didMark = true
			nextIntent, _ = OrderMailIntentOf(o, key)
			return true
		})
		return nextIntent, didMark, wasFenced, merr
	}

	if sendErr != nil {
		if isDefinitivePreSendFailure(sendErr) {
			// Definitive pre-submission rejection (no external send occurred): safe
			// to release back to pending with a higher epoch.
			_, _, _ = mailMutate(db, orderID, "release_presend", func(o *order.Order) bool {
				m := outboxEntry(o, key)
				if m == nil {
					return false
				}
				if OrderMailState(mapStr(m, "state")) != OrderMailDispatching ||
					mapInt64(m, "attempt_epoch") != dispatchEpoch ||
					mapStr(m, "lease_token") != dispatchToken {
					return false
				}
				m["state"] = string(OrderMailPending)
				m["attempt_epoch"] = dispatchEpoch + 1
				m["lease_token"] = ""
				m["claimed_at"] = int64(0)
				latestIntent, _ = OrderMailIntentOf(o, key)
				return true
			})
			return latestIntent, sendErr
		}
		// Ambiguous / transport / timeout failure: NEVER release for blind resend.
		nextIntent, didMark, wasFenced, _ := markReconcile("ambiguous_provider_error: "+sendErr.Error(), rcpt)
		if wasFenced {
			return nextIntent, ErrMailLeaseLost
		}
		if didMark {
			notifyMailReconcile(ctx, org.Name, nextIntent)
			return nextIntent, fmt.Errorf("%w: %w", ErrMailReconcileRequired, sendErr)
		}
		return latestIntent, fmt.Errorf("%w: %w", ErrMailReconcileRequired, sendErr)
	}

	// Phase D: Provider accepted — fenced completion checkpoint write.
	confirmAt := mailNow().Unix()
	fenced = false
	var confirmedIntent OrderMailIntent
	_, _, confirmErr := mailMutate(db, orderID, "confirm", func(o *order.Order) bool {
		fenced = false
		m := outboxEntry(o, key)
		if m == nil {
			fenced = true
			return false
		}
		if OrderMailState(mapStr(m, "state")) != OrderMailDispatching ||
			mapInt64(m, "attempt_epoch") != dispatchEpoch ||
			mapStr(m, "lease_token") != dispatchToken {
			fenced = true
			confirmedIntent, _ = OrderMailIntentOf(o, key)
			return false
		}
		m["state"] = string(OrderMailConfirmed)
		m["attempt_epoch"] = dispatchEpoch + 1
		m["lease_token"] = ""
		m["claimed_at"] = int64(0)
		m["provider"] = rcpt.Provider
		m["provider_message_id"] = rcpt.MessageID
		m["confirmed_at"] = confirmAt
		setFx(o, "msg:"+key, true)
		confirmedIntent, _ = OrderMailIntentOf(o, key)
		return true
	})
	if fenced {
		return confirmedIntent, ErrMailLeaseLost
	}
	if confirmErr != nil {
		// Provider accepted but completion write failed: NEVER release back to
		// pending. Attempt a fenced transition to reconcile_required; if that also
		// fails, the durable `dispatching` state guarantees recovery will fence it
		// to reconcile_required without resending.
		nextIntent, didMark, wasFenced, _ := markReconcile("completion_checkpoint_failed: "+confirmErr.Error(), rcpt)
		if wasFenced {
			return nextIntent, ErrMailLeaseLost
		}
		if didMark {
			notifyMailReconcile(ctx, org.Name, nextIntent)
			return nextIntent, fmt.Errorf("%w: %w", ErrMailReconcileRequired, confirmErr)
		}
		return latestIntent, fmt.Errorf("%w: completion checkpoint failed: %w", ErrMailReconcileRequired, confirmErr)
	}
	return confirmedIntent, nil
}

// dispatchMessages sends the order's queued messages that are approved and not yet
// sent, and returns how many are still withheld (pending approval, in flight, or
// held for reconciliation).
func dispatchMessages(ctx context.Context, org *organization.Organization, db *datastore.Datastore, orderID string) (int, error) {
	if org == nil || strings.TrimSpace(org.Name) == "" {
		return 0, ErrMailTenantMismatch
	}
	if ns := strings.TrimSpace(db.GetNamespace()); ns != "" && ns != org.Namespace() {
		return 0, ErrMailTenantMismatch
	}
	o, ok := loadOrder(db, orderID)
	if !ok {
		return 0, fmt.Errorf("order %s not found", orderID)
	}
	box := outboxOf(o)
	keys := make([]string, 0, len(box))
	for k := range box {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	withheld := 0
	for _, k := range keys {
		intent, _ := OrderMailIntentOf(o, k)
		if intent.State == OrderMailConfirmed {
			continue
		}
		if !org.PlatformManaged("mail") {
			withheld++
			continue
		}
		_, err := DispatchOrderMessage(ctx, org, db, orderID, k)
		if err != nil {
			if !errors.Is(err, errNotApproved) && !errors.Is(err, errMailNotManaged) && !errors.Is(err, ErrMailInFlight) {
				log.Warn("order %s: %s not sent: %v", orderID, k, err, ctx)
			}
			withheld++
		}
	}
	return withheld, nil
}

// SendApprovedMessages sends what has been approved since, for every paid order
// of the org that still has a message waiting.
func SendApprovedMessages(ctx context.Context, org *organization.Organization) (int, error) {
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	var orders []*order.Order
	if _, err := order.Query(db).Filter("PaymentStatus=", string(payment.Paid)).Order("-CreatedAt").Limit(200).GetAll(&orders); err != nil {
		return 0, err
	}
	sent := 0
	for _, o := range orders {
		box := outboxOf(o)
		pending := 0
		for k := range box {
			if intent, ok := OrderMailIntentOf(o, k); ok && intent.State != OrderMailConfirmed {
				pending++
			}
		}
		if pending == 0 {
			continue
		}
		left, err := dispatchMessages(ctx, org, db, o.Id())
		if err != nil {
			return sent, err
		}
		sent += pending - left
	}
	return sent, nil
}

// SweepCheckouts is the recurring job: it releases expired checkouts and sends the
// customer mail approved since the last pass, for every organization with native
// checkout on. Safe for any number of workers at once.
func SweepCheckouts(ctx context.Context, now time.Time) (int, error) {
	var orgs []*organization.Organization
	if _, err := organization.Query(datastore.New(ctx)).GetAll(&orgs); err != nil {
		return 0, err
	}
	n := 0
	var first error
	for _, org := range orgs {
		if org.NativeCheckout != "test" && org.NativeCheckout != "live" {
			continue
		}
		k, err := ReleaseExpiredOrders(ctx, org, now)
		n += k
		if err == nil {
			_, err = SendApprovedMessages(ctx, org)
		}
		if err != nil && first == nil {
			first = fmt.Errorf("org %s: %w", org.Name, err)
		}
	}
	return n, first
}
