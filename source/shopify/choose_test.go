// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"hanzo.ai/commerce/source/hub"
)

const secondOrg, thirdOrg = "second-org", "third-org"

func many(t *testing.T) (*readOnlyHarness, context.Context) {
	h := newReadOnlyHarness(t, []string{"read_products"})
	h.iam.also = [][2]string{{secondOrg, "owner"}, {thirdOrg, "member"}}
	return h, context.Background()
}

func holder(t *testing.T) string {
	t.Helper()
	src, err := hub.LookupByShop(context.Background(), hub.ProviderShopify, roShop)
	if err != nil {
		return ""
	}
	return src.OrgId
}

// Somebody who administers several organizations says which one the shop joins,
// among those only, and it is recorded.
func TestAPersonChoosesTheOrganization(t *testing.T) {
	h, ctx := many(t)
	code, page := h.link()
	if code != http.StatusOK || !slices.Equal(offered(page), []string{roOrg, secondOrg}) {
		t.Fatalf("= %d, offered %v: %s", code, offered(page), page)
	}
	for _, forged := range []string{thirdOrg, "stranger", "admin", ""} {
		if code, out := h.confirmAs(page, forged); code != http.StatusForbidden || holder(t) != "" {
			t.Fatalf("choosing %q = %d %s, held by %q", forged, code, out, holder(t))
		}
	}
	if code, out := h.confirmAs(page, secondOrg); code != http.StatusSeeOther || holder(t) != secondOrg {
		t.Fatalf("= %d %s, held by %q", code, out, holder(t))
	}
	got, err := hub.ShopConnections(ctx, roShop)
	if err != nil || len(got) != 1 || got[0].Person != "usr_1" || got[0].Email != "ada@example.com" || got[0].OrgId != secondOrg || got[0].FromOrgId != "" || !got[0].Done {
		t.Fatalf("record %v: %+v", err, got)
	}
}

// With one organization there is nothing to choose; with none, nothing offered.
func TestOneOrganizationOrNone(t *testing.T) {
	h, _ := many(t)
	h.iam.admin = false // a member of their own, owner of another
	code, page := h.link()
	if code != http.StatusOK || !slices.Equal(offered(page), []string{secondOrg}) || strings.Contains(page, `type="radio"`) {
		t.Fatalf("one = %d %s", code, page)
	}
	h.iam.also = [][2]string{{thirdOrg, "member"}}
	code, page = h.link()
	if code != http.StatusForbidden || strings.Contains(page, "<form") || !strings.Contains(page, "Only an administrator") {
		t.Fatalf("none = %d %s", code, page)
	}
}

// A shop connected elsewhere is not taken: its holder is the only choice, or
// there is none.
func TestAShopHeldElsewhereIsNotTaken(t *testing.T) {
	h, _ := many(t)
	_, page := h.link()
	h.confirmAs(page, secondOrg)
	code, page := h.link()
	if code != http.StatusOK || !slices.Equal(offered(page), []string{secondOrg}) {
		t.Fatalf("its holder's admin = %d, offered %v", code, offered(page))
	}
	if code, _ := h.confirmAs(page, roOrg); code != http.StatusForbidden || holder(t) != secondOrg {
		t.Fatalf("moved to another of their own: %d, held by %q", code, holder(t))
	}
	h.iam.also = nil
	if code, page = h.link(); code != http.StatusConflict || strings.Contains(page, "<form") {
		t.Fatalf("somebody else = %d %s", code, page)
	}
}

// A disconnected shop is handed over: the old organization's pixel key is
// revoked first, and the record names both.
func TestAHandOverRevokesAndNamesBoth(t *testing.T) {
	h, ctx := many(t)
	keys := newPixelKeys()
	before := hub.Keys()
	hub.SetPixelKeys(keys)
	t.Cleanup(func() { hub.SetPixelKeys(before) })
	_, page := h.link()
	h.confirmAs(page, roOrg)
	src, _ := hub.LookupByShop(ctx, hub.ProviderShopify, roShop)
	key, _ := keys.Issue(ctx, roOrg, roShop)
	keys.down = true
	if err := hub.DisconnectSource(ctx, roOrg, src.SourceId, hub.StatusDisconnected); err != nil {
		t.Fatal(err)
	}
	keys.down = false
	if !keys.accepts(key) {
		t.Fatal("the key should still be live until revoked")
	}
	_, page = h.link()
	if code, out := h.confirmAs(page, secondOrg); code != http.StatusSeeOther || holder(t) != secondOrg || keys.accepts(key) {
		t.Fatalf("= %d %s", code, out)
	}
	got, err := hub.ShopConnections(ctx, roShop)
	if err != nil || !slices.ContainsFunc(got, func(c *hub.ShopConnection) bool {
		return c.FromOrgId == roOrg && c.OrgId == secondOrg && c.Person == "usr_1"
	}) {
		t.Fatalf("record %v: %+v", err, got)
	}
}

// Organizations are named as IAM names them; the id shows only where two share a
// name, or where IAM does not say.
func TestOrganizationsAreNamed(t *testing.T) {
	h, _ := many(t)
	h.iam.also = [][2]string{{secondOrg, "owner"}, {thirdOrg, "admin"}}
	h.iam.names = map[string]string{roOrg: "Carbon District", secondOrg: "Studio <North>", thirdOrg: "Carbon District"}
	_, page := h.link()
	for _, want := range []string{"> Carbon District<small>carbon-district</small></label>", "> Carbon District<small>third-org</small></label>", "> Studio &lt;North&gt;</label>"} {
		if !strings.Contains(page, want) {
			t.Fatalf("no %q in %s", want, page)
		}
	}
	// One organization: named, without its id.
	h.iam.admin, h.iam.also = false, [][2]string{{secondOrg, "owner"}}
	if _, page = h.link(); !strings.Contains(page, "<strong>Studio &lt;North&gt;</strong>") || strings.Contains(page, "<small>") {
		t.Fatalf("one: %s", page)
	}
	// IAM does not say: the id stands.
	h.iam.names = nil
	if _, page = h.link(); !strings.Contains(page, "<strong>second-org</strong>") {
		t.Fatalf("unnamed: %s", page)
	}
}
