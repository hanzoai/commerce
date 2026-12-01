// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hanzoai/money"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/db"
	"github.com/hanzoai/commerce/models/applicationmethod"
	"github.com/hanzoai/commerce/models/fulfillmentmodel"
	"github.com/hanzoai/commerce/models/geozone"
	"github.com/hanzoai/commerce/models/inventory"
	"github.com/hanzoai/commerce/models/inventorylevel"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/price"
	"github.com/hanzoai/commerce/models/pricelist"
	"github.com/hanzoai/commerce/models/promotion"
	"github.com/hanzoai/commerce/models/refund"
	"github.com/hanzoai/commerce/models/region"
	"github.com/hanzoai/commerce/models/shippingoption"
	"github.com/hanzoai/commerce/models/taxrate"
	"github.com/hanzoai/commerce/models/taxregion"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/models/variant"
	"github.com/hanzoai/commerce/models/variantinventorylink"
	"github.com/hanzoai/commerce/payment/processor"
	"github.com/hanzoai/commerce/util/test/ae"
)

// card is a processor whose payments clear, recording every call. It is the
// repository's usual test processor: the interface embedded, only what the test
// needs implemented. It never touches a card network. It answers the way the real
// processors do: a decline is (result, *processor.Answer), an SCA challenge is
// (result, *processor.ActionRequired), an unreachable network is a plain error.
type card struct {
	processor.PaymentProcessor

	mu       sync.Mutex
	mode     string // Authorize: "", "decline", "action", "down", "empty", "processing", "processing-cached"
	capMode  string // Capture: "", "lost" (taken, answer lost), "refused"
	refMode  string // Refund: "", "decline", "down", "empty"
	delay    time.Duration
	shape    string // "", "paypal" (order id vs authorization id), "stripe" (raw intent statuses)
	voidMode string // CancelAuthorization: "", "refuse" (answered), "down" (unanswered)

	auths     []processor.PaymentRequest
	authByKey map[string]string
	capCalls  int
	captured  map[string]bool
	captures  []capture
	refCalls  int
	refunds   []processor.RefundRequest
	refunded  map[string]*processor.RefundResult
	voids     []string
	txDown    int // Captured fails this many more times
	voided    map[string]bool
	cached    map[string]*processor.PaymentResult // "processing-cached": the answer a key got first
	pending   map[string]bool                     // authorizations the processor has not decided
}

type capture struct {
	ID       string
	Cents    int64
	Currency string
}

func (*card) Type() processor.ProcessorType    { return processor.Square }
func (*card) IsAvailable(context.Context) bool { return true }

// IdempotentAuthorize is processor.AuthorizeIdempotent: Authorize below answers the
// same key with the same payment.
func (*card) IdempotentAuthorize() bool { return true }
func (*card) SupportedCurrencies() []currency.Type {
	return []currency.Type{currency.EUR, currency.GBP}
}

func (c *card) Authorize(_ context.Context, r processor.PaymentRequest) (*processor.PaymentResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.auths = append(c.auths, r)
	switch c.mode {
	case "decline":
		err := &processor.Answer{Err: errors.New("card declined")}
		return &processor.PaymentResult{Success: false, Error: err, ErrorMessage: err.Error()}, err
	case "action":
		err := &processor.ActionRequired{ID: "pi_1", ClientSecret: "cs_1"}
		return &processor.PaymentResult{Success: false, Status: "requires_action", Error: err}, err
	case "down":
		return nil, errors.New("connection reset")
	case "empty":
		return nil, nil
	case "processing":
		// Stripe's unfinished intent: not a success, not an answered refusal.
		return &processor.PaymentResult{Success: false, Status: "processing"}, nil
	case "processing-cached":
		// Stripe's unfinished intent, with its id, answered the same way to the same
		// key for as long as the key lives, whatever became of the intent since.
		if prior, ok := c.cached[r.IdempotencyKey]; ok {
			cp := *prior
			return &cp, nil
		}
		if c.cached == nil {
			c.cached, c.pending = map[string]*processor.PaymentResult{}, map[string]bool{}
		}
		id := fmt.Sprintf("pi_%d", len(c.cached)+1)
		c.pending[id] = true
		c.cached[r.IdempotencyKey] = &processor.PaymentResult{Success: false, TransactionID: id, ProcessorRef: id, Status: "processing"}
		cp := *c.cached[r.IdempotencyKey]
		return &cp, nil
	}
	// A processor honours the idempotency key: the same key is the same payment.
	if c.authByKey == nil {
		c.authByKey = map[string]string{}
	}
	id, ok := c.authByKey[r.IdempotencyKey]
	if !ok {
		id = fmt.Sprintf("auth_%d", len(c.authByKey)+1)
		if c.shape == "paypal" {
			id = fmt.Sprintf("%d", len(c.authByKey)+1)
		}
		c.authByKey[r.IdempotencyKey] = id
	}
	if c.shape == "paypal" {
		// PayPal: TransactionID is the ORDER id, ProcessorRef the authorization id,
		// which is what Capture takes.
		return &processor.PaymentResult{Success: true, TransactionID: "ORDER-" + id, ProcessorRef: "AUTH-" + id, Status: "COMPLETED"}, nil
	}
	return &processor.PaymentResult{Success: true, TransactionID: id, Status: "authorized"}, nil
}

func (c *card) Capture(_ context.Context, id string, amount money.Amount) (*processor.PaymentResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.capCalls++
	if c.captured == nil {
		c.captured = map[string]bool{}
	}
	if c.shape == "paypal" && !strings.HasPrefix(id, "AUTH-") {
		err := &processor.Answer{Err: errors.New("INVALID_RESOURCE_ID: capture takes the authorization id")}
		return &processor.PaymentResult{Success: false, Error: err}, err
	}
	if c.capMode == "processing" {
		return &processor.PaymentResult{Success: false, Status: "processing"}, nil
	}
	if c.pending[id] {
		// An authorization still being decided cannot be captured.
		err := &processor.Answer{Err: errors.New("the intent is not capturable yet")}
		return &processor.PaymentResult{Success: false, Error: err}, err
	}
	if c.captured[id] {
		// A second capture of one authorization is refused, and the refusal is an
		// answer: nothing more was taken, and the first capture stands.
		err := &processor.Answer{Err: errors.New("payment already captured")}
		return &processor.PaymentResult{Success: false, Error: err}, err
	}
	if c.capMode == "refused" {
		err := &processor.Answer{Err: errors.New("authorization expired")}
		return &processor.PaymentResult{Success: false, Error: err}, err
	}
	c.captured[id] = true
	c.captures = append(c.captures, capture{ID: id, Cents: amount.Minor().Int64(), Currency: amount.Currency().Code})
	if c.capMode == "lost" {
		return nil, errors.New("timeout waiting for the capture answer")
	}
	return &processor.PaymentResult{Success: true, TransactionID: id, Status: "captured"}, nil
}

