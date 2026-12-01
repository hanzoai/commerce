// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package seller is the contract between the retail bindings of UCP and ACP and the
// host that mounts them, about which store sells at a host.
//
// Commerce does NOT decide that. A host name is a claim, and the claim must be proven:
// an organization's own list of websites is data any of its admins can write, so a map
// built from it would let any organization sell as, or lock out, another store. The
// host that mounts the bindings supplies a Resolver that answers from claims it has
// verified (the cloud platform's domains, proven by a DNS TXT challenge and keyed by
// the host, unique across the platform). The bindings canonicalize the host (Canonical)
// and pass it, and nothing else, to the Resolver. With no Resolver they refuse every
// request, 404: there is no default store.
package seller

import (
	"context"
	"errors"

	"github.com/hanzoai/commerce/checkout"
	"github.com/hanzoai/commerce/models/organization"
)

// ErrUnknownHost is what a Resolver returns for a host no verified claim names, or one
// it will not answer for (for example a host claimed twice). The bindings answer 404.
var ErrUnknownHost = errors.New("seller: no store is served at this host")

// Resolver returns the store that sells at host. host is canonical (Canonical).
//
// A Resolver MUST resolve only DNS-verified, globally unique host claims: a host proven
// by its owner (a TXT challenge) and held by exactly one store. It must never read a
// host from data a store's own admins can write unverified (an organization's Websites),
// and must never default. An unknown or disputed host is ErrUnknownHost.
type Resolver func(ctx context.Context, host string) (*organization.Organization, error)

// Canonical is the canonical form of a request's host: lower case, port dropped, "" for
// a host with whitespace or control bytes. It is the one spelling a Resolver is asked
// about, and the one a mandate's merchant must equal.
func Canonical(host string) string { return checkout.CanonicalHost(host) }
