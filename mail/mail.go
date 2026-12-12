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

// Message is one outbound email bound to a deterministic effect identifier so
// the host mail rail and downstream provider can deduplicate retries.
type Message struct {
	To             []string
	Subject        string
	Body           string
	EffectID       string
	IdempotencyKey string
	PayloadDigest  string
	Tenant         string
	OrderID        string
	MessageKey     string
}

// Receipt records provider acceptance for an outbound email.
type Receipt struct {
	Provider  string
	MessageID string
}

// MessageSender is an optional extension of Sender that takes a structured
// Message and returns provider acceptance metadata.
type MessageSender interface {
	SendMessage(ctx context.Context, msg Message) (Receipt, error)
}

// EffectSender is an optional structural extension of Sender using built-in Go
// types so host adapters can propagate stable effect identity and return
// provider receipts without tight package-version coupling.
type EffectSender interface {
	SendEffect(ctx context.Context, effectID, tenant, orderID, messageKey, payloadDigest string, to []string, subject, body string) (provider, messageID string, err error)
}

type effectIDContextKey struct{}

// WithEffectID attaches a deterministic effect identifier to ctx.
func WithEffectID(ctx context.Context, effectID string) context.Context {
	if effectID == "" {
		return ctx
	}
	return context.WithValue(ctx, effectIDContextKey{}, effectID)
}

// EffectIDFromContext extracts the effect identifier attached by WithEffectID.
func EffectIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(effectIDContextKey{}).(string)
	return v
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

// Send delivers through the installed sender.
func Send(ctx context.Context, to []string, subject, body string) error {
	mu.RLock()
	x := s
	mu.RUnlock()
	if x == nil {
		return ErrNoSender
	}
	return x.Send(ctx, to, subject, body)
}

// SendMessage delivers msg through the installed sender, propagating its
// deterministic EffectID to MessageSender / EffectSender implementations and
// returning any provider receipt.
func SendMessage(ctx context.Context, msg Message) (Receipt, error) {
	mu.RLock()
	x := s
	mu.RUnlock()
	if x == nil {
		return Receipt{}, ErrNoSender
	}
	if msg.EffectID == "" && msg.IdempotencyKey != "" {
		msg.EffectID = msg.IdempotencyKey
	}
	if msg.IdempotencyKey == "" && msg.EffectID != "" {
		msg.IdempotencyKey = msg.EffectID
	}
	if ms, ok := x.(MessageSender); ok {
		return ms.SendMessage(ctx, msg)
	}
	if es, ok := x.(EffectSender); ok {
		provider, messageID, err := es.SendEffect(ctx, msg.EffectID, msg.Tenant, msg.OrderID, msg.MessageKey, msg.PayloadDigest, msg.To, msg.Subject, msg.Body)
		return Receipt{Provider: provider, MessageID: messageID}, err
	}
	return Receipt{}, x.Send(WithEffectID(ctx, msg.EffectID), msg.To, msg.Subject, msg.Body)
}
