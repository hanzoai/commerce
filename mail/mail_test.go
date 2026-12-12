// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package mail

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type stubSender struct {
	mu      sync.Mutex
	calls   []sentMail
	sendErr error
}

type sentMail struct {
	to      []string
	subject string
	body    string
}

func (s *stubSender) Send(_ context.Context, to []string, subject, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := append([]string(nil), to...)
	s.calls = append(s.calls, sentMail{to: cp, subject: subject, body: body})
	return s.sendErr
}

func TestSendWithoutSenderReturnsErrNoSender(t *testing.T) {
	Set(nil)
	t.Cleanup(func() { Set(nil) })

	err := Send(context.Background(), []string{"ops@hanzo.ai"}, "hello", "body")
	if !errors.Is(err, ErrNoSender) {
		t.Fatalf("expected ErrNoSender, got %v", err)
	}
}

func TestSetAndSendDelegatesToHostSender(t *testing.T) {
	stub := &stubSender{}
	Set(stub)
	t.Cleanup(func() { Set(nil) })

	if err := Send(context.Background(), []string{"a@hanzo.ai", "b@hanzo.ai"}, "Order #1", "Confirmed"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stub.calls) != 1 {
		t.Fatalf("expected 1 send call, got %d", len(stub.calls))
	}
	got := stub.calls[0]
	if len(got.to) != 2 || got.to[0] != "a@hanzo.ai" || got.to[1] != "b@hanzo.ai" {
		t.Fatalf("unexpected recipients: %v", got.to)
	}
	if got.subject != "Order #1" || got.body != "Confirmed" {
		t.Fatalf("unexpected subject/body: %q / %q", got.subject, got.body)
	}

	Set(nil)
	if err := Send(context.Background(), []string{"a@hanzo.ai"}, "After clear", "body"); !errors.Is(err, ErrNoSender) {
		t.Fatalf("expected ErrNoSender after Set(nil), got %v", err)
	}
}

func TestSendPropagatesHostError(t *testing.T) {
	want := errors.New("notify rail unavailable")
	Set(&stubSender{sendErr: want})
	t.Cleanup(func() { Set(nil) })

	err := Send(context.Background(), []string{"ops@hanzo.ai"}, "subject", "body")
	if !errors.Is(err, want) {
		t.Fatalf("expected %v, got %v", want, err)
	}
}

func TestSetAndSendConcurrent(t *testing.T) {
	t.Cleanup(func() { Set(nil) })
	stub := &stubSender{}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				Set(stub)
			} else {
				Set(nil)
			}
		}(i)
		go func() {
			defer wg.Done()
			err := Send(context.Background(), []string{"race@hanzo.ai"}, "sub", "body")
			if err != nil && !errors.Is(err, ErrNoSender) {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
}

type stubEffectSender struct {
	stubSender
	effectID string
	tenant   string
	orderID  string
	msgKey   string
	digest   string
}

func (s *stubEffectSender) SendEffect(_ context.Context, effectID, tenant, orderID, messageKey, payloadDigest string, to []string, subject, body string) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.effectID = effectID
	s.tenant = tenant
	s.orderID = orderID
	s.msgKey = messageKey
	s.digest = payloadDigest
	s.calls = append(s.calls, sentMail{to: append([]string(nil), to...), subject: subject, body: body})
	return "postbox", "msg_123", s.sendErr
}

func TestSendMessagePropagatesEffectSenderAndReceipt(t *testing.T) {
	stub := &stubEffectSender{}
	Set(stub)
	t.Cleanup(func() { Set(nil) })

	rcpt, err := SendMessage(context.Background(), Message{
		To:            []string{"buyer@example.ie"},
		Subject:       "Order confirmed",
		Body:          "Thanks",
		EffectID:      "cmail_deadbeef",
		PayloadDigest: "digest_1",
		Tenant:        "carbon",
		OrderID:       "ord_1",
		MessageKey:    "confirmation",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if rcpt.Provider != "postbox" || rcpt.MessageID != "msg_123" {
		t.Fatalf("receipt = %+v, want postbox/msg_123", rcpt)
	}
	if stub.effectID != "cmail_deadbeef" || stub.tenant != "carbon" || stub.orderID != "ord_1" || stub.msgKey != "confirmation" || stub.digest != "digest_1" {
		t.Fatalf("effect metadata mismatch: %+v", stub)
	}
}

func TestSendMessageFallbackAttachesEffectIDToContext(t *testing.T) {
	var gotEffectID string
	Set(plainFnSender(func(ctx context.Context, _ []string, _, _ string) error {
		gotEffectID = EffectIDFromContext(ctx)
		return nil
	}))
	t.Cleanup(func() { Set(nil) })

	if _, err := SendMessage(context.Background(), Message{
		To:       []string{"buyer@example.ie"},
		Subject:  "s",
		Body:     "b",
		EffectID: "cmail_fallback",
	}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if gotEffectID != "cmail_fallback" {
		t.Fatalf("EffectIDFromContext = %q, want cmail_fallback", gotEffectID)
	}
}

type plainFnSender func(ctx context.Context, to []string, subject, body string) error

func (f plainFnSender) Send(ctx context.Context, to []string, subject, body string) error {
	return f(ctx, to, subject, body)
}
