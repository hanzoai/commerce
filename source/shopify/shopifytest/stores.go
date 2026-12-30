// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopifytest

import (
	"net/http"
	"net/url"
	"strings"
	"sync"

	"hanzo.ai/commerce/source/hub"
)

// Stores serves several shops on one address, as Shopify does: each is its own
// Shop, reached under /<shop>.myshopify.com/, and shares nothing with another.
type Stores struct {
	// Load makes the double of a shop first asked for. It is given only a
	// valid *.myshopify.com name.
	Load func(shop string) (*Shop, error)

	mu    sync.Mutex
	shops map[string]*Shop
}

func (m *Stores) shop(name string) (*Shop, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.shops[name]; s != nil {
		return s, nil
	}
	s, err := m.Load(name)
	if err != nil {
		return nil, err
	}
	s.At = "/" + name
	if m.shops == nil {
		m.shops = map[string]*Shop{}
	}
	m.shops[name] = s
	return s, nil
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
