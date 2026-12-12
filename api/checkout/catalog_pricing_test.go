package checkout

import (
	"testing"

	"hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/types/currency"
)

func cents(v int64) *currency.Cents { c := currency.Cents(v); return &c }
func strp(s string) *string         { return &s }
func boolp(b bool) *bool            { return &b }

func listings() store.Listings {
	return store.Listings{
		"tshirt": store.Listing{
			ProductId: "prod_tshirt",
			Slug:      "classic-tee",
			SKU:       "TEE-BLK-L",
			Name:      strp("Classic Tee"),
			Price:     cents(2500),
		},
		"hidden": store.Listing{
			Slug:   "secret",
			Name:   strp("Secret"),
			Price:  cents(9900),
			Hidden: boolp(true),
		},
		"nopricelisting": store.Listing{
			Slug: "coming-soon",
			Name: strp("Coming Soon"),
		},
	}
}

func cat(l store.Listings) orgCatalog { return orgCatalog{listings: l} }

func TestCatalogPrice_HiddenProductRecordRejected(t *testing.T) {
	c := orgCatalog{
		listings: store.Listings{"prod_a": store.Listing{Slug: "a", Name: strp("A"), Price: cents(1000)}},
		hidden:   func(key string) bool { return key == "prod_a" },
	}
	for _, it := range []checkoutSessionItem{{ProductId: "prod_a"}, {ProductSlug: "a"}} {
		if _, _, ok := catalogPrice(c, it); ok {
			t.Fatalf("product hidden on its record must be refused: %+v", it)
		}
	}
	c.hidden = func(string) bool { return false }
	if _, amt, ok := catalogPrice(c, checkoutSessionItem{ProductId: "prod_a"}); !ok || amt != 1000 {
		t.Fatalf("visible record must sell: %d %v", amt, ok)
	}
}

func TestCatalogPrice_TwoMatchesAlwaysSamePrice(t *testing.T) {
	c := cat(store.Listings{
		"zz": store.Listing{Slug: "dup", Name: strp("Z"), Price: cents(9000)},
		"aa": store.Listing{Slug: "dup", Name: strp("A"), Price: cents(1000)},
		"mm": store.Listing{Slug: "dup", Name: strp("M"), Price: cents(5000)},
	})
	for i := 0; i < 200; i++ {
		_, amt, ok := catalogPrice(c, checkoutSessionItem{ProductSlug: "dup"})
		if !ok || amt != 1000 {
			t.Fatalf("run %d: got %d %v, want the same 1000 every time", i, amt, ok)
		}
	}
}

func TestCatalogPrice_MatchesStorefrontProductRead(t *testing.T) {
	// GET /store/:id/product/:key reads the listing keyed by the product id. A
	// second listing that shares the slug and sorts first must not win.
	c := cat(store.Listings{
		"aaa":    store.Listing{Slug: "tee", Name: strp("Other"), Price: cents(100)},
		"prod_t": store.Listing{Slug: "tee", Name: strp("Tee"), Price: cents(2500)},
	})
	for _, it := range []checkoutSessionItem{{ProductId: "prod_t"}, {ID: "prod_t"}} {
		if _, amt, ok := catalogPrice(c, it); !ok || amt != 2500 {
			t.Fatalf("%+v: got %d %v, want the storefront's 2500", it, amt, ok)
		}
	}
}

func TestCatalogPrice_ByProductId(t *testing.T) {
	name, amt, ok := catalogPrice(cat(listings()), checkoutSessionItem{ProductId: "prod_tshirt", Quantity: 1})
	if !ok || amt != 2500 || name != "Classic Tee" {
		t.Fatalf("productId lookup: got (%q,%d,%v), want (Classic Tee,2500,true)", name, amt, ok)
	}
}

func TestCatalogPrice_BySlugAndSku(t *testing.T) {
	if _, amt, ok := catalogPrice(cat(listings()), checkoutSessionItem{ProductSlug: "classic-tee"}); !ok || amt != 2500 {
		t.Fatalf("slug lookup failed: %d %v", amt, ok)
	}
	if _, amt, ok := catalogPrice(cat(listings()), checkoutSessionItem{VariantSku: "TEE-BLK-L"}); !ok || amt != 2500 {
		t.Fatalf("sku lookup failed: %d %v", amt, ok)
	}
}

func TestCatalogPrice_ServerAuthoritative_IgnoresClientUnitPrice(t *testing.T) {
	// A shopper who submits a bogus UnitPrice still gets the real listing price.
	_, amt, ok := catalogPrice(cat(listings()), checkoutSessionItem{ProductId: "prod_tshirt", UnitPrice: 0.01})
	if !ok || amt != 2500 {
		t.Fatalf("client UnitPrice must be ignored: got %d", amt)
	}
}

func TestCatalogPrice_HiddenRejected(t *testing.T) {
	if _, _, ok := catalogPrice(cat(listings()), checkoutSessionItem{ProductSlug: "secret"}); ok {
		t.Fatal("hidden listing must not be sellable")
	}
}

func TestCatalogPrice_NoPriceRejected(t *testing.T) {
	if _, _, ok := catalogPrice(cat(listings()), checkoutSessionItem{ProductSlug: "coming-soon"}); ok {
		t.Fatal("listing without a price must not be sellable")
	}
}

func TestCatalogPrice_UnknownRejected(t *testing.T) {
	if _, _, ok := catalogPrice(cat(listings()), checkoutSessionItem{ProductSlug: "does-not-exist"}); ok {
		t.Fatal("unknown catalog ref must be rejected (not silently mispriced)")
	}
	if _, _, ok := catalogPrice(orgCatalog{}, checkoutSessionItem{ProductId: "x"}); ok {
		t.Fatal("nil catalog must reject")
	}
}

func TestHasCatalogRef(t *testing.T) {
	if hasCatalogRef(checkoutSessionItem{Hat: checkoutSessionHat{Text: "hi"}}) {
		t.Fatal("pure hat item must not be a catalog ref (legacy pricing path)")
	}
	if !hasCatalogRef(checkoutSessionItem{ProductSlug: "classic-tee"}) {
		t.Fatal("slug item must be a catalog ref")
	}
}
