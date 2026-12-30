package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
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
// the digest of its recipient, subject and body, and sent when Approvals
// says that digest is approved for customer.message — the action the tenant's
// approval policy (carbon-district facts/approval_policy.json) sets per_action_approval.
//
// Approval receipt replay (Auto's idempotent Consume) is strictly separated from
// permission to blindly retry an external send:
//   - Before invoking SendOrderMail, dispatch persists tenant/order/message/digest-bound
//     intent, a deterministic effect identifier (Idempotency-Key), a monotonic attempt
//     number, an active lease token, and state="in_flight".
//   - Completion ("sent" + provider receipt) and failure transitions verify the active
//     attempt and lease token, fencing slow workers whose lease expired.
//   - If an attempt entered "in_flight" and crashed before checkpointing (stale lease
//     reclaimed) or returned an ambiguous transport/timeout/in-flight-stuck error, the
//     entry transitions to "uncertain" (held for reconciliation/owner review) and is
//     NEVER blindly resent.

// msgScope is the approval policy's action for a message to a customer.
const msgScope = "customer.message"

const omOutbox = "_outbox"

// Outbound customer message dispatch states.
const (
	OutboundStatePending   = "pending"
	OutboundStateInFlight  = "in_flight"
	OutboundStateSent      = "sent"
	OutboundStateUncertain = "uncertain"
	OutboundStateRefused   = "refused"
)

var (
	errNotApproved      = errors.New("message not approved")
	errLeaseFenced      = errors.New("outbound message lease fenced")
	errMessageUncertain = errors.New("outbound message outcome uncertain; held for reconciliation")
	errMessageRefused   = errors.New("outbound message refused")
)

