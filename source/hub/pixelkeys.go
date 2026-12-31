// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync/atomic"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/mixin"
)

// PixelKeys issues the key a shop's web pixel writes events with, and takes it
// back. The host owns the event stream, so it alone can do either
// (commerce.EmbedConfig.PixelKeys). Both calls are idempotent.
type PixelKeys interface {
	// Issue answers the shop's live key, making one when it has none.
	Issue(ctx context.Context, org, shop string) (string, error)
	// Revoke ends the shop's key: the host records no event sent with it from
	// then on, and a later Issue answers another. No key is not an error.
	Revoke(ctx context.Context, org, shop string) error
}

// ErrNoPixelKeys is a server whose host issues no pixel keys.
var ErrNoPixelKeys = errors.New("source: this server cannot issue or revoke a pixel key")

var pixelKeys atomic.Pointer[PixelKeys]

// SetPixelKeys installs the host's issuer; nil clears it.
func SetPixelKeys(k PixelKeys) {
	if k == nil {
		pixelKeys.Store(nil)
		return
	}
	pixelKeys.Store(&k)
}

// Keys is the host's issuer, nil when it has none.
func Keys() PixelKeys {
	if k := pixelKeys.Load(); k != nil {
		return *k
	}
	return nil
}

// PixelRevoke is a shop's key still to be revoked. It is kept by organization
// and shop in the system store, so it outlives the connection it came from:
// another organization taking the shop on does not leave the key valid.
type PixelRevoke struct {
	mixin.Model[PixelRevoke]

	OrgId string `json:"orgId"`
	Shop  string `json:"shop"`
}

func (r *PixelRevoke) Load(ps []datastore.Property) error  { return datastore.LoadStruct(r, ps) }
func (r *PixelRevoke) Save() ([]datastore.Property, error) { return datastore.SaveStruct(r) }

// pixelRevoke is the record of (org, shop) and whether it is there.
func pixelRevoke(ctx context.Context, org, shop string) (*PixelRevoke, bool, error) {
	db := SystemDB(ctx)
	r := new(PixelRevoke)
	r.Init(db)
	r.UseStringKey = true
	sum := sha256.Sum256([]byte(org + "\x00" + shop))
	id := "spr_" + hex.EncodeToString(sum[:16])
	key := db.NewKey(r.Kind(), id, 0, nil)
	err := r.Get(key)
	r.SetId(id)
	if kerr := r.SetKey(key); kerr != nil {
		return r, false, kerr
	}
	switch {
	case errors.Is(err, datastore.ErrNoSuchEntity):
		return r, false, nil
	case err != nil:
		return r, false, err
	}
	return r, true, nil
}

// PixelKeyDue reports a key of (org, shop) still to be revoked.
func PixelKeyDue(ctx context.Context, org, shop string) (bool, error) {
	_, due, err := pixelRevoke(ctx, org, shop)
	return due, err
}

// EndPixelKey revokes the key of (org, shop). One that cannot be revoked now is
// kept to be revoked, and due says so: turning a pixel off never waits on the
// host. issued says a key is known to have been made, which matters when the
// host has no issuer. An error means the key is neither revoked nor kept.
func EndPixelKey(ctx context.Context, org, shop string, issued bool) (due bool, err error) {
	r, kept, err := pixelRevoke(ctx, org, shop)
	if err != nil {
		return true, err
	}
	keys := Keys()
	if keys != nil {
		revokeErr := keys.Revoke(ctx, org, shop)
		if revokeErr == nil {
			if kept {
				return false, r.Delete()
			}
			return false, nil
		}
		log.Warn("source %s: revoking the pixel key of %s: %v", org, shop, revokeErr, ctx)
	} else if !issued {
		return kept, nil
	}
	if kept {
		return true, nil
	}
	r.OrgId, r.Shop = org, shop
	return true, r.Put()
}

// revokeDue revokes every key kept to be revoked.
func revokeDue(ctx context.Context) {
	rows := []*PixelRevoke{}
	if _, err := SystemDB(ctx).Query("source-pixel-revoke").GetAll(&rows); err != nil {
		log.Warn("source sweep: pixel keys: %v", err, ctx)
		return
	}
	for _, r := range rows {
		if _, err := EndPixelKey(ctx, r.OrgId, r.Shop, false); err != nil {
			log.Warn("source %s: revoking the pixel key of %s: %v", r.OrgId, r.Shop, err, ctx)
		}
	}
}
