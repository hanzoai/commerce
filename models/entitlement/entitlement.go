package entitlement

import (
	"context"
	"errors"
	"fmt"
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
// Keyed on (org, user, order) so the same order can never grant twice.
// A one-time plan like founders-edition produces ONE entitlement row.
type Entitlement struct {
	mixin.Model[Entitlement]

	Org       string `json:"org"`        // org slug
	User      string `json:"user"`       // user IAM sub (Hanzo ID)
	Plan      string `json:"plan"`       // plan slug, e.g. "founders-edition"
	Order     string `json:"order"`      // Square order id (server-side source of truth)
	Active    bool   `json:"active"`     // true = grant in effect
	RevokedAt string `json:"revokedAt"`  // RFC3339 when revoked (full refund)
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

// EntitlementKey returns the idempotency key: (org, user, order).
func EntitlementKey(org, user, order string) string {
	return strings.Join([]string{org, user, order}, ":")
}

// Grant creates or re-activates the entitlement for (org, user, order, plan).
// Idempotent: if a row already exists with the same key, it is set Active=true.
// Returns the entitlement row and whether it was newly created.
func Grant(ctx context.Context, org, user, plan, order string) (*Entitlement, bool, error) {
	org = strings.TrimSpace(strings.ToLower(org))
	user = strings.TrimSpace(user)
	plan = strings.TrimSpace(plan)
	order = strings.TrimSpace(order)
	if org == "" || user == "" || plan == "" || order == "" {
		return nil, false, errors.New("entitlement: org, user, plan, order required")
	}
	key := EntitlementKey(org, user, order)
	d := db(ctx)
	e := Entitlement{Org: org, User: user, Plan: plan, Order: order}
	e.Init(d)
	e.SetId(key)

	// Try to load existing by key
	found, err := e.Get()
	if err != nil {
		return nil, false, err
	}
	if found {
		if e.Active {
			return &e, false, nil // already active
		}
		// Reactivate
		e.Active = true
		e.RevokedAt = ""
		if err := e.Update(); err != nil {
			return nil, false, err
		}
		return &e, false, nil
	}

	e.Active = true
	if err := e.Create(); err != nil {
		return nil, false, err
	}
	return &e, true, nil
}

// Revoke marks the entitlement inactive for (org, user, order).
// Called only on COMPLETED full refund (refunded amount == order amount).
// Idempotent: already revoked returns the row unchanged.
func Revoke(ctx context.Context, org, user, order string) (*Entitlement, error) {
	org = strings.TrimSpace(strings.ToLower(org))
	user = strings.TrimSpace(user)
	order = strings.TrimSpace(order)
	if org == "" || user == "" || order == "" {
		return nil, errors.New("entitlement: org, user, order required")
	}
	key := EntitlementKey(org, user, order)
	d := db(ctx)
	e := Entitlement{}
	e.Init(d)
	e.SetId(key)

	found, err := e.Get()
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("entitlement: not found")
	}
	if !e.Active {
		return &e, nil // already revoked
	}
	e.Active = false
	e.RevokedAt = time.Now().UTC().Format(time.RFC3339)
	if err := e.Update(); err != nil {
		return nil, err
	}
	return &e, nil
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
	rows := make([]*Entitlement, 0)
	if _, err := d.Query("entitlement").Filter("Org=", org).Filter("User=", user).Filter("Plan=", plan).Filter("Active=", true).GetAll(&rows); err != nil {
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
	rows := make([]*Entitlement, 0)
	if _, err := d.Query("entitlement").Filter("Order=", order).Filter("Active=", true).GetAll(&rows); err != nil {
		return 0, err
	}
	count := 0
	for _, e := range rows {
		e.Active = false
		e.RevokedAt = time.Now().UTC().Format(time.RFC3339)
		if err := e.Update(); err != nil {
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
	rows := make([]*Entitlement, 0)
	if _, err := d.Query("entitlement").Filter("Order=", order).GetAll(&rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// FindByUser returns all entitlements for a user in an org (active or not).
func FindByUser(ctx context.Context, org, user string) ([]*Entitlement, error) {
	org = strings.TrimSpace(strings.ToLower(org))
	user = strings.TrimSpace(user)
	if org == "" || user == "" {
		return nil, errors.New("entitlement: org, user required")
	}
	d := db(ctx)
	rows := make([]*Entitlement, 0)
	if _, err := d.Query("entitlement").Filter("Org=", org).Filter("User=", user).GetAll(&rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// ListActiveByUser returns only active entitlements for a user in an org.
func ListActiveByUser(ctx context.Context, org, user string) ([]*Entitlement, error) {
	org = strings.TrimSpace(strings.ToLower(org))
	user = strings.TrimSpace(user)
	if org == "" || user == "" {
		return nil, errors.New("entitlement: org, user required")
	}
	d := db(ctx)
	rows := make([]*Entitlement, 0)
	if _, err := d.Query("entitlement").Filter("Org=", org).Filter("User=", user).Filter("Active=", true).GetAll(&rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// HasFoundersEdition is a convenience: does this user hold the founders-edition grant?
func HasFoundersEdition(ctx context.Context, org, user string) (bool, error) {
	return IsActive(ctx, org, user, "founders-edition")
}