func (c *card) GetTransaction(_ context.Context, id string) (*processor.Transaction, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := "APPROVED"
	switch {
	case c.shape == "paypal" && strings.HasPrefix(id, "ORDER-"):
		st = "COMPLETED" // an authorized PayPal order reads COMPLETED
	case c.voided[id]:
		st = "CANCELED"
	case c.shape == "stripe" && c.captured[id]:
		st = "succeeded"
	case c.shape == "stripe":
		st = "requires_capture"
	case c.captured[id]:
		st = "COMPLETED"
	}
	return &processor.Transaction{ID: id, Status: st}, nil
}

// Captured is the CaptureReader contract: from the processor's own statuses.
func (c *card) Captured(_ context.Context, id string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.txDown > 0 {
		c.txDown--
		return false, errors.New("lookup failed")
	}
	return c.captured[id], nil
}

// Authorization is the AuthorizationReader contract: where the authorization
// stands, from the processor's own state.
func (c *card) Authorization(_ context.Context, id string) (processor.AuthState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.voided[id]:
		return processor.AuthOver, nil
	case c.captured[id]:
		return processor.AuthCaptured, nil
	case c.pending[id]:
		return processor.AuthPending, nil
	}
	return processor.AuthHeld, nil
}

// decide ends the processor's undecided state of an authorization: it is held
// (capturable) or, when over, canceled.
func (c *card) decide(id string, held bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pending, id)
	if !held {
		if c.voided == nil {
			c.voided = map[string]bool{}
		}
		c.voided[id] = true
	}
}

func (c *card) CancelAuthorization(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.voids = append(c.voids, id)
	switch c.voidMode {
	case "refuse":
		return &processor.Answer{Err: errors.New("authorization cannot be voided")}
	case "down":
		return errors.New("connection reset")
	}
	if c.voided == nil {
		c.voided = map[string]bool{}
	}
	c.voided[id] = true
	return nil
}

// Refund de-duplicates on the idempotency key, as a real processor does, and
// counts every call that reaches it.
func (c *card) Refund(_ context.Context, r processor.RefundRequest) (*processor.RefundResult, error) {
	c.mu.Lock()
	delay := c.delay
	c.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refCalls++
	switch c.refMode {
	case "decline":
		err := &processor.Answer{Err: errors.New("refund refused")}
		return &processor.RefundResult{Success: false, Error: err}, err
	case "down":
		return nil, errors.New("connection reset")
	case "empty":
		return nil, nil
	}
	if c.refunded == nil {
		c.refunded = map[string]*processor.RefundResult{}
	}
	if prior, ok := c.refunded[r.IdempotencyKey]; ok {
		return prior, nil
	}
	c.refunds = append(c.refunds, r)
	res := &processor.RefundResult{Success: true, RefundID: fmt.Sprintf("re_%d", len(c.refunds)), ProcessorRef: fmt.Sprintf("re_%d", len(c.refunds))}
	c.refunded[r.IdempotencyKey] = res
	return res, nil
}

func (c *card) setMode(m string) { c.mu.Lock(); c.mode = m; c.mu.Unlock() }
func (c *card) setCap(m string)  { c.mu.Lock(); c.capMode = m; c.mu.Unlock() }
func (c *card) setRef(m string)  { c.mu.Lock(); c.refMode = m; c.mu.Unlock() }
func (c *card) authCount() int   { c.mu.Lock(); defer c.mu.Unlock(); return len(c.auths) }
func (c *card) capCount() int    { c.mu.Lock(); defer c.mu.Unlock(); return c.capCalls }
func (c *card) refundCalls() int { c.mu.Lock(); defer c.mu.Unlock(); return c.refCalls }
func (c *card) voidCount() int   { c.mu.Lock(); defer c.mu.Unlock(); return len(c.voids) }

// shop is a seeded EUR-merchant store: a EUR market that includes tax, a
// EUR market that adds it, a GBP market that owes none, and one region that
// states no currency.
type shop struct {
	t    *testing.T
	ctx  context.Context
	org  *organization.Organization
	db   *datastore.Datastore
	card *card
	svc  *Service

	varA, varB, varUSD     string
	itemA, itemB           string
	optEU, optUK           string
	addrFR, addrDE, addrGB Address
}

const loc = "loc-a"

func newShop(t *testing.T) *shop {
	t.Helper()
	ctx := ae.NewContext()
	t.Cleanup(ctx.Close)

	name := "retail-" + strings.ToLower(strings.NewReplacer("/", "-", " ", "-").Replace(t.Name()))
	org := &organization.Organization{Name: name}
	c := &card{}
	s := &shop{
		t: t, ctx: ctx, org: org, card: c,
		db:  datastore.NewNamespaced(org.Namespaced(ctx)),
		svc: &Service{Processor: c},
	}
	s.addrFR = Address{Name: "A Buyer", Line1: "1 Rue de Rivoli", City: "Paris", PostalCode: "75001", Country: "FR"}
	s.addrDE = Address{Name: "A Buyer", Line1: "1 Unter den Linden", City: "Berlin", PostalCode: "10117", Country: "DE"}
	s.addrGB = Address{Name: "A Buyer", Line1: "1 High Street", City: "London", PostalCode: "N1 1AA", Country: "GB"}

	// Markets.
	s.region("EU France", "eur", true, true, "FR")
	s.region("EU Germany", "eur", true, false, "DE")
	s.region("UK", "gbp", false, false, "GB")
	s.region("Nowhere", "", false, false, "IT")

	// Tax.
	s.tax("FR", 0.20)
	s.tax("DE", 0.19)

	// Catalog: two variants priced in EUR and GBP, one priced only in USD.
	s.varA, s.itemA = s.sku("Striped tee", "ST-TEE-1", 10000, 8500, 10)
	s.varB, s.itemB = s.sku("Logo cap", "ST-CAP-1", 2500, 2100, 5)
	s.varUSD, _ = s.sku("US only", "CD-USD-1", 0, 0, 5)
	s.priceRow(s.varUSD, "usd", 9900, "")

	// Shipping: a flat option for the euro zone and one for the UK.
	s.optEU = s.shipping("Standard EU", "zone-eu", "eur", 1200, "FR", "DE")
	s.optUK = s.shipping("Standard UK", "zone-uk", "gbp", 1000, "GB")

	// Promotion: 10% off items.
	p := promotion.New(s.db)
	p.Code, p.Status = "SPRING10", "active"
	s.create(p)
	am := applicationmethod.New(s.db)
	am.PromotionId, am.Type, am.Value, am.TargetType, am.Allocation = p.Id(), "percentage", 1000, "items", "each"
	s.create(am)
	return s
}

func (s *shop) create(m interface{ Create() error }) {
	s.t.Helper()
	if err := m.Create(); err != nil {
		s.t.Fatalf("seed: %v", err)
	}
}

func (s *shop) region(name, cur string, autoTax, inclusive bool, countries ...string) {
	r := region.New(s.db)
	r.Name, r.CurrencyCode, r.AutomaticTaxes, r.TaxInclusiveEnabled = name, cur, autoTax, inclusive
	for _, c := range countries {
		r.Countries = append(r.Countries, region.Country{ISO2: c})
	}
	s.create(r)
}

