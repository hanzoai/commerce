// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package tasks

import (
	"context"
	"errors"
	"sync"
	"testing"

	"hanzo.ai/commerce/delay"
	"hanzo.ai/commerce/mail"
	"hanzo.ai/commerce/types/email"
	"hanzo.ai/commerce/types/integration"
)

type captureHostSender struct {
	mu      sync.Mutex
	calls   []hostCall
	sendErr error
}

type hostCall struct {
	to      []string
	subject string
	body    string
}

func (s *captureHostSender) Send(_ context.Context, to []string, subject, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, hostCall{
		to:      append([]string(nil), to...),
		subject: subject,
		body:    body,
	})
	return s.sendErr
}

type stubLegacySender struct {
	mu      sync.Mutex
	calls   []*email.Message
	sendErr error
}

func (s *stubLegacySender) Send(m *email.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, m)
	return s.sendErr
}

func TestEmailSendDelayFuncRemainsRegistered(t *testing.T) {
	fn := delay.FuncByKey("email-send")
	if fn == nil {
		t.Fatal("expected email-send delay.Func to remain registered for backward-compatible draining")
	}
}

func TestLegacyFallbackEnabled(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"", false},
		{"0", false},
		{"false", false},
		{"no", false},
		{"1", true},
		{"true", true},
		{"TRUE", true},
		{" yes ", true},
	}
	for _, tc := range cases {
		t.Setenv(LegacyFallbackEnv, tc.val)
		if got := LegacyFallbackEnabled(); got != tc.want {
			t.Errorf("LegacyFallbackEnabled(%q) = %v, want %v", tc.val, got, tc.want)
		}
	}
}

func TestDeliverRoutesToHostMailFirst(t *testing.T) {
	host := &captureHostSender{}
	mail.Set(host)
	t.Cleanup(func() { mail.Set(nil) })

	legacyCalled := false
	orig := newLegacySender
	newLegacySender = func(context.Context, integration.Integration) (email.Sender, error) {
		legacyCalled = true
		return &stubLegacySender{}, nil
	}
	t.Cleanup(func() { newLegacySender = orig })

	t.Setenv(LegacyFallbackEnv, "1")

	msg := email.NewMessage()
	msg.Subject = "Welcome"
	msg.Text = "Hello plain"
	msg.HTML = "<p>Hello html</p>"
	msg.AddTos(email.Email{Address: "alice@example.com"}, email.Email{Address: "ALICE@example.com"})
	msg.AddCCs(email.Email{Address: "bob@example.com"})
	msg.AddBCCs(email.Email{Address: "carol@example.com"})

	if err := deliver(context.Background(), integration.Integration{Type: integration.SendGridType}, msg); err != nil {
		t.Fatalf("deliver returned error: %v", err)
	}
	if legacyCalled {
		t.Fatal("legacy provider must not be called when host mail sender is installed")
	}
	if len(host.calls) != 1 {
		t.Fatalf("expected 1 host mail call, got %d", len(host.calls))
	}
	got := host.calls[0]
	wantTo := []string{"alice@example.com", "bob@example.com", "carol@example.com"}
	if len(got.to) != len(wantTo) {
		t.Fatalf("got recipients %v, want %v", got.to, wantTo)
	}
	for i := range wantTo {
		if got.to[i] != wantTo[i] {
			t.Fatalf("recipient[%d] = %q, want %q", i, got.to[i], wantTo[i])
		}
	}
	if got.subject != "Welcome" || got.body != "Hello plain" {
		t.Fatalf("unexpected subject/body: %q / %q", got.subject, got.body)
	}
}

func TestDeliverPropagatesHostErrorWithoutLegacyFallback(t *testing.T) {
	wantErr := errors.New("host notify failure")
	mail.Set(&captureHostSender{sendErr: wantErr})
	t.Cleanup(func() { mail.Set(nil) })

	legacyCalled := false
	orig := newLegacySender
	newLegacySender = func(context.Context, integration.Integration) (email.Sender, error) {
		legacyCalled = true
		return &stubLegacySender{}, nil
	}
	t.Cleanup(func() { newLegacySender = orig })

	t.Setenv(LegacyFallbackEnv, "1")

	msg := email.NewMessage()
	msg.Subject = "Invoice"
	msg.HTML = "<p>Receipt</p>"
	msg.AddTos(email.Email{Address: "buyer@example.com"})

	err := deliver(context.Background(), integration.Integration{Type: integration.MandrillType}, msg)
	if err == nil {
		t.Fatal("expected error from host mail failure")
	}
	if legacyCalled {
		t.Fatal("must not fall back to legacy provider after host mail delivery error")
	}
}

func TestDeliverFailsClosedWithoutHostSenderByDefault(t *testing.T) {
	mail.Set(nil)
	t.Cleanup(func() { mail.Set(nil) })
	t.Setenv(LegacyFallbackEnv, "")

	legacyCalled := false
	orig := newLegacySender
	newLegacySender = func(context.Context, integration.Integration) (email.Sender, error) {
		legacyCalled = true
		return &stubLegacySender{}, nil
	}
	t.Cleanup(func() { newLegacySender = orig })

	msg := email.NewMessage()
	msg.Subject = "Order"
	msg.HTML = "<p>Body</p>"
	msg.AddTos(email.Email{Address: "buyer@example.com"})

	err := deliver(context.Background(), integration.Integration{Type: integration.SendGridType}, msg)
	if !errors.Is(err, mail.ErrNoSender) {
		t.Fatalf("expected mail.ErrNoSender, got %v", err)
	}
	if legacyCalled {
		t.Fatal("legacy provider must not run unless COMMERCE_LEGACY_EMAIL_TASKS is enabled")
	}
}

func TestDeliverUsesGatedLegacyFallbackWhenExplicitlyEnabled(t *testing.T) {
	mail.Set(nil)
	t.Cleanup(func() { mail.Set(nil) })
	t.Setenv(LegacyFallbackEnv, "1")

	legacy := &stubLegacySender{}
	orig := newLegacySender
	newLegacySender = func(_ context.Context, in integration.Integration) (email.Sender, error) {
		if in.Type != integration.SMTPRelayType {
			t.Errorf("unexpected integration type: %v", in.Type)
		}
		return legacy, nil
	}
	t.Cleanup(func() { newLegacySender = orig })

	msg := email.NewMessage()
	msg.Subject = "Legacy"
	msg.HTML = "<p>Fallback</p>"
	msg.AddTos(email.Email{Address: "legacy@example.com"})

	if err := deliver(context.Background(), integration.Integration{Type: integration.SMTPRelayType}, msg); err != nil {
		t.Fatalf("expected fallback delivery to succeed, got %v", err)
	}
	if len(legacy.calls) != 1 || legacy.calls[0] != msg {
		t.Fatalf("expected 1 legacy call with message, got %d", len(legacy.calls))
	}
}

func TestDeliverValidatesNilMessageAndEmptyRecipients(t *testing.T) {
	if err := deliver(context.Background(), integration.Integration{}, nil); err == nil {
		t.Fatal("expected error for nil message")
	}
	msg := email.NewMessage()
	if err := deliver(context.Background(), integration.Integration{}, msg); err == nil {
		t.Fatal("expected error for message with no recipients")
	}
}
