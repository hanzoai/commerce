// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopifytest

import (
	"net/http"
	"net/url"
	"sync"
)

// Network answers each shop's own address with the double serving it, so a test
// sees exactly the addresses production would call. Any other address is
// reached as it is, and every one asked for is recorded.
type Network struct {
	// Shops maps a shop's domain to the URL its double listens on.
	Shops map[string]string

	mu    sync.Mutex
	hosts []string
}

// Client is an http.Client over n.
func (n *Network) Client() *http.Client { return &http.Client{Transport: n} }

// Hosts are the hosts that have been called, in order.
func (n *Network) Hosts() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.hosts...)
}

// RoundTrip sends r to the double of its shop, keeping the name it asked for.
func (n *Network) RoundTrip(r *http.Request) (*http.Response, error) {
	n.mu.Lock()
	n.hosts = append(n.hosts, r.URL.Host)
	n.mu.Unlock()
	to, ok := n.Shops[r.URL.Host]
	if !ok {
		return http.DefaultTransport.RoundTrip(r)
	}
	at, err := url.Parse(to)
	if err != nil {
		return nil, err
	}
	sent := r.Clone(r.Context())
	sent.Host = r.URL.Host
	sent.URL.Scheme, sent.URL.Host = at.Scheme, at.Host
	return http.DefaultTransport.RoundTrip(sent)
}
