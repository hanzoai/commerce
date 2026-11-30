package entitlement

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/orm"
)

func init() {
	orm.Register[Entitlement]("entitlement", orm.WithStringKey[Entitlement]())
}

// Entitlement is a durable grant of a plan to a user in an org.
// Keyed on (org, user, plan, order) so the same order+plan can never grant twice,
// while multi-item orders can grant distinct plans revocable together by order.
type Entitlement struct {
	mixin.Model[Entitlement]

	Org         string `json:"org"`                   // org slug
	User        string `json:"user"`                  // user IAM sub (Hanzo ID)
	Plan        string `json:"plan"`                  // plan slug, e.g. "founders-edition"
	Order       string `json:"order"`                 // Square/processor order id (server-side source of truth)
	Payment     string `json:"payment,omitempty"`     // Settled processor payment id for refund lookup
	AmountCents int64  `json:"amountCents,omitempty"` // Settled order amount in minor units
	Active      bool   `json:"active"`                // true = grant in effect
	RevokedAt   string `json:"revokedAt"`             // RFC3339 when revoked (full refund)
}

func (e *Entitlement) Load(ps []datastore.Property) error {
	return datastore.LoadStruct(e, ps)
}
func (e *Entitlement) Save() ([]datastore.Property, error) {
	return datastore.SaveStruct(e)
}

func db(ctx context.Context) *datastore.Datastore {
	return datastore.New(nscontext.WithNamespace(ctx, "system"))
}

// EntitlementKey returns the (org, user, order) prefix key.
func EntitlementKey(org, user, order string) string {
	return strings.Join([]string{org, user, order}, ":")
}

func planEntitlementKey(org, user, plan, order string) string {
	return strings.Join([]string{org, user, plan, order}, ":")
}

func queryRows(d *datastore.Datastore, q *datastore.Query) ([]*Entitlement, error) {
	rows := make([]*Entitlement, 0)
	keys, err := q.GetAll(&rows)
	if err != nil {
		return nil, err
	}
	for i, row := range rows {
		row.Rebind(d)
		if i < len(keys) && keys[i] != nil {
			_ = row.SetKey(keys[i])
		}
	}
	return rows, nil
}

// Grant creates or re-activates the entitlement for (org, user, plan, order).
func Grant(ctx context.Context, org, user, plan, order string) (*Entitlement, bool, error) {
	return GrantWithPayment(ctx, org, user, plan, order, "", 0)
}

// GrantWithPayment creates or re-activates the entitlement for (org, user, plan, order)
// and records the settled processor payment ID and amount for full-refund revocation.
func GrantWithPayment(ctx context.Context, org, user, plan, order, payment string, amountCents int64) (*Entitlement, bool, error) {
	org = strings.TrimSpace(strings.ToLower(org))
	user = strings.TrimSpace(user)
	plan = strings.TrimSpace(plan)
	order = strings.TrimSpace(order)
	payment = strings.TrimSpace(payment)
	if org == "" || user == "" || plan == "" || order == "" {
		return nil, false, errors.New("entitlement: org, user, plan, order required")
	}
	key := planEntitlementKey(org, user, plan, order)
	d := db(ctx)
	existing := new(Entitlement)
	existing.Init(d)
	err := existing.Get(d.NewKey(existing.Kind(), key, 0, nil))
	if err != nil && !errors.Is(err, datastore.ErrNoSuchEntity) {
		return nil, false, err
	}
	if err == nil {
		changed := !existing.Active
		if payment != "" && existing.Payment == "" {
			existing.Payment = payment
			changed = true
		}
		if amountCents > 0 && existing.AmountCents == 0 {
			existing.AmountCents = amountCents
			changed = true
		}
		if !changed {
			return existing, false, nil
		}
		existing.Active = true
		existing.RevokedAt = ""
		if err := existing.Put(); err != nil {
			return nil, false, err
		}
		return existing, false, nil
	}

	e := new(Entitlement)
	e.Init(d)
	e.SetId(key)
	e.Org = org
	e.User = user
	e.Plan = plan
	e.Order = order
	e.Payment = payment
	e.AmountCents = amountCents
	e.Active = true
	if err := e.Put(); err != nil {
		return nil, false, err
	}
	return e, true, nil
}

