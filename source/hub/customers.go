// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"errors"
	"slices"
	"strings"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/types"
)

// A customer record carries a link for each store that holds that customer
// (source_<id>_id) and, when a store brought the record, synced_from. A store's
// request removes its link; a record a store brought goes with its last one.
// One the organization already had, or that somebody signs in with, stays.

const (
	syncedFrom = "synced_from"
	// someStore is a record a store brought that commerce can no longer name.
	someStore = "?"
)

func linkKey(sourceId string) string { return "source_" + sourceId + "_id" }

// links are the stores that hold u.
func links(u *user.User) []string {
	out := []string{}
	for k := range u.Metadata {
		if id, ok := strings.CutPrefix(k, "source_"); ok && strings.HasSuffix(id, "_id") {
			out = append(out, strings.TrimSuffix(id, "_id"))
		}
	}
	slices.Sort(out)
	return out
}

// theirOwn reports that u is somebody's account, which no store's request ends.
func theirOwn(u *user.User) bool { return u.Subject != "" || len(u.PasswordHash) > 0 }

func brought(u *user.User) bool {
	by, _ := u.Metadata[syncedFrom].(string)
	return by != "" && !theirOwn(u)
}

// holds reports that sourceId's store may name u.
func holds(sourceId string, u *user.User) bool {
	_, linked := u.Metadata[linkKey(sourceId)]
	return linked || u.Metadata[syncedFrom] == someStore && len(links(u)) == 0
}

// release takes sourceId's link from u, and erases a record a store brought
// once no store holds it.
func release(db *datastore.Datastore, sourceId string, u *user.User) (erased bool, err error) {
	external, _ := u.Metadata[linkKey(sourceId)].(string)
	delete(u.Metadata, linkKey(sourceId))
	if external != "" {
		m := NewSyncExternalMap(db)
		id := extMapStorageID(sourceId, EntityCustomer, external)
		if m.Get(db.NewKey(m.Kind(), id, 0, nil)) == nil {
			if err := m.Delete(); err != nil {
				return false, err
			}
		}
	}
	if brought(u) && len(links(u)) == 0 {
		return true, eraseUser(u)
	}
	return false, u.Put()
}

// errMarking is the organization's older records still being marked.
var errMarking = errors.New("source: older customer records are being marked; try again")

// ensureMarked marks, once for an organization, the customers copied before
// commerce recorded what a store brought: from the store's link, else from
// that store's order under their address, else from what only a sync writes.
// Anything unmarked afterwards is the organization's own.
func ensureMarked(ctx context.Context, orgId string, db *datastore.Datastore) error {
	guard, done, err := idempotencykey.Begin(SystemDB(ctx), "source-customer-marks", orgId)
	if err != nil {
		return err
	}
	if done {
		if guard.Status != idempotencykey.StatusCompleted {
			return errMarking
		}
		return nil
	}
	if err := mark(ctx, orgId, db); err != nil {
		_ = guard.Delete()
		return err
	}
	return idempotencykey.Complete(guard, "ok")
}

func mark(ctx context.Context, orgId string, db *datastore.Datastore) error {
	sources, err := ListSources(ctx, orgId)
	if err != nil {
		return err
	}
	store := map[string]bool{}
	for _, s := range sources {
		store[s.SourceId] = true
	}
	rows := []*user.User{}
	if _, err := db.Query("user").GetAll(&rows); err != nil {
		return err
	}
	for _, row := range rows {
		u := user.New(db)
		if u.GetById(row.Id_) != nil || theirOwn(u) || u.Email == "" && len(links(u)) == 0 {
			continue
		}
		if by, _ := u.Metadata[syncedFrom].(string); by != "" {
			continue
		}
		orders := []*order.Order{}
		if u.Email != "" {
			if _, err := db.Query("order").Filter("Email=", u.Email).GetAll(&orders); err != nil {
				return err
			}
		}
		// Somebody who also bought outside any store is the organization's own.
		if slices.ContainsFunc(orders, func(o *order.Order) bool { return !store[o.StoreId] }) {
			continue
		}
		by := ""
		_, consent := u.Metadata["marketing_consent"]
		_, consented := u.Metadata["consent_updated_at"]
		switch held := links(u); {
		case len(held) > 0:
			by = held[0]
		case len(orders) > 0:
			by = orders[0].StoreId
		case consent || consented:
			by = someStore
		default:
			continue
		}
		if u.Metadata == nil {
			u.Metadata = types.Map{}
		}
		u.Metadata[syncedFrom] = by
		for _, o := range orders {
			if _, ok := u.Metadata[linkKey(o.StoreId)]; !ok {
				u.Metadata[linkKey(o.StoreId)] = ""
			}
		}
		if err := u.Put(); err != nil {
			return err
		}
	}
	return nil
}