// Package-private seams for deterministic recovery tests; production always uses
// time.Now and mutateOrder.
var (
	outboundNow         = time.Now
	mutateOutboundOrder = mutateOrder
	leaseSeq            atomic.Uint64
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
// true when the approval is consumed for that key (including idempotent receipt
// replay for recovery) and false while it is pending, denied, expired or taken
// under another key.
type Approver interface {
	Request(ctx context.Context, org *organization.Organization, r ApprovalRequest) (ApprovalRef, error)
	Consume(ctx context.Context, org *organization.Organization, ref ApprovalRef, scope string) (bool, error)
}

// Approvals is the host's gate. nil, the default, approves nothing: a host that has not
// wired its approvals sends no customer mail.
var Approvals Approver

// OutboundMessageState is the durable dispatch state and provider receipt of one
// queued customer order message.
type OutboundMessageState struct {
	Org            string               `json:"org,omitempty"`
	To             string               `json:"to"`
	Subject        string               `json:"subject"`
	Body           string               `json:"body"`
	Digest         string               `json:"digest"`
	EffectKey      string               `json:"effect_key,omitempty"`
	State          string               `json:"state"`
	Attempt        int64                `json:"attempt,omitempty"`
	LeaseToken     string               `json:"lease_token,omitempty"`
	LeaseUntil     int64                `json:"lease_until,omitempty"`
	ClaimedAt      int64                `json:"claimed_at,omitempty"`
	DispatchedAt   int64                `json:"dispatched_at,omitempty"`
	SentAt         int64                `json:"sent_at,omitempty"`
	ApprovalID     string               `json:"approval,omitempty"`
	ApprovalDigest string               `json:"approval_digest,omitempty"`
	Receipt        mail.DeliveryReceipt `json:"receipt,omitempty"`
	LastError      string               `json:"last_error,omitempty"`
}

type queued struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// OutboundMessageDigest returns the canonical SHA-256 hex digest of a customer message.
func OutboundMessageDigest(to, subject, body string) string {
	return (queued{To: to, Subject: subject, Body: body}).digest()
}

// MessageEffectKey returns the deterministic, tenant/order/message/digest-bound
// Idempotency-Key passed to the host mail delivery rail (always <= 128 ASCII chars).
func MessageEffectKey(orgName, orderID, kind, digest string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q\n%q\n%q\n%q\n", strings.TrimSpace(orgName), strings.TrimSpace(orderID), strings.TrimSpace(kind), strings.TrimSpace(digest))
	return "cmsg_" + hex.EncodeToString(h.Sum(nil))
}

func (q queued) digest() string {
	b, _ := json.Marshal([]string{q.To, q.Subject, q.Body})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func queuedFromMap(m map[string]any) queued {
	to, _ := m["to"].(string)
	sub, _ := m["subject"].(string)
	body, _ := m["body"].(string)
	return queued{To: to, Subject: sub, Body: body}
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

func metaInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}

func receiptFromMap(v any) mail.DeliveryReceipt {
	m, _ := v.(map[string]any)
	if m == nil {
		return mail.DeliveryReceipt{}
	}
	return mail.DeliveryReceipt{
		Provider:       strOf(m["provider"]),
		MessageID:      strOf(m["message_id"]),
		IdempotencyKey: strOf(m["idempotency_key"]),
	}
}

func stateOfEntry(o *order.Order, key string, m map[string]any) string {
	if done, _ := fxState(o, "msg:"+key); done {
		return OutboundStateSent
	}
	if s := strOf(m["state"]); s != "" {
		return s
	}
	return OutboundStatePending
}

func outboxEntryState(o *order.Order, key string, m map[string]any) OutboundMessageState {
	q := queuedFromMap(m)
	dg := strOf(m["digest"])
	if dg == "" {
		dg = q.digest()
	}
	return OutboundMessageState{
		Org:            strOf(m["org"]),
		To:             q.To,
		Subject:        q.Subject,
		Body:           q.Body,
		Digest:         dg,
		EffectKey:      strOf(m["effectKey"]),
		State:          stateOfEntry(o, key, m),
		Attempt:        metaInt64(m["attempt"]),
		LeaseToken:     strOf(m["leaseToken"]),
		LeaseUntil:     metaInt64(m["leaseUntil"]),
		ClaimedAt:      metaInt64(m["claimedAt"]),
		DispatchedAt:   metaInt64(m["dispatchedAt"]),
		SentAt:         metaInt64(m["sentAt"]),
		ApprovalID:     strOf(m["approval"]),
		ApprovalDigest: strOf(m["approvalDigest"]),
		Receipt:        receiptFromMap(m["receipt"]),
		LastError:      strOf(m["lastError"]),
	}
}

// InspectOutbox returns the durable dispatch state of every queued message on o.
func InspectOutbox(o *order.Order) map[string]OutboundMessageState {
	out := map[string]OutboundMessageState{}
	if o == nil {
		return out
	}
	raw, _ := orderMeta(o)[omOutbox].(map[string]any)
	for k, v := range raw {
		m, _ := v.(map[string]any)
		if m == nil {
			continue
		}
		out[k] = outboxEntryState(o, k, m)
	}
	return out
}

// OutboxState returns the durable dispatch state of a single queued message on o.
func OutboxState(o *order.Order, key string) (OutboundMessageState, bool) {
	if o == nil {
		return OutboundMessageState{}, false
	}
	raw, _ := orderMeta(o)[omOutbox].(map[string]any)
	m, _ := raw[key].(map[string]any)
	if m == nil {
		return OutboundMessageState{}, false
	}
	return outboxEntryState(o, key, m), true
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

// queueMessage records the message under key bound to orgName and its payload digest.
// Calling again with the same key changes nothing.
func queueMessage(db *datastore.Datastore, orgName, orderID, key string, q queued) error {
	orgName = strings.TrimSpace(orgName)
	dg := q.digest()
	entry := map[string]any{
		"to":      q.To,
		"subject": q.Subject,
		"body":    q.Body,
		"digest":  dg,
		"state":   OutboundStatePending,
	}
	if orgName != "" {
		entry["org"] = orgName
		entry["effectKey"] = MessageEffectKey(orgName, orderID, key, dg)
	}
	_, _, err := mutateOutboundOrder(db, orderID, func(o *order.Order) bool {
		raw, _ := orderMeta(o)[omOutbox].(map[string]any)
		if _, ok := raw[key]; ok {
			return false
		}
		if raw == nil {
			raw = map[string]any{}
		}
		raw[key] = entry
		orderMeta(o)[omOutbox] = raw
		return true
	})
	return err
}

func dispatchMail(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error) {
	if SendOrderMailKeyed != nil {
		rcpt, err := SendOrderMailKeyed(ctx, req)
		if err != nil {
			return mail.DeliveryReceipt{}, err
		}
		if rcpt.IdempotencyKey == "" {
			rcpt.IdempotencyKey = req.IdempotencyKey
		}
		return rcpt, nil
	}
	var rcpt mail.DeliveryReceipt
	sendCtx := mail.WithReceiptSink(mail.WithDispatch(ctx, req), &rcpt)
	if err := SendOrderMail(sendCtx, req.To, req.Subject, req.Body); err != nil {
		return mail.DeliveryReceipt{}, err
	}
	if rcpt.IdempotencyKey == "" {
		rcpt.IdempotencyKey = req.IdempotencyKey
	}
	return rcpt, nil
}

type claimStep int

const (
	stepSkipDone claimStep = iota
	stepBusy
	stepUncertain
	stepRefused
	stepClaimed
)

// dispatchMessages sends the order's queued messages that are approved and not yet
// sent, and returns how many are still withheld (pending, in_flight, uncertain, or refused).
func dispatchMessages(ctx context.Context, org *organization.Organization, db *datastore.Datastore, orderID string) (int, error) {
	_, withheld, err := dispatchMessagesAt(ctx, org, db, orderID, outboundNow)
	return withheld, err
}

func dispatchMessagesAt(ctx context.Context, org *organization.Organization, db *datastore.Datastore, orderID string, nowFn func() time.Time) (int, int, error) {
	if nowFn == nil {
		nowFn = outboundNow
	}
	o, ok := loadOrder(db, orderID)
	if !ok {
		return 0, 0, fmt.Errorf("order %s not found", orderID)
	}
	box := outboxOf(o)
	keys := make([]string, 0, len(box))
	for k := range box {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	sentNow := 0
	withheld := 0
	for _, k := range keys {
		didSend, stillWithheld, err := dispatchOneMessage(ctx, org, db, orderID, k, nowFn)
		if didSend {
			sentNow++
		}
		if stillWithheld {
			withheld++
		}
		if err != nil && !errors.Is(err, errNotApproved) {
			log.Warn("order %s: %s not sent: %v", orderID, k, err, ctx)
		}
	}
	return sentNow, withheld, nil
}

func dispatchOneMessage(ctx context.Context, org *organization.Organization, db *datastore.Datastore, orderID, key string, nowFn func() time.Time) (sent bool, withheld bool, err error) {
	if org == nil || strings.TrimSpace(org.Name) == "" {
		return false, true, errMessageRefused
	}
	orgName := strings.TrimSpace(org.Name)

	// Quick read-only check before checking platform authorization / approvals so
	// already-sent messages are never miscounted as withheld.
	if o, ok := loadOrder(db, orderID); ok {
		if st, exists := OutboxState(o, key); !exists || st.State == OutboundStateSent {
			return false, false, nil
		}
	}

	// The sender is the platform's: an org sends through it only when it names
	// "mail" in PlatformServices.
	if !org.PlatformManaged("mail") {
		return false, true, errNotApproved
	}
	ap := Approvals
	if ap == nil {
		return false, true, errNotApproved
	}

	// Phase 1: Atomically inspect durable state, expire stale in_flight leases to
	// "uncertain" (NEVER blind resend), reject cross-tenant or digest mismatches,
	// or claim a fenced pre-dispatch lease while state=="pending".
	var (
		step             claimStep
		claimedAttempt   int64
		claimedToken     string
		claimedQ         queued
		claimedDigest    string
		claimedEffectKey string
		claimedRef       ApprovalRef
		hasRef           bool
	)
	_, _, err = mutateOutboundOrder(db, orderID, func(o *order.Order) bool {
		step = stepSkipDone
		claimedAttempt = 0
		claimedToken = ""
		claimedQ = queued{}
		claimedDigest = ""
		claimedEffectKey = ""
		claimedRef = ApprovalRef{}
		hasRef = false

		raw, _ := orderMeta(o)[omOutbox].(map[string]any)
		m, _ := raw[key].(map[string]any)
		if m == nil {
			step = stepSkipDone
			return false
		}
		st := stateOfEntry(o, key, m)
		if st == OutboundStateSent {
			step = stepSkipDone
			return false
		}

		// Tenant binding check: refuse cross-tenant dispatch without mutating the entry.
		storedOrg := strings.TrimSpace(strOf(m["org"]))
		if storedOrg != "" && storedOrg != orgName {
			step = stepRefused
			return false
		}

		if st == OutboundStateUncertain {
			step = stepUncertain
			return false
		}
		if st == OutboundStateRefused {
			step = stepRefused
			return false
		}

		q := queuedFromMap(m)
		dg := q.digest()
		storedDigest := strOf(m["digest"])
		appID := strOf(m["approval"])
		appDigest := strOf(m["approvalDigest"])
		if (storedDigest != "" && storedDigest != dg) || (appDigest != "" && appDigest != dg) {
			m["state"] = OutboundStateRefused
			m["leaseToken"] = ""
			m["leaseUntil"] = int64(0)
			m["lastError"] = "message digest mismatch"
			step = stepRefused
			return true
		}

		nowUnix := nowFn().Unix()
		leaseUntil := metaInt64(m["leaseUntil"])

		// An attempt that already persisted dispatch intent ("in_flight") may have
		// been accepted by the external mail provider. When its lease expires, fence
		// the stale worker by bumping attempt and move to "uncertain" — NEVER resend.
		if st == OutboundStateInFlight {
			if leaseUntil > 0 && nowUnix < leaseUntil {
				step = stepBusy
				return false
			}
			m["attempt"] = metaInt64(m["attempt"]) + 1
			m["state"] = OutboundStateUncertain
			m["leaseToken"] = ""
			m["leaseUntil"] = int64(0)
			m["lastError"] = "stale in_flight lease expired after dispatch intent; held for reconciliation"
			step = stepUncertain
			return true
		}

		// Phase-1 claim while state=="pending" (no external send has entered flight).
		if curTok := strOf(m["leaseToken"]); curTok != "" && leaseUntil > 0 && nowUnix < leaseUntil {
			step = stepBusy
			return false
		}
		nextAttempt := metaInt64(m["attempt"]) + 1
		tok := fmt.Sprintf("att-%d-%d", nextAttempt, leaseSeq.Add(1))
		effectKey := MessageEffectKey(orgName, orderID, key, dg)

		m["org"] = orgName
		m["digest"] = dg
		m["effectKey"] = effectKey
		m["state"] = OutboundStatePending
		m["attempt"] = nextAttempt
		m["leaseToken"] = tok
		m["claimedAt"] = nowUnix
		m["leaseUntil"] = nowUnix + int64(fxLease/time.Second)

		claimedAttempt = nextAttempt
		claimedToken = tok
		claimedQ = q
		claimedDigest = dg
		claimedEffectKey = effectKey
		claimedRef = ApprovalRef{ID: appID, Digest: appDigest}
		hasRef = appID != ""
		step = stepClaimed
		return true
	})
	if err != nil {
		return false, true, err
	}
	switch step {
	case stepSkipDone:
		return false, false, nil
	case stepBusy:
		return false, true, nil
	case stepUncertain:
		return false, true, errMessageUncertain
	case stepRefused:
		return false, true, errMessageRefused
	}

	releasePending := func(reason string) {
		_, _, _ = mutateOutboundOrder(db, orderID, func(o *order.Order) bool {
			raw, _ := orderMeta(o)[omOutbox].(map[string]any)
			m, _ := raw[key].(map[string]any)
			if m == nil {
				return false
			}
			if stateOfEntry(o, key, m) != OutboundStatePending || metaInt64(m["attempt"]) != claimedAttempt || strOf(m["leaseToken"]) != claimedToken {
				return false
			}
			m["leaseToken"] = ""
			m["leaseUntil"] = int64(0)
			if reason != "" {
				m["lastError"] = reason
			}
			return true
		})
	}

	// Phase 1b: Request and consume human approval while still in "pending".
	if !hasRef {
		ref, rerr := ap.Request(ctx, org, ApprovalRequest{
			Scope: msgScope, Key: orderID + ":" + key, Digest: claimedDigest,
			Title:   "Send order email to a customer",
			Summary: "To: " + claimedQ.To + "\nSubject: " + claimedQ.Subject + "\n\n" + claimedQ.Body,
			Meta:    map[string]string{"order": orderID, "message": key, "effect_key": claimedEffectKey},
		})
		if rerr != nil {
			releasePending(rerr.Error())
			return false, true, rerr
		}
		if ref.Digest != "" && ref.Digest != claimedDigest {
			_, _, _ = mutateOutboundOrder(db, orderID, func(o *order.Order) bool {
				raw, _ := orderMeta(o)[omOutbox].(map[string]any)
				m, _ := raw[key].(map[string]any)
				if m == nil || stateOfEntry(o, key, m) != OutboundStatePending || metaInt64(m["attempt"]) != claimedAttempt || strOf(m["leaseToken"]) != claimedToken {
					return false
				}
				m["state"] = OutboundStateRefused
				m["leaseToken"] = ""
				m["leaseUntil"] = int64(0)
				m["lastError"] = "approval digest mismatch"
				return true
			})
			return false, true, errMessageRefused
		}
		var savedRef bool
		_, _, rerr = mutateOutboundOrder(db, orderID, func(o *order.Order) bool {
			savedRef = false
			raw, _ := orderMeta(o)[omOutbox].(map[string]any)
			m, _ := raw[key].(map[string]any)
			if m == nil || stateOfEntry(o, key, m) != OutboundStatePending || metaInt64(m["attempt"]) != claimedAttempt || strOf(m["leaseToken"]) != claimedToken {
				return false
			}
			if strOf(m["approval"]) == "" {
				m["approval"], m["approvalDigest"] = ref.ID, ref.Digest
			}
			savedRef = true
			return true
		})
		if rerr != nil {
			releasePending(rerr.Error())
			return false, true, rerr
		}
		if !savedRef {
			return false, true, errLeaseFenced
		}
		claimedRef = ref
	}

	approved, cerr := ap.Consume(ctx, org, claimedRef, msgScope)
	if cerr != nil {
		releasePending(cerr.Error())
		return false, true, cerr
	}
	if !approved {
		releasePending("")
		return false, true, errNotApproved
	}

	// Phase 2: Durably persist dispatch intent ("in_flight") BEFORE invoking any
	// external mail transport, verifying the Phase-1 lease is still active and the
	// tenant and payload digest have not changed.
	var (
		enteredFlight bool
		flightRefused bool
	)
	_, _, err = mutateOutboundOrder(db, orderID, func(o *order.Order) bool {
		enteredFlight = false
		flightRefused = false

		raw, _ := orderMeta(o)[omOutbox].(map[string]any)
		m, _ := raw[key].(map[string]any)
		if m == nil {
			return false
		}
		if stateOfEntry(o, key, m) != OutboundStatePending {
			return false
		}
		if metaInt64(m["attempt"]) != claimedAttempt || strOf(m["leaseToken"]) != claimedToken {
			return false
		}
		if strings.TrimSpace(strOf(m["org"])) != orgName {
			return false
		}
		nowUnix := nowFn().Unix()
		leaseUntil := metaInt64(m["leaseUntil"])
		if leaseUntil == 0 || nowUnix >= leaseUntil {
			return false
		}
		curDigest := queuedFromMap(m).digest()
		if curDigest != claimedDigest || (strOf(m["digest"]) != "" && strOf(m["digest"]) != curDigest) || (strOf(m["approvalDigest"]) != "" && strOf(m["approvalDigest"]) != curDigest) {
			m["state"] = OutboundStateRefused
			m["leaseToken"] = ""
			m["leaseUntil"] = int64(0)
			m["lastError"] = "message digest changed before dispatch"
			flightRefused = true
			return true
		}

		m["state"] = OutboundStateInFlight
		m["org"] = orgName
		m["digest"] = claimedDigest
		m["effectKey"] = claimedEffectKey
		m["dispatchedAt"] = nowUnix
		m["leaseUntil"] = nowUnix + int64(fxLease/time.Second)
		m["lastError"] = ""
		enteredFlight = true
		return true
	})
	if err != nil {
		return false, true, err
	}
	if flightRefused {
		return false, true, errMessageRefused
	}
	if !enteredFlight {
		return false, true, errLeaseFenced
	}

	// Phase 3: Invoke external mail delivery with deterministic effect identity.
	req := mail.DispatchRequest{
		Org:            orgName,
		OrderID:        orderID,
		Kind:           key,
		Digest:         claimedDigest,
		IdempotencyKey: claimedEffectKey,
		To:             claimedQ.To,
		Subject:        claimedQ.Subject,
		Body:           claimedQ.Body,
	}
	rcpt, sendErr := dispatchMail(ctx, req)

	// Phase 4: Fenced checkpoint write verifying active attempt and leaseToken.
	if sendErr == nil {
		if rcpt.IdempotencyKey == "" {
			rcpt.IdempotencyKey = claimedEffectKey
		}
		var settled bool
		_, _, cerr := mutateOutboundOrder(db, orderID, func(o *order.Order) bool {
			settled = false
			raw, _ := orderMeta(o)[omOutbox].(map[string]any)
			m, _ := raw[key].(map[string]any)
			if m == nil {
				return false
			}
			if stateOfEntry(o, key, m) != OutboundStateInFlight || metaInt64(m["attempt"]) != claimedAttempt || strOf(m["leaseToken"]) != claimedToken {
				return false
			}
			m["state"] = OutboundStateSent
			m["sentAt"] = nowFn().Unix()
			m["leaseToken"] = ""
			m["leaseUntil"] = int64(0)
			m["lastError"] = ""
			m["receipt"] = map[string]any{
				"provider":        rcpt.Provider,
				"message_id":      rcpt.MessageID,
				"idempotency_key": rcpt.IdempotencyKey,
			}
			setFx(o, "msg:"+key, true)
			settled = true
			return true
		})
		if cerr != nil {
			// Completion write failed after provider acceptance: leave state="in_flight"
			// so recovery transitions it to "uncertain" rather than resending.
			return false, true, cerr
		}
		if !settled {
			return false, true, errLeaseFenced
		}
		return true, false, nil
	}

	if mail.IsPreDispatch(sendErr) {
		_, _, _ = mutateOutboundOrder(db, orderID, func(o *order.Order) bool {
			raw, _ := orderMeta(o)[omOutbox].(map[string]any)
			m, _ := raw[key].(map[string]any)
			if m == nil {
				return false
			}
			if stateOfEntry(o, key, m) != OutboundStateInFlight || metaInt64(m["attempt"]) != claimedAttempt || strOf(m["leaseToken"]) != claimedToken {
				return false
			}
			m["state"] = OutboundStatePending
			m["leaseToken"] = ""
			m["leaseUntil"] = int64(0)
			m["lastError"] = sendErr.Error()
			return true
		})
		return false, true, sendErr
	}

	// Ambiguous transport/timeout/in-flight-stuck error: move to "uncertain"
	// (fenced by attempt + leaseToken) and NEVER silently release for blind resend.
	_, _, _ = mutateOutboundOrder(db, orderID, func(o *order.Order) bool {
		raw, _ := orderMeta(o)[omOutbox].(map[string]any)
		m, _ := raw[key].(map[string]any)
		if m == nil {
			return false
		}
		if stateOfEntry(o, key, m) != OutboundStateInFlight || metaInt64(m["attempt"]) != claimedAttempt || strOf(m["leaseToken"]) != claimedToken {
			return false
		}
		m["state"] = OutboundStateUncertain
		m["leaseToken"] = ""
		m["leaseUntil"] = int64(0)
		m["lastError"] = sendErr.Error()
		return true
	})
	return false, true, fmt.Errorf("%w: %v", errMessageUncertain, sendErr)
}

// SendApprovedMessages sends what has been approved since, for every paid order
// of the org that still has a message waiting.
func SendApprovedMessages(ctx context.Context, org *organization.Organization) (int, error) {
	return SendApprovedMessagesAt(ctx, org, time.Time{})
}

// SendApprovedMessagesAt sends what has been approved and expires any stale in-flight
// outbound message leases relative to now.
func SendApprovedMessagesAt(ctx context.Context, org *organization.Organization, now time.Time) (int, error) {
	nowFn := outboundNow
	if !now.IsZero() {
		nowFn = func() time.Time { return now }
	}
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	var orders []*order.Order
	if _, err := order.Query(db).Filter("PaymentStatus=", string(payment.Paid)).Order("-CreatedAt").Limit(200).GetAll(&orders); err != nil {
		return 0, err
	}
	sent := 0
	for _, o := range orders {
		outbox := InspectOutbox(o)
		actionable := false
		for _, st := range outbox {
			if st.State == OutboundStatePending || st.State == OutboundStateInFlight {
				actionable = true
				break
			}
		}
		if !actionable {
			continue
		}
		n, _, err := dispatchMessagesAt(ctx, org, db, o.Id(), nowFn)
		if err != nil {
			return sent, err
		}
		sent += n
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
		// Approved mail goes out whatever the release met.
		if _, merr := SendApprovedMessagesAt(ctx, org, now); err == nil {
			err = merr
		}
		if err != nil && first == nil {
			first = fmt.Errorf("org %s: %w", org.Name, err)
		}
	}
	return n, first
}
