// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopifytest

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"hanzo.ai/commerce/source/hub"
)

// Stores serves several shops on one address, as Shopify does: each is its own
// Shop, reached under /<shop>.myshopify.com/, and shares nothing with another.
type Stores struct {
	// Load makes the double of a shop first asked for. It is given only a
	// valid *.myshopify.com name.
	Load func(shop string) (*Shop, error)
	// Modified is when a shop's data last changed; nil never reads it again.
	Modified func(shop string) (time.Time, error)

	mu     sync.Mutex
	shops  map[string]*Shop
	loaded map[string]time.Time
}

func (m *Stores) shop(name string) (*Shop, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var at time.Time
	if m.Modified != nil {
		at, _ = m.Modified(name)
	}
	held := m.shops[name]
	if held != nil && !at.After(m.loaded[name]) {
		return held, nil
	}
	s, err := m.Load(name)
	if err != nil {
		if held != nil {
			return held, nil // half written: read again on the next request
		}
		return nil, err
	}
	if m.shops == nil {
		m.shops, m.loaded = map[string]*Shop{}, map[string]time.Time{}
	}
	m.loaded[name] = at
	if held != nil {
		held.adopt(s)
		return held, nil
	}
	s.At = "/" + name
	m.shops[name] = s
	return s, nil
}

// adopt takes what n was made from and keeps what happened to s: its carts,
// orders and subscriptions.
func (s *Shop) adopt(n *Shop) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data, s.Secret, s.ClientSecret = n.data, n.Secret, n.ClientSecret
	s.Webhook, s.Return, s.App, s.ClientID = n.Webhook, n.Return, n.App, n.ClientID
}

func (m *Stores) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if !hub.IsShopifyShop(name) {
		http.NotFound(w, r)
		return
	}
	s, err := m.shop(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	in := r.Clone(r.Context())
	in.URL = &url.URL{Path: "/" + rest, RawQuery: r.URL.RawQuery}
	s.ServeHTTP(w, in)
}
