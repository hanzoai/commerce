// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
)

// pixelKeys is the host's side of hub.PixelKeys: a key per shop, refused once
// revoked.
type pixelKeys struct {
	mu   sync.Mutex
	live map[string]string // org/shop -> key
	made int
	// down makes every call fail.
	down bool
}

func newPixelKeys() *pixelKeys { return &pixelKeys{live: map[string]string{}} }

func (k *pixelKeys) Issue(_ context.Context, org, shop string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.down {
		return "", errors.New("keys are down")
	}
	if k.live[org+"/"+shop] == "" {
		k.made++
		k.live[org+"/"+shop] = "pk-test" + strconv.Itoa(k.made)
	}
	return k.live[org+"/"+shop], nil
}

func (k *pixelKeys) Revoke(_ context.Context, org, shop string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.down {
		return errors.New("keys are down")
	}
	delete(k.live, org+"/"+shop)
	return nil
}

// accepts reports whether the event stream would record what key writes.
func (k *pixelKeys) accepts(key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, held := range k.live {
		if held == key {
			return true
		}
	}
	return false
}
