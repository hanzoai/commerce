// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package acp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"testing"
	"time"
)

// hostHMAC is a Verifier that binds the host the store was addressed at, as a host
// serving retail stores should.
type hostHMAC struct{ secret []byte }

func (h hostHMAC) sign(req Signed) string {
	m := hmac.New(sha256.New, h.secret)
	for _, f := range []string{req.Timestamp, req.Method, req.Path, req.Key, req.Host} {
		m.Write([]byte(f))
		m.Write([]byte{0})
	}
	m.Write(req.Body)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (h hostHMAC) Verify(_ context.Context, _ Caller, req Signed) error {
	if !hmac.Equal([]byte(h.sign(req)), []byte(req.Signature)) {
		return fmt.Errorf("bad signature")
	}
	return nil
}

// A signed request captured at one store does not replay at another: the Verifier is
// shown the canonical host the store was addressed at.
func TestRetailSignedRequestDoesNotReplayAtAnotherStore(t *testing.T) {
	hv := hostHMAC{secret: []byte("agent-shared-secret")}
	r := newRetailRig(t, func(c *Config) { c.Verify = hv })
	r.a.Claimed = []string{"alias.shop.example"}
	body := r.createBody(`[{"id":"`+r.a.VarB+`"}]`, frAddress)
	ts := r.now.Format(time.RFC3339)
	sig := hv.sign(Signed{Method: "POST", Path: "/checkout_sessions", Key: "k-create", Timestamp: ts, Body: []byte(body), Host: r.a.Host})
	hdr := map[string]string{"Idempotency-Key": "k-create", "Timestamp": ts, "Signature": sig}
	if w := r.post("/checkout_sessions", body, hdr); w.Code != 201 {
		t.Fatalf("at the store it was signed for: %d %s", w.Code, w.Body)
	}
	r.host = "alias.shop.example"
	wantErr(t, r.post("/checkout_sessions", body, hdr), 401, "invalid_request", "invalid_signature", "")
}