func (s *shop) tax(country string, rate float64) {
	tr := taxregion.New(s.db)
	tr.CountryCode = country
	s.create(tr)
	r := taxrate.New(s.db)
	r.TaxRegionId, r.Rate, r.IsDefault = tr.Id(), rate, true
	s.create(r)
}

func (s *shop) priceRow(owner, cur string, cents int64, list string) {
	p := price.New(s.db)
	p.PriceSetId, p.CurrencyCode, p.Amount, p.PriceListId = owner, cur, currency.Cents(cents), list
	s.create(p)
}

// sku seeds a variant with its prices, an inventory item, the link between them
// and stock of it at loc.
func (s *shop) sku(name, sku string, eur, gbp int64, stock int) (variantID, itemID string) {
	v := variant.New(s.db)
	v.ProductId, v.SKU, v.Name, v.Available = "prod-"+sku, sku, name, true
	s.create(v)
	if eur > 0 {
		s.priceRow(v.Id(), "eur", eur, "")
	}
	if gbp > 0 {
		s.priceRow(v.Id(), "gbp", gbp, "")
	}
	it := inventory.New(s.db)
	it.SKU, it.Title, it.RequiresShipping = sku, name, true
	s.create(it)
	link := variantinventorylink.New(s.db)
	link.VariantId, link.InventoryItemId = v.Id(), it.Id()
	s.create(link)
	lv := inventorylevel.New(s.db)
	lv.InventoryItemId, lv.LocationId, lv.StockedQuantity = it.Id(), loc, stock
	s.create(lv)
	return v.Id(), it.Id()
}

func (s *shop) shipping(name, zone, cur string, cents int64, countries ...string) string {
	for _, c := range countries {
		z := geozone.New(s.db)
		z.Type, z.CountryCode, z.ServiceZoneId = "country", c, zone
		s.create(z)
	}
	so := shippingoption.New(s.db)
	so.Name, so.PriceType, so.ServiceZoneId = name, shippingoption.FlatRate, zone
	s.create(so)
	s.priceRow(so.Id(), cur, cents, "")
	return so.Id()
}

// stock reads the stocked and reserved quantity of an item at loc.
func (s *shop) stock(item string) (stocked, reserved int) {
	s.t.Helper()
	lv := inventorylevel.New(s.db)
	ok, err := lv.Query().Filter("InventoryItemId=", item).Filter("LocationId=", loc).Get()
	if err != nil || !ok {
		s.t.Fatalf("level of %s: %v %v", item, ok, err)
	}
	return lv.StockedQuantity, lv.ReservedQuantity
}

func (s *shop) quoteIn(lines ...Line) QuoteIn {
	return QuoteIn{Lines: lines, ShippingAddress: s.addrFR, ShippingOptionID: s.optEU}
}

func (s *shop) placeIn(key string, lines ...Line) PlaceIn {
	return PlaceIn{
		QuoteIn:        s.quoteIn(lines...),
		Customer:       Customer{UserID: "u1", Email: "buyer@example.com"},
		Payment:        PaymentIn{Token: "tok_ok"},
		IdempotencyKey: key,
	}
}

func (s *shop) place(key string, lines ...Line) (*Order, error) {
	return s.svc.PlaceOrder(s.ctx, s.org, s.placeIn(key, lines...))
}

func (s *shop) mustPlace(key string, lines ...Line) *Order {
	s.t.Helper()
	o, err := s.place(key, lines...)
	if err != nil {
		s.t.Fatalf("place %s: %v", key, err)
	}
	return o
}

// cart is two tees and one cap: EUR 200.00 + 25.00.
func (s *shop) cart() []Line {
	return []Line{{VariantID: s.varA, Quantity: 2}, {VariantID: s.varB, Quantity: 1}}
}

// A cart of several items, priced for a tax-inclusive euro market: every amount
// is the server's, each line keeps its own tax and the totals add up.
func TestQuoteMultiItemEURTotals(t *testing.T) {
	s := newShop(t)
	q, err := s.svc.Quote(s.ctx, s.org, s.quoteIn(s.cart()...))
	if err != nil {
		t.Fatal(err)
	}
	if q.Currency != "EUR" || !q.TaxInclusive || q.Country != "FR" {
		t.Fatalf("market = %s inclusive=%v country=%s", q.Currency, q.TaxInclusive, q.Country)
	}
	if len(q.Lines) != 2 {
		t.Fatalf("%d lines", len(q.Lines))
	}
	a, b := q.Lines[0], q.Lines[1]
	// 20000 incl. 20%: tax is 20000 x 0.2 / 1.2 = 3333.33 -> 3333. 2500: 416.67 -> 417.
	if a.UnitCents != 10000 || a.ListCents != 20000 || a.TaxCents != 3333 || a.TotalCents != 20000 || a.TaxRate != 0.2 {
		t.Fatalf("line a = %+v", a)
	}
	if b.UnitCents != 2500 || b.ListCents != 2500 || b.TaxCents != 417 || b.TotalCents != 2500 {
		t.Fatalf("line b = %+v", b)
	}
	// Shipping 1200 incl. 20%: 200 of it is tax.
	if q.Shipping.PriceCents != 1200 || q.Shipping.TaxCents != 200 {
		t.Fatalf("shipping = %+v", q.Shipping)
	}
	if q.SubtotalCents != 22500 || q.DiscountCents != 0 || q.ShippingCents != 1200 || q.TaxCents != 3950 || q.TotalCents != 23700 {
		t.Fatalf("totals = %+v", q)
	}
}

// A market that adds tax adds it per line and on shipping, and the country picks
// the market and its currency.
func TestQuoteTaxExclusiveAndPerMarketCurrency(t *testing.T) {
	s := newShop(t)

	de := QuoteIn{Lines: []Line{{VariantID: s.varA, Quantity: 1}}, ShippingAddress: s.addrDE, ShippingOptionID: s.optEU}
	q, err := s.svc.Quote(s.ctx, s.org, de)
	if err != nil {
		t.Fatal(err)
	}
	// 10000 + 19% = 1900; shipping 1200 + 19% = 228.
	if q.Currency != "EUR" || q.TaxInclusive || q.Lines[0].TaxCents != 1900 || q.Shipping.TaxCents != 228 || q.TotalCents != 10000+1200+1900+228 {
		t.Fatalf("de = %+v", q)
	}

	gb := QuoteIn{Lines: []Line{{VariantID: s.varA, Quantity: 2}}, ShippingAddress: s.addrGB, ShippingOptionID: s.optUK}
	q, err = s.svc.Quote(s.ctx, s.org, gb)
	if err != nil {
		t.Fatal(err)
	}
	// Sterling, from the variant's own GBP price; the market owes no tax.
	if q.Currency != "GBP" || q.Lines[0].UnitCents != 8500 || q.TaxCents != 0 || q.TotalCents != 17000+1000 {
		t.Fatalf("gb = %+v", q)
	}
}

