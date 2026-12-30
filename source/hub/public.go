// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"net"
	"net/url"
	"strings"
	"sync/atomic"
)

// The public base is where this deployment is reached from outside: every
// address a browser or a store is sent back to begins with it. It is named at
// boot by whoever serves commerce (the standalone server's HANZO_API_BASE_URL,
// or commerce.EmbedConfig.PublicURL from a host). There is no default here: a
// copy that names none sends nobody anywhere, least of all to another's.
var public atomic.Value

// SetPublicURL names the public base. An address that is not https, or http on
// this machine, names none.
func SetPublicURL(raw string) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	ok := err == nil && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
	if ok && u.Scheme != "https" {
		ip := net.ParseIP(u.Hostname())
		ok = u.Scheme == "http" && ip != nil && ip.IsLoopback()
	}
	if !ok {
		public.Store("")
		return
	}
	public.Store(u.String())
}

// PublicURL is the public base, "" when none was named.
func PublicURL() string {
	s, _ := public.Load().(string)
	return s
}
