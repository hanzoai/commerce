// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"errors"
	"sync/atomic"

	"hanzo.ai/commerce/log"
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

// EndPixelKey revokes the key of src's shop, and answers whether that is still
// to be done. Turning a pixel off never waits on it.
func EndPixelKey(ctx context.Context, src *StoreSource) (due bool) {
	keys := Keys()
	if keys == nil {
		return src.PixelKey != "" || src.PixelRevokeDue
	}
	if err := keys.Revoke(ctx, src.OrgId, src.Shop); err != nil {
		log.Warn("source %s/%s: revoking the pixel key: %v", src.OrgId, src.SourceId, err, ctx)
		return true
	}
	return false
}

// revokeDue revokes a key left to be revoked.
func revokeDue(ctx context.Context, orgId, sourceId string) {
	src, err := GetSource(ctx, orgId, sourceId)
	if err != nil || !src.PixelRevokeDue || EndPixelKey(ctx, src) {
		return
	}
	if err := Update(ctx, orgId, sourceId, func(s *StoreSource) { s.PixelRevokeDue = false }); err != nil {
		log.Warn("source %s/%s: recording the revoked key: %v", orgId, sourceId, err, ctx)
	}
}
