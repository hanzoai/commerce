package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
)

// Customer email is outbound communication: it goes only after a human approved
// that exact message. A confirmation or tracking email is queued on the order with
// the digest of its recipient, subject and body, and sent when ApproveMessage
// says that digest is approved for customer.message — the action the tenant's
// approval policy (carbon-district facts/approval_policy.json) sets per_action_approval.

// msgScope is the approval policy's action for a message to a customer.
const msgScope = "customer.message"

const omOutbox = "_outbox"

// OutboundMessage holds the customer message payload passed in context to
// ApproveMessage so a host approval inbox (e.g. Hanzo Auto Inbox) can display
// the exact recipient, subject, and body alongside the payload digest.
type OutboundMessage struct {
	To      string
	Subject string
	Body    string
}

type outboundMessageCtxKey struct{}

// OutboundMessageFrom extracts the pending customer email payload attached to
// ctx when ApproveMessage is invoked by dispatchMessages.
func OutboundMessageFrom(ctx context.Context) (OutboundMessage, bool) {
	if ctx == nil {
		return OutboundMessage{}, false
	}
	msg, ok := ctx.Value(outboundMessageCtxKey{}).(OutboundMessage)
	return msg, ok
}

// ApproveMessage reports whether a human approved the message with this digest for
// the action, consuming the approval (Hanzo Auto's approval inbox:
// POST /v1/auto/inbox/approvals/{id}/consume, bound to org, action and payload
// hash). key is the idempotency key, one per order message, so asking again after a
// crash consumes nothing twice. The default approves nothing: a host that has not
// wired its approvals sends no customer mail.
var ApproveMessage = func(ctx context.Context, org *organization.Organization, action, digest, key string) (bool, error) {
	return false, nil
}

type queued struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

func (q queued) digest() string {
	b, _ := json.Marshal([]string{q.To, q.Subject, q.Body})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func outboxOf(o *order.Order) map[string]queued {
	out := map[string]queued{}
	raw, _ := orderMeta(o)[omOutbox].(map[string]any)
	for k, v := range raw {
		m, _ := v.(map[string]any)
		to, _ := m["to"].(string)
		sub, _ := m["subject"].(string)
		body, _ := m["body"].(string)
		out[k] = queued{to, sub, body}
	}
	return out
}

// queueMessage records the message under key. The same key again changes nothing.
func queueMessage(db *datastore.Datastore, orderID, key string, q queued) error {
	_, _, err := mutateOrder(db, orderID, func(o *order.Order) bool {
		raw, _ := orderMeta(o)[omOutbox].(map[string]any)
		if _, ok := raw[key]; ok {
			return false
		}
		if raw == nil {
			raw = map[string]any{}
		}
		raw[key] = map[string]any{"to": q.To, "subject": q.Subject, "body": q.Body}
		orderMeta(o)[omOutbox] = raw
		return true
	})
	return err
}

// dispatchMessages sends the order's queued messages that are approved and not yet
// sent, and returns how many are still withheld. A message goes out at most once:
// the send is claimed like any order effect.
func dispatchMessages(ctx context.Context, org *organization.Organization, db *datastore.Datastore, orderID string) (int, error) {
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
		fx := "msg:" + k
		if done, _ := fxState(o, fx); done {
			continue
		}
		q := box[k]
		msgCtx := context.WithValue(ctx, outboundMessageCtxKey{}, OutboundMessage{To: q.To, Subject: q.Subject, Body: q.Body})
		approved, err := ApproveMessage(msgCtx, org, msgScope, q.digest(), orderID+":"+k)
		if err != nil || !approved {
			if err != nil {
				log.Warn("order %s: approval for %s not checked: %v", orderID, k, err, ctx)
			}
			withheld++
			continue
		}
		if err := once(db, orderID, fx, func(*order.Order) error { return SendOrderMail(ctx, q.To, q.Subject, q.Body) }); err != nil {
			log.Warn("order %s: %s not sent: %v", orderID, k, err, ctx)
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
			if done, _ := fxState(o, "msg:"+k); !done {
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
