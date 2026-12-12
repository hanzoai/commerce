// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package mail is commerce's outbound plain-text mail, delivered by the HOST.
//
// One Sender, installed once at embed time (EmbedConfig.Mail), the same way the
// credit ledger and the secret reader are: commerce asks its host rather than
// holding a mail provider credential of its own. In the cloud binary the host's
// sender is its notify rail, whose provider credentials live in KMS.
//
// nil is a supported state: a standalone commerce with no host sends nothing,
// and Send says so with ErrNoSender instead of pretending.
package mail

import (
	"context"
	"errors"
	"sync"
)

// Sender delivers one plain-text message to every address in to.
type Sender interface {
	Send(ctx context.Context, to []string, subject, body string) error
}

// DispatchRequest carries a deterministic effect identity alongside a single-recipient
// transactional mail payload so the host delivery rail (e.g. Hanzo Notify) can enforce
// at-most-once delivery and return a durable provider receipt.
type DispatchRequest struct {
	Org            string
	OrderID        string
	Kind           string
	Digest         string
	IdempotencyKey string
	To             string
	Subject        string
	Body           string
}

// DeliveryReceipt records the durable provider acceptance returned by a KeyedSender.
type DeliveryReceipt struct {
	Provider       string `json:"provider,omitempty"`
	MessageID      string `json:"message_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// KeyedSender is an optional extension of Sender implemented by hosts that enforce
// idempotent at-most-once delivery by DispatchRequest.IdempotencyKey and return a
// durable provider receipt.
type KeyedSender interface {
	SendKeyed(ctx context.Context, req DispatchRequest) (DeliveryReceipt, error)
}

// PreDispatchError wraps an error proven to have occurred BEFORE any external
// delivery provider was contacted (e.g., local validation or missing sender).
// Errors not marked as pre-dispatch are treated as ambiguous so callers never
// blindly resend.
type PreDispatchError struct {
	Err error
}

func (e *PreDispatchError) Error() string {
	if e == nil || e.Err == nil {
		return "mail: pre-dispatch refusal"
	}
	return e.Err.Error()
}

func (e *PreDispatchError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// PreDispatch reports true so callers can distinguish guaranteed pre-send failures.
func (e *PreDispatchError) PreDispatch() bool { return true }

// IsPreDispatch reports whether err is guaranteed to have failed before any
// external mail provider call was attempted.
func IsPreDispatch(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNoSender) {
		return true
	}
	var pd interface{ PreDispatch() bool }
	return errors.As(err, &pd) && pd.PreDispatch()
}

type (
	dispatchCtxKey    struct{}
	receiptSinkCtxKey struct{}
)

// WithDispatch attaches a deterministic DispatchRequest to ctx.
func WithDispatch(ctx context.Context, req DispatchRequest) context.Context {
	return context.WithValue(ctx, dispatchCtxKey{}, req)
}

// DispatchFromContext retrieves a DispatchRequest attached with WithDispatch.
func DispatchFromContext(ctx context.Context) (DispatchRequest, bool) {
	if ctx == nil {
		return DispatchRequest{}, false
	}
	req, ok := ctx.Value(dispatchCtxKey{}).(DispatchRequest)
	return req, ok
}

// IdempotencyKey returns the deterministic effect identifier attached to ctx, if any.
func IdempotencyKey(ctx context.Context) string {
	req, ok := DispatchFromContext(ctx)
	if !ok {
		return ""
	}
	return req.IdempotencyKey
}

// WithReceiptSink attaches a pointer that Send populates when routing through a KeyedSender.
func WithReceiptSink(ctx context.Context, dst *DeliveryReceipt) context.Context {
	if dst == nil {
		return ctx
	}
	return context.WithValue(ctx, receiptSinkCtxKey{}, dst)
}

// ErrNoSender is Send without a host sender installed.
var ErrNoSender = errors.New("mail: the host installed no sender")

var (
	mu sync.RWMutex
	s  Sender
)

// Set installs the host's sender; nil removes it. Called once, before routes
// register.
func Set(x Sender) {
	mu.Lock()
	defer mu.Unlock()
	s = x
}

// Send delivers through the installed sender. When ctx carries a matching
// DispatchRequest and the installed sender implements KeyedSender, Send routes
// through SendKeyed and populates any receipt sink attached via WithReceiptSink.
func Send(ctx context.Context, to []string, subject, body string) error {
	mu.RLock()
	x := s
	mu.RUnlock()
	if x == nil {
		return ErrNoSender
	}
	if ks, ok := x.(KeyedSender); ok {
		if req, has := DispatchFromContext(ctx); has && len(to) == 1 && req.To == to[0] && req.Subject == subject && req.Body == body {
			rcpt, err := ks.SendKeyed(ctx, req)
			if err != nil {
				return err
			}
			if rcpt.IdempotencyKey == "" {
				rcpt.IdempotencyKey = req.IdempotencyKey
			}
			if dst, ok := ctx.Value(receiptSinkCtxKey{}).(*DeliveryReceipt); ok && dst != nil {
				*dst = rcpt
			}
			return nil
		}
	}
	return x.Send(ctx, to, subject, body)
}

// SendKeyed delivers one keyed message through the installed sender and returns its
// provider receipt. If the installed sender implements KeyedSender it is called
// directly; otherwise Send is invoked with DispatchRequest attached on ctx.
func SendKeyed(ctx context.Context, req DispatchRequest) (DeliveryReceipt, error) {
	mu.RLock()
	x := s
	mu.RUnlock()
	if x == nil {
		return DeliveryReceipt{}, ErrNoSender
	}
	if ks, ok := x.(KeyedSender); ok {
		rcpt, err := ks.SendKeyed(ctx, req)
		if err != nil {
			return DeliveryReceipt{}, err
		}
		if rcpt.IdempotencyKey == "" {
			rcpt.IdempotencyKey = req.IdempotencyKey
		}
		return rcpt, nil
	}
	if err := x.Send(WithDispatch(ctx, req), []string{req.To}, req.Subject, req.Body); err != nil {
		return DeliveryReceipt{}, err
	}
	return DeliveryReceipt{IdempotencyKey: req.IdempotencyKey}, nil
}
