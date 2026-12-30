// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"slices"
	"strings"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/collection"
	"hanzo.ai/commerce/models/coupon"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/types"
)

// What Shopify's privacy topics ask for. Personal data is overwritten before a
// record is deleted: a deletion that only marks would keep it.

// EraseCustomer removes one customer's personal data from the org: the
// customer record, their orders (by id, by email, and any the store lists),
// those orders' carts, and queued writes that name them.
func (e *Engine) EraseCustomer(ctx context.Context, orgId, sourceId, idOrGuest, email string, orderIds ...string) (int, error) {
	db, err := OrgDB(ctx, orgId)
	if err != nil {
		return 0, err
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if guest, ok := strings.CutPrefix(idOrGuest, "guest:"); ok {
		orderIds, idOrGuest = append(orderIds, guest), ""
	}
	users := []*user.User{}
	if cid, ok := ResolveCanonicalID(db, sourceId, EntityCustomer, idOrGuest); ok {
		u := user.New(db)
		if u.GetById(cid) == nil {
			users = append(users, u)
			if email == "" {
				email = strings.ToLower(u.Email)
			}
		}
	}
	orders := map[string]*order.Order{}
	for _, ext := range orderIds {
		if cid, ok := ResolveCanonicalID(db, sourceId, EntityOrder, ext); ok {
			if o, err := loadOrder(db, cid); err == nil {
				orders[o.Id()] = o
				if email == "" {
					email = strings.ToLower(o.Email)
				}
			}
		}
	}
	if email != "" {
		byEmail := []*user.User{}
		_, _ = db.Query("user").Filter("Email=", email).GetAll(&byEmail)
		for _, r := range byEmail {
			u := user.New(db)
			if u.GetById(r.Id_) == nil {
				users = append(users, u)
			}
		}
		found := []*order.Order{}
		_, _ = db.Query("order").Filter("Email=", email).GetAll(&found)
		for _, r := range found {
			if o, err := loadOrder(db, r.Id_); err == nil {
				orders[o.Id()] = o
			}
		}
	}
	erased := 0
	for _, o := range orders {
		if err := eraseOrder(db, o); err != nil {
			return erased, err
		}
		erased++
	}
	seen := map[string]bool{}
	for _, u := range users {
		if seen[u.Id()] {
			continue
		}
		seen[u.Id()] = true
		if err := eraseUser(u); err != nil {
			return erased, err
		}
		erased++
	}
	if email != "" {
		jobs := []*OutboundJob{}
		_, _ = db.Query("source-outbound-job").GetAll(&jobs)
		for _, j := range jobs {
			if strings.Contains(strings.ToLower(j.Payload), email) {
				j.Init(db)
				j.UseStringKey = true
				j.SetId(j.JobId)
				j.Payload = ""
				if err := j.Put(); err != nil {
					return erased, err
				}
			}
		}
	}
	return erased, nil
}

func eraseUser(u *user.User) error {
	u.Email, u.FirstName, u.LastName, u.Phone, u.Company, u.Username, u.PaypalEmail, u.Subject = "", "", "", "", "", "", "", ""
	u.BillingAddress, u.ShippingAddress = types.Address{}, types.Address{}
	u.Metadata = types.Map{"erased": true}
	if err := u.Put(); err != nil {
		return err
	}
	return u.Delete()
}

// eraseOrder keeps what was sold and for how much, and nothing about who.
func eraseOrder(db *datastore.Datastore, o *order.Order) error {
	o.Email, o.Company, o.UserId = "", "", ""
	o.BillingAddress, o.ShippingAddress = types.Address{}, types.Address{}
	if o.Metadata == nil {
		o.Metadata = types.Map{}
	}
	for _, k := range []string{"marketing_consent", "consent_updated_at", "guest_key", orderShipFirst, orderShipLast} {
		delete(o.Metadata, k)
	}
	o.Metadata["erased"] = true
	if o.CartId != "" {
		car := cart.New(db)
		if car.Get(db.NewKey(car.Kind(), o.CartId, 0, nil)) == nil {
			car.Email, car.UserId, car.GiftEmail, car.GiftMessage, car.Company = "", "", "", "", ""
			car.BillingAddress, car.ShippingAddress = types.Address{}, types.Address{}
			car.Metadata = types.Map{}
			if err := car.Update(); err != nil {
				return err
			}
		}
		h, err := GetHandoff(db, o.StoreId, o.CartId)
		if err != nil {
			return err
		}
		if h != nil {
			h.Shopper = ""
			if err := h.Put(); err != nil {
				return err
			}
		}
	}
	return o.Put()
}

// PurgeSource removes everything commerce mirrored from one store: its orders
// and their carts, its customers, and the products, collections and discounts
// no other store of the org also holds.
func (e *Engine) PurgeSource(ctx context.Context, orgId, sourceId string) error {
	db, err := OrgDB(ctx, orgId)
	if err != nil {
		return err
	}
	maps := []*SyncExternalMap{}
	if _, err := db.Query("source-external-map").GetAll(&maps); err != nil {
		return err
	}
	shared := map[string]bool{}
	for _, m := range maps {
		if m.SourceId != sourceId {
			shared[m.EntityKind+"/"+m.CanonicalId] = true
		}
	}
	orders := []*order.Order{}
	_, _ = db.Query("order").Filter("StoreId=", sourceId).GetAll(&orders)
	for _, r := range orders {
		o, err := loadOrder(db, r.Id_)
		if err != nil {
			return err
		}
		if err := eraseOrder(db, o); err != nil {
			return err
		}
		if err := o.Delete(); err != nil {
			return err
		}
	}
	for _, m := range maps {
		if m.SourceId != sourceId || shared[m.EntityKind+"/"+m.CanonicalId] {
			continue
		}
		if err := purge(db, m.EntityKind, m.CanonicalId); err != nil {
			return err
		}
	}
	// The sync records of this store, and everything queued for it.
	for _, kind := range []string{"source-external-map", "source-sync-ledger", "source-outbound-job", "source-handoff"} {
		if err := deleteBySource(db, kind, sourceId); err != nil {
			return err
		}
	}
	return Update(ctx, orgId, sourceId, func(s *StoreSource) {
		s.ImportStage, s.ImportBulkId, s.ImportOffset, s.PixelKey, s.WebhookURL, s.LastError = "", "", 0, "", "", ""
		s.ImportedOrders, s.ImportedCustomers = 0, 0
	})
}

func purge(db *datastore.Datastore, kind, id string) error {
	switch kind {
	case EntityCustomer:
		u := user.New(db)
		if u.GetById(id) == nil {
			return eraseUser(u)
		}
	case EntityProduct:
		p := product.New(db)
		if p.GetById(id) == nil {
			return p.Delete()
		}
	case EntityVariant:
		v := variant.New(db)
		if v.GetById(id) == nil {
			return v.Delete()
		}
	case EntityCollection:
		c := collection.New(db)
		if c.GetById(id) == nil {
			return c.Delete()
		}
	case EntityCoupon:
		c := coupon.New(db)
		if c.GetById(id) == nil {
			return c.Delete()
		}
	}
	return nil
}

// deleteBySource drops this store's rows of a sync record kind.
func deleteBySource(db *datastore.Datastore, kind, sourceId string) error {
	switch kind {
	case "source-external-map":
		return drop(db, kind, sourceId, NewSyncExternalMap, func(m *SyncExternalMap) (string, string) {
			return m.SourceId, extMapStorageID(m.SourceId, m.EntityKind, m.ExternalId)
		})
	case "source-sync-ledger":
		return drop(db, kind, sourceId, NewSyncLedger, func(l *SyncLedger) (string, string) {
			return l.SourceId, ledgerStorageID(l.SourceId, l.EntityKind, l.CanonicalId)
		})
	case "source-outbound-job":
		return drop(db, kind, sourceId, NewOutboundJob, func(j *OutboundJob) (string, string) { return j.SourceId, j.JobId })
	default:
		return drop(db, kind, sourceId, newHandoff, func(h *Handoff) (string, string) { return h.SourceId, handoffID(h.SourceId, h.CartId) })
	}
}

type record[T any] interface {
	*T
	Kind() string
	Get(datastore.Key) error
	Delete() error
}

func drop[T any, P record[T]](db *datastore.Datastore, kind, sourceId string, fresh func(*datastore.Datastore) P, of func(P) (string, string)) error {
	rows := []P{}
	if _, err := db.Query(kind).GetAll(&rows); err != nil {
		return err
	}
	var ids []string
	for _, r := range rows {
		if source, id := of(r); source == sourceId {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		r := fresh(db)
		if err := r.Get(db.NewKey(r.Kind(), id, 0, nil)); err != nil {
			return err
		}
		if err := r.Delete(); err != nil {
			return err
		}
	}
	return nil
}