// Currency comes from the market and is never defaulted: a market with none, a
// destination with no market and a variant priced only in another currency are
// all errors, never USD.
func TestMissingCurrencyIsAnError(t *testing.T) {
	s := newShop(t)

	it := s.quoteIn(Line{VariantID: s.varA, Quantity: 1})
	it.ShippingAddress.Country = "IT"
	if _, err := s.svc.Quote(s.ctx, s.org, it); !errors.Is(err, ErrNoCurrency) {
		t.Fatalf("a region with no currency: %v, want ErrNoCurrency", err)
	}

	jp := s.quoteIn(Line{VariantID: s.varA, Quantity: 1})
	jp.ShippingAddress.Country = "JP"
	if _, err := s.svc.Quote(s.ctx, s.org, jp); !errors.Is(err, ErrNoMarket) {
		t.Fatalf("a country no region lists: %v, want ErrNoMarket", err)
	}

	// The variant has a USD price and the market is EUR: no conversion, no fallback.
	if _, err := s.svc.Quote(s.ctx, s.org, s.quoteIn(Line{VariantID: s.varUSD, Quantity: 1})); !errors.Is(err, ErrNoPrice) {
		t.Fatalf("a variant with only a USD price in a EUR market: %v, want ErrNoPrice", err)
	}

	// And an order cannot be placed without one.
	in := s.placeIn("k-none", Line{VariantID: s.varA, Quantity: 1})
	in.ShippingAddress.Country = "IT"
	if _, err := s.svc.PlaceOrder(s.ctx, s.org, in); !errors.Is(err, ErrNoCurrency) {
		t.Fatalf("place with no currency: %v, want ErrNoCurrency", err)
	}
	if n := s.card.authCount(); n != 0 {
		t.Fatalf("%d authorizations for a market with no currency", n)
	}
}

// Promotions take their percent off the lines, and the totals still add up.
func TestPromotionDiscountsLines(t *testing.T) {
	s := newShop(t)
	in := s.quoteIn(s.cart()...)
	in.PromoCodes = []string{"SPRING10"}
	q, err := s.svc.Quote(s.ctx, s.org, in)
	if err != nil {
		t.Fatal(err)
	}
	// 10% of 20000 and of 2500.
	if q.Lines[0].DiscountCents != 2000 || q.Lines[1].DiscountCents != 250 || q.DiscountCents != 2250 {
		t.Fatalf("discounts = %d %d total %d", q.Lines[0].DiscountCents, q.Lines[1].DiscountCents, q.DiscountCents)
	}
	if len(q.Promotions) != 1 || q.Promotions[0].Code != "SPRING10" || q.Promotions[0].DiscountCents != 2250 {
		t.Fatalf("promotions = %+v", q.Promotions)
	}
	// Tax is on what is left: 18000 -> 3000, 2250 -> 375, shipping 200.
	if q.Lines[0].TaxCents != 3000 || q.Lines[1].TaxCents != 375 || q.TaxCents != 3575 {
		t.Fatalf("tax = %d %d total %d", q.Lines[0].TaxCents, q.Lines[1].TaxCents, q.TaxCents)
	}
	if q.TotalCents != 22500-2250+1200 {
		t.Fatalf("total = %d", q.TotalCents)
	}

	in.PromoCodes = []string{"NOSUCH"}
	if _, err := s.svc.Quote(s.ctx, s.org, in); !errors.Is(err, ErrPromotion) {
		t.Fatalf("an unknown code: %v, want ErrPromotion", err)
	}
}

// A price list that is active overrides the base price; one that is not does not.
func TestPriceListOverridesWhileActive(t *testing.T) {
	s := newShop(t)
	on := pricelist.New(s.db)
	on.Title, on.Status = "Sale", "active"
	s.create(on)
	off := pricelist.New(s.db)
	off.Title, off.Status = "Draft", "draft"
	s.create(off)
	s.priceRow(s.varA, "eur", 9000, on.Id())
	s.priceRow(s.varA, "eur", 1, off.Id())

	q, err := s.svc.Quote(s.ctx, s.org, s.quoteIn(Line{VariantID: s.varA, Quantity: 1}))
	if err != nil {
		t.Fatal(err)
	}
	if q.Lines[0].UnitCents != 9000 {
		t.Fatalf("unit = %d, want the active list's 9000", q.Lines[0].UnitCents)
	}
}

// Placing an order takes the total the server priced, once: replaying the key
// answers the same order and neither holds stock nor takes payment again.
func TestReplayReturnsTheSameOrderWithoutDoubleReserve(t *testing.T) {
	s := newShop(t)

	first := s.mustPlace("k-1", s.cart()...)
	if first.PaymentStatus != PayPaid || first.TotalCents != 23700 || first.CapturedCents != 23700 || first.Currency != "EUR" {
		t.Fatalf("order = %+v", first)
	}
	if stocked, reserved := s.stock(s.itemA); stocked != 10 || reserved != 2 {
		t.Fatalf("tee stock = %d stocked %d reserved, want 10 and 2", stocked, reserved)
	}
	if len(s.card.captures) != 1 || s.card.captures[0].Cents != 23700 || s.card.captures[0].Currency != "EUR" {
		t.Fatalf("captures = %+v", s.card.captures)
	}
	if s.card.auths[0].IdempotencyKey == "" || s.card.auths[0].Currency != currency.EUR || s.card.auths[0].Amount != 23700 {
		t.Fatalf("authorization = %+v", s.card.auths[0])
	}

	for i := 0; i < 3; i++ {
		again, err := s.place("k-1", s.cart()...)
		if err != nil {
			t.Fatalf("replay %d: %v", i, err)
		}
		if again.ID != first.ID || again.TotalCents != first.TotalCents {
			t.Fatalf("replay %d answered %s, want %s", i, again.ID, first.ID)
		}
	}
	if n := s.card.authCount(); n != 1 {
		t.Fatalf("%d authorizations, want 1", n)
	}
	if _, reserved := s.stock(s.itemA); reserved != 2 {
		t.Fatalf("reserved = %d after replays, want 2", reserved)
	}

	// The same key for another cart is another request, refused.
	if _, err := s.place("k-1", Line{VariantID: s.varA, Quantity: 1}); !errors.Is(err, ErrKeyReused) {
		t.Fatalf("same key, other cart: %v, want ErrKeyReused", err)
	}
}

// The total the buyer was shown binds the order.
func TestExpectedTotalMustMatch(t *testing.T) {
	s := newShop(t)
	in := s.placeIn("k-price", s.cart()...)
	in.ExpectedTotalCents = i64(23699)
	if _, err := s.svc.PlaceOrder(s.ctx, s.org, in); !errors.Is(err, ErrPriceChanged) {
		t.Fatalf("a stale total: %v, want ErrPriceChanged", err)
	}
	if _, reserved := s.stock(s.itemA); reserved != 0 || s.card.authCount() != 0 {
		t.Fatal("a refused order held stock or took payment")
	}
	in.ExpectedTotalCents = i64(23700)
	if _, err := s.svc.PlaceOrder(s.ctx, s.org, in); err != nil {
		t.Fatalf("the right total: %v", err)
	}
}

