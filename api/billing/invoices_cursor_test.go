// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package billing

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/util/test/ae"
)

func TestPageCursorKeysetRoundTripAndLegacyCompat(t *testing.T) {
	ts := time.Date(2026, 12, 31, 23, 59, 59, 123000000, time.UTC)
	tok := PageCursorKeyset(ts, "inv_999")
	raw, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		t.Fatalf("decode keyset cursor: %v", err)
	}
	if !strings.HasPrefix(string(raw), "ks:") || !strings.HasSuffix(string(raw), "|inv_999") {
		t.Fatalf("unexpected keyset cursor payload: %q", string(raw))
	}
	// Legacy offset cursors continue to decode cleanly via PageOffset.
	legacy := PageCursor(50)
	off, err := PageOffset(legacy)
	if err != nil || off != 50 {
		t.Fatalf("PageOffset(%q) = (%d, %v), want (50, nil)", legacy, off, err)
	}
}

func TestListInvoicesPage_NoPhantomCursorOnExactPageMultiple(t *testing.T) {
	// Also verifies exact page multiple (6 rows, limit=3) returns 2 pages with
	// NO phantom trailing cursor on page 2.
	tc := ae.NewContext()
	defer tc.Close()
	org := moneyOrg("invoices-exact-mult")
	store := datastore.New(org.Namespaced(tc))

	base := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 6; i++ {
		inv := billinginvoice.New(store)
		inv.UserId = "invoices-exact-mult/bob"
		inv.Status = billinginvoice.Open
		inv.AmountDue = int64(2000 + i)
		inv.CreatedAt = base.Add(time.Duration(i) * time.Minute)
		if err := inv.Create(); err != nil {
			t.Fatalf("seed invoice %d: %v", i, err)
		}
	}

	p1, c1, err := ListInvoicesPage(tc, org, "", "", "", "", 3, "")
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if len(p1) != 3 || c1 == "" {
		t.Fatalf("page 1 = (len=%d, cursor=%q), want (3, non-empty)", len(p1), c1)
	}

	p2, c2, err := ListInvoicesPage(tc, org, "", "", "", "", 3, c1)
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if len(p2) != 3 || c2 != "" {
		t.Fatalf("page 2 exact multiple = (len=%d, cursor=%q), want (3, empty — no phantom cursor)", len(p2), c2)
	}
}
