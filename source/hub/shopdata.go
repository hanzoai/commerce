// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"slices"
	"strings"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/user"
)

// What a shop's privacy request may reach is what was synced from that shop:
// its own orders, and the customers it brought. An organization's own users and
// its other stores' records are never the shop's to name.

// syncedFrom marks a customer a store brought: no record of the organization's
// held them before.
const syncedFrom = "synced_from"

// brought reports that sourceId made u and that nothing else holds it: no sign
// in of its own, no other store.
func brought(sourceId string, u *user.User) bool {
	if by, _ := u.Metadata[syncedFrom].(string); by != sourceId || u.Subject != "" {
		return false
	}
	own := "source_" + sourceId + "_id"
	for k := range u.Metadata {
		if k != own && strings.HasPrefix(k, "source_") && strings.HasSuffix(k, "_id") {
			return false
		}
	}
	return true
}

// shopRecords are the orders of sourceId and the customers it holds that name
// the customer: by the store's customer id, by email, or by order id.
func shopRecords(db *datastore.Datastore, sourceId, customerId, email string, orderIds []string) ([]*order.Order, []*user.User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if guest, ok := strings.CutPrefix(customerId, "guest:"); ok {
		orderIds, customerId = append(orderIds, guest), ""
	}
	users := map[string]*user.User{}
	add := func(id string) {
		u := user.New(db)
		if u.GetById(id) == nil {
			users[u.Id()] = u
		}
	}
	if cid, ok := ResolveCanonicalID(db, sourceId, EntityCustomer, customerId); ok {
		add(cid)
		if u := users[cid]; u != nil && email == "" {
			email = strings.ToLower(u.Email)
		}
	}
	named := map[string]bool{}
	for _, ext := range orderIds {
		if cid, ok := ResolveCanonicalID(db, sourceId, EntityOrder, ext); ok {
			named[cid] = true
		}
	}
	rows := []*order.Order{}
	if _, err := db.Query("order").Filter("StoreId=", sourceId).GetAll(&rows); err != nil {
		return nil, nil, err
	}
	held := []*order.Order{}
	for _, r := range rows {
		o, err := loadOrder(db, r.Id_)
		if err != nil {
			return nil, nil, err
		}
		if email == "" && named[o.Id()] {
			email = strings.ToLower(o.Email)
		}
		held = append(held, o)
	}
	held = slices.DeleteFunc(held, func(o *order.Order) bool {
		return !named[o.Id()] && (email == "" || !strings.EqualFold(o.Email, email))
	})
	if email != "" {
		byEmail := []*user.User{}
		if _, err := db.Query("user").Filter("Email=", email).GetAll(&byEmail); err != nil {
			return nil, nil, err
		}
		for _, r := range byEmail {
			add(r.Id_)
		}
	}
	out := []*user.User{}
	for _, u := range users {
		// Theirs is one the store brought, or one the store's own id names.
		if _, linked := u.Metadata["source_"+sourceId+"_id"]; linked || brought(sourceId, u) {
			out = append(out, u)
		}
	}
	return held, out, nil
}

// PurgeBefore erases what sourceId held of its store before since and has not
// been written since: the data of an earlier connection, for a store that has
// come back.
func (e *Engine) PurgeBefore(ctx context.Context, orgId, sourceId string, since time.Time) error {
	db, err := OrgDB(ctx, orgId)
	if err != nil {
		return err
	}
	rows := []*order.Order{}
	if _, err := db.Query("order").Filter("StoreId=", sourceId).GetAll(&rows); err != nil {
		return err
	}
	for _, r := range rows {
		o, err := loadOrder(db, r.Id_)
		if err != nil {
			return err
		}
		if !o.UpdatedAt.Before(since) {
			continue
		}
		if err := eraseOrder(db, o); err != nil {
			return err
		}
		if err := o.Delete(); err != nil {
			return err
		}
	}
	users := []*user.User{}
	if _, err := db.Query("user").GetAll(&users); err != nil {
		return err
	}
	for _, r := range users {
		u := user.New(db)
		if u.GetById(r.Id_) != nil || !brought(sourceId, u) || !u.UpdatedAt.Before(since) {
			continue
		}
		if err := eraseUser(u); err != nil {
			return err
		}
	}
	return nil
}
