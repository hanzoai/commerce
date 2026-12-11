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