// What the stock cannot cover is refused, and nothing is held or charged.
func TestOutOfStockIsRefused(t *testing.T) {
	s := newShop(t)
	_, err := s.place("k-oos", Line{VariantID: s.varB, Quantity: 6}) // 5 in stock
	if !errors.Is(err, ErrOutOfStock) {
		t.Fatalf("6 of 5: %v, want ErrOutOfStock", err)
	}
	if stocked, reserved := s.stock(s.itemB); stocked != 5 || reserved != 0 {
		t.Fatalf("stock = %d/%d", stocked, reserved)
	}
	if s.card.authCount() != 0 {
		t.Fatal("a payment was taken for stock that is not there")
	}
	// The key was not burned: a cart that fits places under it.
	if _, err := s.place("k-oos", Line{VariantID: s.varB, Quantity: 5}); err != nil {
		t.Fatalf("a fitting cart under the same key: %v", err)
	}
	if _, err := s.place("k-oos-2", Line{VariantID: s.varB, Quantity: 1}); !errors.Is(err, ErrOutOfStock) {
		t.Fatalf("the last unit sold twice: %v", err)
	}
}

// Orders racing for the last units cannot all have them: the stock is held by
// swaps, so exactly as many succeed as there are units, and the rest are refused.
func TestRacingOrdersCannotOversell(t *testing.T) {
	s := newShop(t)
	const buyers = 8
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		won  int
		oos  int
		rest []error
	)
	for i := 0; i < buyers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Five caps in stock, one asked for by each of eight buyers.
			_, err := s.place(fmt.Sprintf("race-%d", i), Line{VariantID: s.varB, Quantity: 1})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case errors.Is(err, ErrOutOfStock):
				oos++
			default:
				rest = append(rest, err)
			}
		}(i)
	}
	wg.Wait()
	if len(rest) > 0 {
		t.Fatalf("unexpected errors: %v", rest)
	}
	if won != 5 || oos != buyers-5 {
		t.Fatalf("%d won and %d refused, want 5 and %d", won, oos, buyers-5)
	}
	if stocked, reserved := s.stock(s.itemB); stocked != 5 || reserved != 5 {
		t.Fatalf("stock = %d stocked %d reserved, want 5 and 5", stocked, reserved)
	}
	if n := s.card.authCount(); n != 5 {
		t.Fatalf("%d payments authorized, want 5", n)
	}
}

// A payment the processor refuses cancels the order and gives the stock back,
// and the same key answers the same refusal without asking the processor again.
func TestDeclinedPaymentReleasesStock(t *testing.T) {
	s := newShop(t)
	s.card.setMode("decline")

	o, err := s.place("k-decl", s.cart()...)
	if !errors.Is(err, ErrPaymentDeclined) {
		t.Fatalf("declined card: %v, want ErrPaymentDeclined", err)
	}
	if o == nil || o.Status != StatusCancelled || o.PaymentStatus != PayFailed {
		t.Fatalf("order = %+v", o)
	}
	if _, reserved := s.stock(s.itemA); reserved != 0 {
		t.Fatalf("reserved = %d after a declined payment", reserved)
	}

	s.card.setMode("")
	again, err := s.place("k-decl", s.cart()...)
	if !errors.Is(err, ErrPaymentDeclined) || again == nil || again.ID != o.ID {
		t.Fatalf("replay = %v %v", again, err)
	}
	if s.card.authCount() != 1 {
		t.Fatalf("%d authorizations, want 1", s.card.authCount())
	}
	// A new key is a new attempt, and it can succeed.
	if _, err := s.place("k-decl-2", s.cart()...); err != nil {
		t.Fatalf("a new attempt: %v", err)
	}
}

// A payment that needs the buyer (SCA, 3-D Secure) is not something this core can
// run: the order is cancelled, the stock freed, and the refusal says why.
func TestActionRequiredPaymentIsRefused(t *testing.T) {
	s := newShop(t)
	s.card.setMode("action")
	if _, err := s.place("k-sca", s.cart()...); !errors.Is(err, ErrPaymentActionRequired) {
		t.Fatalf("an SCA challenge: %v, want ErrPaymentActionRequired", err)
	}
	if _, reserved := s.stock(s.itemA); reserved != 0 {
		t.Fatalf("reserved = %d", reserved)
	}
}

// A processor that cannot be reached leaves the order open and the stock held;
// the same request resumes it (see TestUnknownOutcomeResumesAtOnce).
func TestUnreachableProcessorLeavesOrderOpen(t *testing.T) {
	s := newShop(t)
	s.card.setMode("down")
	if _, err := s.place("k-down", s.cart()...); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("a processor that is down: %v, want ErrPaymentUnknown", err)
	}
	if _, reserved := s.stock(s.itemA); reserved != 2 {
		t.Fatalf("reserved = %d: stock must stay held while the outcome is unknown", reserved)
	}
}

func i64(v int64) *int64 { return &v }

// A total of zero binds like any other: an order expected to be free is refused
// when it is not.
func TestExpectedTotalZeroBinds(t *testing.T) {
	s := newShop(t)
	in := s.placeIn("k-zero", s.cart()...)
	in.ExpectedTotalCents = i64(0)
	if _, err := s.svc.PlaceOrder(s.ctx, s.org, in); !errors.Is(err, ErrPriceChanged) {
		t.Fatalf("a zero total expected of a 23700 order: %v, want ErrPriceChanged", err)
	}
}