// Revoke marks the entitlement(s) inactive for (org, user, order).
// Called only on COMPLETED full refund (refunded amount == order amount).
// Idempotent: already revoked returns the row unchanged.
func Revoke(ctx context.Context, org, user, order string) (*Entitlement, error) {
	org = strings.TrimSpace(strings.ToLower(org))
	user = strings.TrimSpace(user)
	order = strings.TrimSpace(order)
	if org == "" || user == "" || order == "" {
		return nil, errors.New("entitlement: org, user, order required")
	}
	d := db(ctx)
	rows, err := queryRows(d, d.Query("entitlement").Filter("Org=", org).Filter("User=", user).Filter("Order=", order))
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("entitlement: not found")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, e := range rows {
		if !e.Active {
			continue
		}
		e.Active = false
		e.RevokedAt = now
		if err := e.Put(); err != nil {
			return nil, err
		}
	}
	return rows[0], nil
}

// IsActive reports whether the user has an active entitlement for the plan.
func IsActive(ctx context.Context, org, user, plan string) (bool, error) {
	org = strings.TrimSpace(strings.ToLower(org))
	user = strings.TrimSpace(user)
	plan = strings.TrimSpace(plan)
	if org == "" || user == "" || plan == "" {
		return false, nil
	}
	d := db(ctx)
	rows, err := queryRows(d, d.Query("entitlement").Filter("Org=", org).Filter("User=", user).Filter("Plan=", plan).Filter("Active=", true))
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

// RevokeByOrder marks inactive all entitlements tied to an order.
// Used when a full refund completes: revoke everything that order granted.
func RevokeByOrder(ctx context.Context, order string) (int, error) {
	order = strings.TrimSpace(order)
	if order == "" {
		return 0, errors.New("entitlement: order required")
	}
	d := db(ctx)
	rows, err := queryRows(d, d.Query("entitlement").Filter("Order=", order).Filter("Active=", true))
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	count := 0
	for _, e := range rows {
		e.Active = false
		e.RevokedAt = now
		if err := e.Put(); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// FindByOrder returns all entitlements for an order (active or not).
func FindByOrder(ctx context.Context, order string) ([]*Entitlement, error) {
	order = strings.TrimSpace(order)
	if order == "" {
		return nil, errors.New("entitlement: order required")
	}
	d := db(ctx)
	return queryRows(d, d.Query("entitlement").Filter("Order=", order))
}

// FindByPayment returns all entitlements recorded for a processor payment ID.
func FindByPayment(ctx context.Context, payment string) ([]*Entitlement, error) {
	payment = strings.TrimSpace(payment)
	if payment == "" {
		return nil, errors.New("entitlement: payment required")
	}
	d := db(ctx)
	return queryRows(d, d.Query("entitlement").Filter("Payment=", payment))
}

// FindByUser returns all entitlements for a user in an org (active or not).
func FindByUser(ctx context.Context, org, user string) ([]*Entitlement, error) {
	org = strings.TrimSpace(strings.ToLower(org))
	user = strings.TrimSpace(user)
	if org == "" || user == "" {
		return nil, errors.New("entitlement: org, user required")
	}
	d := db(ctx)
	return queryRows(d, d.Query("entitlement").Filter("Org=", org).Filter("User=", user))
}

// ListActiveByUser returns only active entitlements for a user in an org.
func ListActiveByUser(ctx context.Context, org, user string) ([]*Entitlement, error) {
	org = strings.TrimSpace(strings.ToLower(org))
	user = strings.TrimSpace(user)
	if org == "" || user == "" {
		return nil, errors.New("entitlement: org, user required")
	}
	d := db(ctx)
	return queryRows(d, d.Query("entitlement").Filter("Org=", org).Filter("User=", user).Filter("Active=", true))
}

// HasFoundersEdition is a convenience: does this user hold the founders-edition grant?
func HasFoundersEdition(ctx context.Context, org, user string) (bool, error) {
	return IsActive(ctx, org, user, "founders-edition")
}
