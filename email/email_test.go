// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package email

import (
	"context"
	"errors"
	"sync"
	"testing"

	"hanzo.ai/commerce/email/tasks"
	"hanzo.ai/commerce/mail"
	"hanzo.ai/commerce/models/organization"
)

type recordingMailSender struct {
	mu      sync.Mutex
	calls   []recordedMail
	sendErr error
}

type recordedMail struct {
	to      []string
	subject string
	body    string
}

func (r *recordingMailSender) Send(_ context.Context, to []string, subject, body string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, recordedMail{
		to:      append([]string(nil), to...),
		subject: subject,
		body:    body,
	})
	return r.sendErr
}

func TestSendDelegatesToHostMailWithoutLegacyIntegration(t *testing.T) {
	rec := &recordingMailSender{}
	mail.Set(rec)
	t.Cleanup(func() { mail.Set(nil) })

	// Organization with zero legacy SendGrid/Mandrill/SMTPRelay integrations.
	org := &organization.Organization{Name: "acme"}

	msg := NewMessage()
	msg.Subject = "Order Confirmed"
	msg.HTML = "<h1>Confirmed</h1>"
	msg.AddTos(Email{Name: "Jane", Address: "jane@acme.test"})

	if err := Send(context.Background(), msg, org); err != nil {
		t.Fatalf("Send returned error: %v", err)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("expected 1 host mail delivery, got %d", len(rec.calls))
	}
	got := rec.calls[0]
	if len(got.to) != 1 || got.to[0] != "jane@acme.test" {
		t.Fatalf("unexpected recipients: %v", got.to)
	}
	if got.subject != "Order Confirmed" || got.body != "<h1>Confirmed</h1>" {
		t.Fatalf("unexpected subject/body: %q / %q", got.subject, got.body)
	}
}

func TestSendPropagatesHostMailError(t *testing.T) {
	want := errors.New("upstream notify 503")
	mail.Set(&recordingMailSender{sendErr: want})
	t.Cleanup(func() { mail.Set(nil) })
	t.Setenv(tasks.LegacyFallbackEnv, "1")

	msg := NewMessage()
	msg.Subject = "Reset"
	msg.Text = "Reset link"
	msg.AddTos(Email{Address: "user@acme.test"})

	err := Send(context.Background(), msg, nil)
	if !errors.Is(err, want) {
		t.Fatalf("expected %v, got %v", want, err)
	}
}

func TestSendFailsClosedWithoutHostSender(t *testing.T) {
	mail.Set(nil)
	t.Cleanup(func() { mail.Set(nil) })
	t.Setenv(tasks.LegacyFallbackEnv, "")

	msg := NewMessage()
	msg.Subject = "Welcome"
	msg.Text = "Hello"
	msg.AddTos(Email{Address: "user@acme.test"})

	err := Send(context.Background(), msg, &organization.Organization{Name: "acme"})
	if !errors.Is(err, mail.ErrNoSender) {
		t.Fatalf("expected mail.ErrNoSender, got %v", err)
	}
}

func TestSendLegacyFallbackGateChecksOrgProvider(t *testing.T) {
	mail.Set(nil)
	t.Cleanup(func() { mail.Set(nil) })
	t.Setenv(tasks.LegacyFallbackEnv, "1")

	msg := NewMessage()
	msg.Subject = "Legacy"
	msg.Text = "Body"
	msg.AddTos(Email{Address: "user@acme.test"})

	// Org has no configured legacy email integration -> returns error cleanly.
	err := Send(context.Background(), msg, &organization.Organization{Name: "acme"})
	if err == nil || errors.Is(err, mail.ErrNoSender) {
		t.Fatalf("expected org integration lookup error when legacy fallback enabled, got %v", err)
	}
}

func TestSendRejectsInvalidMessages(t *testing.T) {
	if err := Send(context.Background(), nil, nil); !errors.Is(err, ErrNilMessage) {
		t.Fatalf("expected ErrNilMessage, got %v", err)
	}
	msg := NewMessage()
	msg.Subject = "Empty"
	if err := Send(context.Background(), msg, nil); !errors.Is(err, ErrNoRecipients) {
		t.Fatalf("expected ErrNoRecipients, got %v", err)
	}
}

func TestSendTemplateUsesHostMailWhenContentPresent(t *testing.T) {
	rec := &recordingMailSender{}
	mail.Set(rec)
	t.Cleanup(func() { mail.Set(nil) })

	msg := NewMessage()
	msg.Subject = "Password Reset"
	msg.Text = "Use token 123"
	msg.HTML = "<p>Use token 123</p>"
	msg.AddTos(Email{Address: "reset@acme.test"})

	if err := SendTemplate("password-reset", context.Background(), msg, nil); err != nil {
		t.Fatalf("SendTemplate returned error: %v", err)
	}
	if len(rec.calls) != 1 || rec.calls[0].body != "Use token 123" {
		t.Fatalf("unexpected calls: %+v", rec.calls)
	}
}
