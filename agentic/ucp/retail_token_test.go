// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package ucp

import (
	"errors"
	"testing"

	"github.com/hanzoai/commerce/payment/processor"
)

// A shared payment token with whitespace around it is still a shared payment token: it
// is trimmed before anything reads it, so padding cannot hide it from its grant check.
func TestRetailPaddedTokenIsStillHeldToItsGrant(t *testing.T) {
	for i, tok := range []string{" spt_1", "spt_1 ", "\tspt_1\n"} {
		t.Run(string(rune('a'+i)), func(t *testing.T) { padded(t, tok) })
	}
}

func padded(t *testing.T, tok string) {
	{
		h := newRetailHarness(t)
		id := h.open(t, 1)
		h.a.Card.SetGrant(nil, &processor.Answer{Err: errors.New("not found")}) // not this seller's token
		r := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, tok), key1)
		m := r.checkout().Messages
		if r.code != 200 || len(m) == 0 || h.a.Card.Charges() != 0 || len(h.a.Card.Taken) != 0 {
			t.Fatalf("%q: %d %s (%d charges)", tok, r.code, r.raw, h.a.Card.Charges())
		}
	}
}
