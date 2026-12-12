package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
)

// Customer email is outbound communication through the platform's sender: it needs the
// org's named authorization (PlatformServices "mail") and a human's approval of
// that exact message. A confirmation or tracking email is queued on the order with
// the digest of its recipient, subject and body, and sent when Approvals
// says that digest is approved for customer.message — the action the tenant's
// approval policy (carbon-district facts/approval_policy.json) sets per_action_approval.

// msgScope is the approval policy's action for a message to a customer.
const msgScope = "mail.send"

const omOutbox = "_outbox"

var errNotApproved = errors.New("message not approved")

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
// true once, for the one caller that took the approval: false while it is pending,
// denied, expired or already taken.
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

// refOf is the approval requested for the order message, if one was.
func refOf(o *order.Order, key string) (ApprovalRef, bool) {
	raw, _ := orderMeta(o)[omOutbox].(map[string]any)
	m, _ := raw[key].(map[string]any)
	id, _ := m["approval"].(string)
	dg, _ := m["approvalDigest"].(string)
	return ApprovalRef{ID: id, Digest: dg}, id != ""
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
		// The sender is the platform's: an org sends through it only when it names
		// "mail" in PlatformServices.
		if !org.PlatformManaged("mail") {
			withheld++
			continue
		}
		// Claim first, then request, then consume, then send: of any number of workers
		// one holds the claim, so one asks, one consumes the approval and one message
		// goes out. The request is idempotent by the order's message, so a retry after a
		// crash finds the same approval.
		err := once(db, orderID, fx, func(o *order.Order) error {
			ap := Approvals
			if ap == nil {
				return errNotApproved
			}
			ref, ok := refOf(o, k)
			if !ok {
				var err error
				ref, err = ap.Request(ctx, org, ApprovalRequest{
					Scope: msgScope, Key: orderID + ":" + k, Digest: q.digest(),
					Title:   "Send order email to a customer",
					Summary: "To: " + q.To + "\nSubject: " + q.Subject + "\n\n" + q.Body,
					Meta:    map[string]string{"order": orderID, "message": k},
				})
				if err != nil {
					return err
				}
				if err := setRef(db, orderID, k, ref); err != nil {
					return err
				}
			}
			approved, err := ap.Consume(ctx, org, ref, msgScope)
			if err != nil {
				return err
			}
			if !approved {
				return errNotApproved
			}
			return SendOrderMail(ctx, q.To, q.Subject, q.Body)
		})
		if err != nil {
			if !errors.Is(err, errNotApproved) {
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

func setRef(db *datastore.Datastore, orderID, key string, ref ApprovalRef) error {
	_, _, err := mutateOrder(db, orderID, func(o *order.Order) bool {
		raw, _ := orderMeta(o)[omOutbox].(map[string]any)
		m, _ := raw[key].(map[string]any)
		if m == nil {
			return false
		}
		if _, ok := m["approval"]; ok {
			return false
		}
		m["approval"], m["approvalDigest"] = ref.ID, ref.Digest
		return true
	})
	return err
}