// A shipment is a subset of the quantities ordered; stock leaves when it ships,
// the order is partially fulfilled until everything has, and repeating a shipment
// changes nothing.
func TestPartialFulfilment(t *testing.T) {
	s := newShop(t)
	o := s.mustPlace("k-ful", s.cart()...)
	la, lb := o.Lines[0].LineID, o.Lines[1].LineID

	one, err := s.svc.Fulfil(s.ctx, s.org, FulfilIn{OrderID: o.ID, Key: "ship-1", Items: []FulfilItem{{LineID: la, Quantity: 1}}, TrackingNumber: "TRK1"})
	if err != nil {
		t.Fatal(err)
	}
	if one.FulfilmentStatus != FulfilPartial || one.Status != StatusOpen || one.Lines[0].Fulfilled != 1 || len(one.Fulfilments) != 1 || one.Fulfilments[0].ID == "" {
		t.Fatalf("after one unit: %+v", one)
	}
	if stocked, reserved := s.stock(s.itemA); stocked != 9 || reserved != 1 {
		t.Fatalf("stock after one unit = %d/%d, want 9/1", stocked, reserved)
	}

	// The same shipment again moves nothing.
	again, err := s.svc.Fulfil(s.ctx, s.org, FulfilIn{OrderID: o.ID, Key: "ship-1", Items: []FulfilItem{{LineID: la, Quantity: 1}}, TrackingNumber: "TRK1"})
	if err != nil || len(again.Fulfilments) != 1 || again.Lines[0].Fulfilled != 1 {
		t.Fatalf("replay = %+v %v", again, err)
	}
	if stocked, reserved := s.stock(s.itemA); stocked != 9 || reserved != 1 {
		t.Fatalf("stock after a replay = %d/%d", stocked, reserved)
	}
	if _, err := s.svc.Fulfil(s.ctx, s.org, FulfilIn{OrderID: o.ID, Key: "ship-1", Items: []FulfilItem{{LineID: la, Quantity: 2}}}); !errors.Is(err, ErrKeyReused) {
		t.Fatalf("one key, two shipments: %v, want ErrKeyReused", err)
	}

	// More than is left is refused whole: nothing of it ships.
	if _, err := s.svc.Fulfil(s.ctx, s.org, FulfilIn{OrderID: o.ID, Key: "ship-x", Items: []FulfilItem{{LineID: lb, Quantity: 1}, {LineID: la, Quantity: 2}}}); !errors.Is(err, ErrOverFulfil) {
		t.Fatalf("over-fulfilment: %v, want ErrOverFulfil", err)
	}
	if stocked, _ := s.stock(s.itemB); stocked != 5 {
		t.Fatalf("a refused shipment moved stock: caps = %d", stocked)
	}

	done, err := s.svc.Fulfil(s.ctx, s.org, FulfilIn{OrderID: o.ID, Key: "ship-2", Items: []FulfilItem{{LineID: la, Quantity: 1}, {LineID: lb, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if done.FulfilmentStatus != FulfilAll || done.Status != StatusCompleted || len(done.Fulfilments) != 2 {
		t.Fatalf("after everything: %+v", done)
	}
	if stocked, reserved := s.stock(s.itemA); stocked != 8 || reserved != 0 {
		t.Fatalf("tees = %d/%d, want 8/0", stocked, reserved)
	}
	if stocked, reserved := s.stock(s.itemB); stocked != 4 || reserved != 0 {
		t.Fatalf("caps = %d/%d, want 4/0", stocked, reserved)
	}

	var rows []*fulfillmentmodel.Fulfillment
	if _, err := fulfillmentmodel.Query(s.db).Filter("OrderId=", o.ID).GetAll(&rows); err != nil || len(rows) != 2 {
		t.Fatalf("%d fulfilment records, %v; want 2", len(rows), err)
	}
}

// A refund is bounded by what was captured less what was refunded, and repeating
// one moves no money twice.
func TestRefundIsBoundedByWhatWasCaptured(t *testing.T) {
	s := newShop(t)
	o := s.mustPlace("k-ref", s.cart()...) // 23700 captured

	r1, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "r1", AmountCents: 10000, Reason: "damaged"})
	if err != nil {
		t.Fatal(err)
	}
	if r1.RefundedCents != 10000 || r1.RefundableCents != 13700 || r1.PaymentStatus != PayPartiallyRefunded {
		t.Fatalf("after r1: %+v", r1)
	}
	if len(s.card.refunds) != 1 || s.card.refunds[0].Amount.Minor().Int64() != 10000 || s.card.refunds[0].Amount.Currency().Code != "EUR" || s.card.refunds[0].TransactionID != "auth_1" {
		t.Fatalf("processor refunds = %+v", s.card.refunds)
	}

	// The same refund again is the same refund.
	if again, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "r1", AmountCents: 10000}); err != nil || again.RefundedCents != 10000 || len(again.Refunds) != 1 {
		t.Fatalf("replay = %+v %v", again, err)
	}
	if len(s.card.refunds) != 1 {
		t.Fatalf("%d processor refunds after a replay, want 1", len(s.card.refunds))
	}
	if _, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "r1", AmountCents: 9999}); !errors.Is(err, ErrKeyReused) {
		t.Fatalf("one key, two amounts: %v, want ErrKeyReused", err)
	}

	// One cent over what is left is refused; the exact remainder is not.
	if _, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "r2", AmountCents: 13701}); !errors.Is(err, ErrRefundCap) {
		t.Fatalf("over the cap: %v, want ErrRefundCap", err)
	}
	if len(s.card.refunds) != 1 {
		t.Fatal("a refund over the cap reached the processor")
	}
	r3, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "r3", AmountCents: 13700})
	if err != nil {
		t.Fatal(err)
	}
	if r3.PaymentStatus != PayRefunded || r3.RefundableCents != 0 {
		t.Fatalf("after r3: %+v", r3)
	}
	if _, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "r4", AmountCents: 1}); !errors.Is(err, ErrRefundCap) {
		t.Fatalf("a refund of nothing left: %v, want ErrRefundCap", err)
	}

	var rows []*refund.Refund
	if _, err := refund.Query(s.db).GetAll(&rows); err != nil || len(rows) != 2 {
		t.Fatalf("%d refund records, %v; want 2", len(rows), err)
	}
}

// Refunds racing for what is left cannot all have it.
func TestRacingRefundsCannotExceedTheCap(t *testing.T) {
	s := newShop(t)
	o := s.mustPlace("k-rr", s.cart()...) // 23700

	var wg sync.WaitGroup
	var mu sync.Mutex
	won, capped := 0, 0
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: fmt.Sprintf("rr-%d", i), AmountCents: 8000})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case errors.Is(err, ErrRefundCap):
				capped++
			default:
				t.Errorf("refund %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	// 23700 holds two refunds of 8000, not three.
	if won != 2 || capped != 4 {
		t.Fatalf("%d refunds won and %d were capped, want 2 and 4", won, capped)
	}
	if n := len(s.card.refunds); n != 2 {
		t.Fatalf("%d processor refunds, want 2", n)
	}
}

// Nothing can be shipped or refunded before the payment is taken.
func TestUnpaidOrdersCannotBeShippedOrRefunded(t *testing.T) {
	s := newShop(t)
	s.card.setMode("decline")
	o, _ := s.place("k-unpaid", s.cart()...)
	if o == nil {
		t.Fatal("no order")
	}
	if _, err := s.svc.Fulfil(s.ctx, s.org, FulfilIn{OrderID: o.ID, Key: "f", Items: []FulfilItem{{LineID: "l1", Quantity: 1}}}); !errors.Is(err, ErrNotPaid) {
		t.Fatalf("fulfil: %v, want ErrNotPaid", err)
	}
	if _, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "r", AmountCents: 1}); !errors.Is(err, ErrNotPaid) {
		t.Fatalf("refund: %v, want ErrNotPaid", err)
	}
}

