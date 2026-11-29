// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package ucp is the business side of the Universal Commerce Protocol
// (Universal-Commerce-Protocol/ucp, Apache-2.0, release Version, checked against
// commit c20aa35c2c91): the profile at /.well-known/ucp, capability negotiation,
// the Checkout capability over REST, RFC 9421 message signatures, and the Order
// capability. Citations name docs/specification files; overview is
// overview/index.md.
package ucp

import (
	"fmt"
	"net/http"
)

// Version is the release advertised as ucp.version: the latest dated release
// (docs/documentation/announcements.md); a draft may not be advertised
// (overview, "Pre-release Versions").
const Version = "2026-08-25"

// Names the specification defines (overview, "Standard Capabilities";
// shopping/checkout, shopping/order).
const (
	ServiceShopping = "dev.ucp.shopping"
	CapCheckout     = "dev.ucp.shopping.checkout"
	CapOrder        = "dev.ucp.shopping.order"
	CapFulfillment  = "dev.ucp.shopping.fulfillment"
	WellKnown       = "/.well-known/ucp"
	TransportREST   = "rest"
)

// Request headers (shopping/rest.openapi.json, components.parameters).
const (
	HeaderAgent       = "UCP-Agent"
	HeaderIdempotency = "Idempotency-Key"
	HeaderRequestID   = "Request-Id"
	HeaderWebhookID   = "Webhook-Id"
	HeaderWebhookTime = "Webhook-Timestamp"
)

// Error codes of the negotiation, signature and profile failures
// (overview, "Error Codes"; signatures, "Error Handling").
const (
	CodeInvalidProfileURL        = "invalid_profile_url"
	CodeProfileUnreachable       = "profile_unreachable"
	CodeProfileMalformed         = "profile_malformed"
	CodeProfileNotTrusted        = "profile_not_trusted"
	CodeVersionUnsupported       = "version_unsupported"
	CodeCapabilitiesIncompatible = "capabilities_incompatible"
	CodeSignatureMissing         = "signature_missing"
	CodeSignatureInvalid         = "signature_invalid"
	CodeKeyNotFound              = "key_not_found"
	CodeDigestMismatch           = "digest_mismatch"
	CodeAlgorithmUnsupported     = "algorithm_unsupported"
)

// statusOf is the REST status of each registered code (overview, "Error Codes").
var statusOf = map[string]int{
	CodeInvalidProfileURL:    http.StatusBadRequest,
	CodeProfileUnreachable:   http.StatusFailedDependency,
	CodeProfileMalformed:     http.StatusUnprocessableEntity,
	CodeProfileNotTrusted:    http.StatusForbidden,
	CodeVersionUnsupported:   http.StatusUnprocessableEntity,
	CodeSignatureMissing:     http.StatusUnauthorized,
	CodeSignatureInvalid:     http.StatusUnauthorized,
	CodeKeyNotFound:          http.StatusUnauthorized,
	CodeDigestMismatch:       http.StatusBadRequest,
	CodeAlgorithmUnsupported: http.StatusBadRequest,
}

// Error is a UCP transport error: the {code, content, continue_url} body REST
// answers with for discovery, version, signature and protocol failures
// (overview, "Transport Bindings", REST).
type Error struct {
	Code        string `json:"code"`
	Content     string `json:"content"`
	ContinueURL string `json:"continue_url,omitempty"`
	// Status is the HTTP status the error is answered with.
	Status int `json:"-"`
	// RetryAfter, in seconds, is sent as Retry-After on 429 and 503.
	RetryAfter int `json:"-"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Content }

// fail builds an Error for a registered code, or for a protocol status.
func fail(code string, format string, args ...any) *Error {
	st := statusOf[code]
	if st == 0 {
		st = http.StatusBadRequest
	}
	return &Error{Code: code, Status: st, Content: fmt.Sprintf(format, args...)}
}

// status builds an Error for a protocol status (400, 401, 403, 409, 429, 500, 503).
func status(st int, code, format string, args ...any) *Error {
	return &Error{Code: code, Status: st, Content: fmt.Sprintf(format, args...)}
}
