// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package ucp

import (
	"context"
	"errors"
)

// Caller is who a request acts for, as the host decides it. The host derives it
// from its own authentication, never from a request header taken on trust.
type Caller struct {
	// Org is the merchant organization that sells.
	Org string
	// Subject is the buyer the checkout is for.
	Subject string
	// Host is the brand host the request addressed, for a backend that prices
	// by brand.
	Host string
	// Customer is the authenticated customer the request is made for: a principal
	// the host's identity boundary validated. Empty is a guest. Only the retail
	// backend reads it; it is never the merchant organization (Org).
	Customer string
	// Platform is the profile URL of the platform whose request signature
	// verified, set by the server and never by Identify. It is empty when the
	// request was not signed, in which case nothing has authenticated the
	// platform and the UCP-Agent header is only a claim.
	Platform string
}

// key scopes idempotency and ownership to one buyer of one merchant through one
// verified platform: a key is unique per client (signatures, "Replay Protection").
func (c Caller) key() string {
	k := c.Org + "\x00" + c.Subject + "\x00" + c.Platform
	if c.Customer != "" {
		k += "\x00" + c.Customer
	}
	return k
}

// Sentinel errors a Backend or Identify function returns.
var (
	// ErrNotFound means the resource does not exist or is not the caller's.
	ErrNotFound = errors.New("not found")
	// ErrUnauthorized means the caller is not authenticated (HTTP 401).
	ErrUnauthorized = errors.New("unauthorized")
	// ErrForbidden means the caller is authenticated but may not do this (HTTP 403).
	ErrForbidden = errors.New("forbidden")
)

// Refusal is a business outcome that stops an operation. It is answered with
// HTTP 200: with Current set, the response is that checkout carrying Messages;
// without it, the response is an error response with status "error"
// (shopping/checkout, "Error Handling").
type Refusal struct {
	Messages    []Message
	ContinueURL string
	Current     *Checkout
}

func (r *Refusal) Error() string {
	if len(r.Messages) > 0 {
		return r.Messages[0].Code + ": " + r.Messages[0].Content
	}
	return "refused"
}

// Unavailable means the backend cannot serve the request now (HTTP 503).
type Unavailable struct {
	// RetryAfter is the seconds after which to retry, 0 for none.
	RetryAfter int
}

func (u *Unavailable) Error() string { return "temporarily unavailable" }

// Backend is what the Checkout capability needs from the merchant. It returns a
// checkout resource without the ucp envelope, which the server adds; the
// resource must satisfy Checkout.Check once it has one.
//
// A backend enforces the checkout lifecycle atomically: the server reads the
// checkout before an update, completion or cancellation to answer the cases
// the specification fixes, but only the backend can make the change safe against
// a concurrent one.
type Backend interface {
	// Create opens a checkout for the items of the request.
	Create(ctx context.Context, who Caller, in *CreateRequest) (*Checkout, error)
	// Read returns a checkout; ErrNotFound when it is not the caller's.
	Read(ctx context.Context, who Caller, id string) (*Checkout, error)
	// Update replaces the state of a checkout that is not completed or canceled.
	Update(ctx context.Context, who Caller, id string, in *UpdateRequest) (*Checkout, error)
	// Complete places the order. key is the request's Idempotency-Key, which
	// binds the payment to this checkout so completing twice is one purchase.
	Complete(ctx context.Context, who Caller, id, key string, in *CompleteRequest) (*Checkout, error)
	// Cancel cancels a checkout that is not completed or canceled.
	Cancel(ctx context.Context, who Caller, id string) (*Checkout, error)
}

type quietKey struct{}
type hostKey struct{}

// WithHost returns ctx carrying the host a request addressed. The server sets it on
// every request from Config.Host (the request's own Host by default); a backend that
// sells for the store at that host (Retail) reads it with HostOf and never reads a
// header a caller wrote.
func WithHost(ctx context.Context, host string) context.Context {
	return context.WithValue(ctx, hostKey{}, host)
}

// HostOf is the host a request addressed, as the server stated it, "" when none.
func HostOf(ctx context.Context) string { h, _ := ctx.Value(hostKey{}).(string); return h }

// ErrUnknownSeller means no store is served at the host the request addressed (HTTP
// 404). It is never answered with a default store.
var ErrUnknownSeller = errors.New("no store is served at this host")

// quiet marks a Backend.Read as the server's own state check, made before an update,
// a completion or a cancellation. Its answer is not shown to the platform, so a
// backend that remembers what a buyer was shown (Retail) must not record it.
func quiet(ctx context.Context) context.Context { return context.WithValue(ctx, quietKey{}, true) }

// IsQuiet reports whether ctx marks a read the platform will not see.
func IsQuiet(ctx context.Context) bool { v, _ := ctx.Value(quietKey{}).(bool); return v }

// Resumes is implemented by a Backend that finishes a completion that is under way
// when the same one is sent again (Retail): a checkout that reads
// complete_in_progress is then handed to Complete, which answers the retry or refuses
// a different one, instead of being answered in_progress for ever.
type Resumes interface{ ResumesCompletion() }

// HandlerGate is implemented by a Backend that can take payment only for some of its
// callers (Retail: a seller whose processor the retail core does not sell through).
// When OffersPayment is false the server advertises no payment handler in the
// checkout's ucp envelope and refuses a payment instrument as unsupported.
type HandlerGate interface {
	OffersPayment(ctx context.Context, who Caller) bool
}

// HostScoped is implemented by a Backend whose answers depend on the host a request
// addressed (Retail: each host is a different store). The server then keeps its
// idempotency records per host, so one key and body sent to two stores are two
// requests. A Backend that is not HostScoped is scoped as it always was.
type HostScoped interface{ ScopedByHost() }

// HostGate is implemented by a Backend that can say, for a host, whether it takes
// payment at all there. The business profile served at that host (/.well-known/ucp)
// then lists no payment handler a seller cannot take.
type HostGate interface {
	OffersAtHost(ctx context.Context) bool
}

// Orders is implemented by a backend that serves the Order capability.
type Orders interface {
	// Order returns the current-state snapshot of an order the caller may see;
	// ErrNotFound when there is none.
	Order(ctx context.Context, who Caller, id string) (*Order, error)
}