// One organization cannot read, ship or refund another's order, and its stock is
// its own.
func TestTenantBoundary(t *testing.T) {
	a := newShop(t)
	o := a.mustPlace("k-tenant", a.cart()...)

	b := &organization.Organization{Name: a.org.Name + "-other"}
	if got, err := a.svc.Get(a.ctx, a.org, o.ID); err != nil || got.ID != o.ID {
		t.Fatalf("the owner reads its order: %v %v", got, err)
	}
	if _, err := a.svc.Get(a.ctx, b, o.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another organization reads the order: %v, want ErrNotFound", err)
	}
	if _, err := a.svc.Fulfil(a.ctx, b, FulfilIn{OrderID: o.ID, Key: "x", Items: []FulfilItem{{LineID: "l1", Quantity: 1}}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another organization ships the order: %v, want ErrNotFound", err)
	}
	if _, err := a.svc.Refund(a.ctx, b, RefundIn{OrderID: o.ID, Key: "x", AmountCents: 100}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another organization refunds the order: %v, want ErrNotFound", err)
	}
	// It cannot even price against the owner's catalog: it has none.
	if _, err := a.svc.Quote(a.ctx, b, a.quoteIn(a.cart()...)); !errors.Is(err, ErrNoMarket) {
		t.Fatalf("another organization quotes the owner's catalog: %v, want ErrNoMarket", err)
	}
	if a.card.authCount() != 1 || len(a.card.refunds) != 0 {
		t.Fatal("a foreign request reached the processor")
	}
	if _, err := a.svc.Get(a.ctx, nil, o.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no organization: %v, want ErrInvalid", err)
	}
}

// A cart's bounds: no lines, a zero quantity, no key.
func TestInvalidRequestsAreRefused(t *testing.T) {
	s := newShop(t)
	if _, err := s.svc.Quote(s.ctx, s.org, s.quoteIn()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no lines: %v", err)
	}
	if _, err := s.svc.Quote(s.ctx, s.org, s.quoteIn(Line{VariantID: s.varA, Quantity: 0})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero quantity: %v", err)
	}
	if _, err := s.place("", Line{VariantID: s.varA, Quantity: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no idempotency key: %v", err)
	}
	if _, err := s.svc.Quote(s.ctx, s.org, QuoteIn{Lines: []Line{{VariantID: s.varA, Quantity: 1}}, ShippingAddress: s.addrFR}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no shipping option: %v", err)
	}
	if _, err := s.svc.Quote(s.ctx, s.org, QuoteIn{Lines: []Line{{VariantID: s.varA, Quantity: 1}}, ShippingAddress: s.addrFR, ShippingOptionID: s.optUK}); !errors.Is(err, ErrShippingUnavailable) {
		t.Fatalf("a UK option to France: %v, want ErrShippingUnavailable", err)
	}
}

func TestAllocateSharesExactly(t *testing.T) {
	for _, c := range []struct {
		total   int64
		weights []int64
		want    int64
	}{
		{100, []int64{40, 40, 40}, 100},
		{3, []int64{1, 1, 1}, 3},
		{10, []int64{3, 3, 4}, 10},
		{7, []int64{20000, 2500}, 7},
		{1000000, []int64{999999999, 1}, 1000000},
		{500, []int64{100, 100}, 200}, // capped at what there is
	} {
		var sum int64
		for _, a := range allocate(c.total, c.weights) {
			if a < 0 {
				t.Fatalf("allocate(%d, %v) gave a negative share", c.total, c.weights)
			}
			sum += a
		}
		if sum != c.want {
			t.Fatalf("allocate(%d, %v) sums to %d, want %d", c.total, c.weights, sum, c.want)
		}
	}
}

func TestTaxOfRoundsHalfAwayFromZero(t *testing.T) {
	for _, c := range []struct {
		base      int64
		rate      float64
		inclusive bool
		want      int64
	}{
		{20000, 0.2, true, 3333},
		{2500, 0.2, true, 417},
		{1200, 0.2, true, 200},
		{10000, 0.19, false, 1900},
		{1200, 0.19, false, 228},
		{0, 0.2, false, 0},
		{1000, 0, true, 0},
	} {
		if got := taxOf(c.base, c.rate, c.inclusive); got != c.want {
			t.Fatalf("taxOf(%d, %v, %v) = %d, want %d", c.base, c.rate, c.inclusive, got, c.want)
		}
	}
}

// The clock is injectable, so a promotion's window can be tested.
func TestPromotionWindowUsesTheClock(t *testing.T) {
	s := newShop(t)
	p := promotion.New(s.db)
	end := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p.Code, p.Status, p.EndsAt = "OLD", "active", &end
	s.create(p)
	am := applicationmethod.New(s.db)
	am.PromotionId, am.Type, am.Value, am.TargetType = p.Id(), "percentage", 500, "items"
	s.create(am)

	in := s.quoteIn(Line{VariantID: s.varA, Quantity: 1})
	in.PromoCodes = []string{"OLD"}
	s.svc.Now = func() time.Time { return end.Add(time.Hour) }
	if _, err := s.svc.Quote(s.ctx, s.org, in); !errors.Is(err, ErrPromotion) {
		t.Fatalf("an ended promotion: %v, want ErrPromotion", err)
	}
	s.svc.Now = func() time.Time { return end.Add(-time.Hour) }
	if _, err := s.svc.Quote(s.ctx, s.org, in); err != nil {
		t.Fatalf("a promotion inside its window: %v", err)
	}
}

// With per-org stores installed, an organization's records live in ITS store and
// nowhere else: the order is in the owner's file, the other organization's file
// holds none, and reads through the other organization find nothing. This fails
// if the core opens the shared store instead of the organization's own.
func TestOrdersLiveInTheOrganizationsOwnStore(t *testing.T) {
	name := "retail-" + strings.ToLower(strings.NewReplacer("/", "-", " ", "-").Replace(t.Name()))
	stores := map[string]db.DB{}
	for _, ns := range []string{name, name + "-other"} {
		d, err := db.NewSQLiteDB(&db.SQLiteDBConfig{Path: filepath.Join(t.TempDir(), ns+".db"), Config: db.DefaultConfig().SQLite, TenantID: ns, TenantType: "org"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close() })
		stores[ns] = d
	}
	datastore.SetOrgDBResolver(func(ns string) (db.DB, error) {
		if d, ok := stores[ns]; ok {
			return d, nil
		}
		return nil, fmt.Errorf("no store for %q", ns)
	})
	t.Cleanup(func() { datastore.SetOrgDBResolver(nil) })

	a := newShop(t)
	o := a.mustPlace("k-store", a.cart()...)
	other := &organization.Organization{Name: name + "-other"}

	if _, err := a.svc.Get(a.ctx, other, o.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the other organization reads the order: %v, want ErrNotFound", err)
	}
	if _, err := a.svc.Quote(a.ctx, other, a.quoteIn(a.cart()...)); !errors.Is(err, ErrNoMarket) {
		t.Fatalf("the other organization quotes the owner's catalog: %v, want ErrNoMarket", err)
	}

	count := func(ns string) int {
		ds := datastore.NewWithDB((&organization.Organization{Name: ns}).Namespaced(context.Background()), stores[ns])
		var rows []*order.Order
		if _, err := order.Query(ds).GetAll(&rows); err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	if n := count(name); n != 1 {
		t.Fatalf("the owner's store holds %d orders, want 1", n)
	}
	if n := count(name + "-other"); n != 0 {
		t.Fatalf("the other store holds %d orders, want 0", n)
	}
}

// The options that serve a destination are listed priced in the market's currency,
// cheapest first; the UK option does not serve France, and an option whose zone
// covers nothing is left out.
func TestShippingOptionsServeTheDestination(t *testing.T) {
	s := newShop(t)
	cheap := s.shipping("Pickup point", "zone-eu-b", "eur", 400, "FR")
	got, err := s.svc.ShippingOptions(s.ctx, s.org, "fr", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].OptionID != cheap || got[0].PriceCents != 400 || got[1].OptionID != s.optEU || got[1].PriceCents != 1200 {
		t.Fatalf("options = %+v", got)
	}
	uk, err := s.svc.ShippingOptions(s.ctx, s.org, "GB", "", "")
	if err != nil || len(uk) != 1 || uk[0].OptionID != s.optUK {
		t.Fatalf("uk = %+v %v", uk, err)
	}
	if _, err := s.svc.ShippingOptions(s.ctx, s.org, "JP", "", ""); !errors.Is(err, ErrNoMarket) {
		t.Fatalf("no market: %v", err)
	}
}

// One multi-item euro order through the whole core, each step asserted against the
// one before it: quote, place (authorize), capture, a partial shipment, a refund.
// Totals are the server's (tax-inclusive market, shipping taxed), and stock moves
// only when it should: reserved at placement, stocked when shipped.
func TestEndToEndMultiItemEUROrder(t *testing.T) {
	s := newShop(t)
	stockIs := func(step string, tees, teesHeld, caps, capsHeld int) {
		t.Helper()
		if st, r := s.stock(s.itemA); st != tees || r != teesHeld {
			t.Fatalf("%s: tees = %d/%d, want %d/%d", step, st, r, tees, teesHeld)
		}
		if st, r := s.stock(s.itemB); st != caps || r != capsHeld {
			t.Fatalf("%s: caps = %d/%d, want %d/%d", step, st, r, caps, capsHeld)
		}
	}

	// Quote: nothing is reserved by asking.
	q, err := s.svc.Quote(s.ctx, s.org, s.quoteIn(s.cart()...))
	if err != nil {
		t.Fatal(err)
	}
	if q.Currency != "EUR" || q.SubtotalCents != 22500 || q.ShippingCents != 1200 || q.TaxCents != 3950 || q.TotalCents != 23700 {
		t.Fatalf("quote = %+v", q)
	}
	stockIs("after the quote", 10, 0, 5, 0)

	// Place: authorized for the quoted total, captured, stock held.
	in := s.placeIn("k-e2e", s.cart()...)
	in.ExpectedTotalCents = i64(q.TotalCents)
	o, err := s.svc.PlaceOrder(s.ctx, s.org, in)
	if err != nil {
		t.Fatal(err)
	}
	if o.Currency != "EUR" || o.SubtotalCents != 22500 || o.ShippingCents != 1200 || o.TaxCents != 3950 || o.TotalCents != 23700 || !o.TaxInclusive {
		t.Fatalf("order totals = %+v", o)
	}
	if o.PaymentStatus != PayPaid || o.CapturedCents != 23700 || o.RefundableCents != 23700 || o.FulfilmentStatus != FulfilNone || o.Status != StatusOpen {
		t.Fatalf("order after payment = %+v", o)
	}
	if len(s.card.auths) != 1 || int64(s.card.auths[0].Amount) != 23700 || s.card.auths[0].Currency != currency.EUR {
		t.Fatalf("authorizations = %+v", s.card.auths)
	}
	if len(s.card.captures) != 1 || s.card.captures[0].Cents != 23700 || s.card.captures[0].Currency != "EUR" {
		t.Fatalf("captures = %+v", s.card.captures)
	}
	stockIs("after placing", 10, 2, 5, 1)

	// Ship part: one tee. Stock leaves for that unit alone.
	la, lb := o.Lines[0].LineID, o.Lines[1].LineID
	part, err := s.svc.Fulfil(s.ctx, s.org, FulfilIn{OrderID: o.ID, Key: "e2e-ship-1", Items: []FulfilItem{{LineID: la, Quantity: 1}}, TrackingNumber: "TRK-E2E"})
	if err != nil {
		t.Fatal(err)
	}
	if part.FulfilmentStatus != FulfilPartial || part.Status != StatusOpen || part.TotalCents != 23700 || part.TaxCents != 3950 {
		t.Fatalf("after a partial shipment = %+v", part)
	}
	stockIs("after the partial shipment", 9, 1, 5, 1)

	// Refund part of it: the processor is told the amount and currency, and stock does
	// not move (nothing is restocked by a refund).
	ref, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "e2e-ref-1", AmountCents: 10000, Reason: "damaged"})
	if err != nil {
		t.Fatal(err)
	}
	if ref.PaymentStatus != PayPartiallyRefunded || ref.RefundedCents != 10000 || ref.RefundableCents != 13700 || ref.CapturedCents != 23700 {
		t.Fatalf("after the refund = %+v", ref)
	}
	if len(s.card.refunds) != 1 || s.card.refunds[0].Amount.Minor().Int64() != 10000 || s.card.refunds[0].Amount.Currency().Code != "EUR" || s.card.refunds[0].TransactionID != "auth_1" {
		t.Fatalf("processor refunds = %+v", s.card.refunds)
	}
	stockIs("after the refund", 9, 1, 5, 1)

	// The rest ships; the order completes and the held stock is gone.
	done, err := s.svc.Fulfil(s.ctx, s.org, FulfilIn{OrderID: o.ID, Key: "e2e-ship-2", Items: []FulfilItem{{LineID: la, Quantity: 1}, {LineID: lb, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if done.FulfilmentStatus != FulfilAll || done.Status != StatusCompleted || done.PaymentStatus != PayPartiallyRefunded || len(done.Fulfilments) != 2 {
		t.Fatalf("after everything shipped = %+v", done)
	}
	stockIs("after everything shipped", 8, 0, 4, 0)

	// One cent over what is left is refused; the exact remainder is not.
	if _, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "e2e-ref-2", AmountCents: 13701}); !errors.Is(err, ErrRefundCap) {
		t.Fatalf("over the cap: %v, want ErrRefundCap", err)
	}
	last, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "e2e-ref-3", AmountCents: 13700})
	if err != nil || last.PaymentStatus != PayRefunded || last.RefundedCents != 23700 || last.RefundableCents != 0 {
		t.Fatalf("the remainder: %v %+v", err, last)
	}
	if s.card.capCount() != 1 || s.card.authCount() != 1 {
		t.Fatalf("captures %d, authorizations %d, want 1 and 1", s.card.capCount(), s.card.authCount())
	}
}

// Owns is true of exactly the orders this core placed: a placed order carries the
// retail document, a plain one does not.
func TestOwnsTheOrdersItPlaced(t *testing.T) {
	s := newShop(t)
	placed := s.mustPlace("k-owns", s.cart()...)
	db, err := scope(s.ctx, s.org)
	if err != nil {
		t.Fatal(err)
	}
	o := order.New(db)
	if err := o.GetById(placed.ID); err != nil {
		t.Fatal(err)
	}
	if !Owns(o) {
		t.Fatal("a placed order is not owned")
	}
	if Owns(order.New(db)) {
		t.Fatal("a plain order is owned")
	}
}
