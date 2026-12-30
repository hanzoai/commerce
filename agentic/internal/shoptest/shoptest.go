// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package shoptest seeds a fictional euro retail store into an organization's own
// store, for the tests of the retail bindings (agentic/basket, agentic/ucp,
// agentic/acp). It is test support: only _test.go files import it, and it is
// never linked into a binary.
//
// The store: a French market that includes 20% tax, a German one that adds 19%,
// a UK market in pounds that owes none, two variants in stock with prices in
// euros and pounds, and one flat shipping option per zone.
package shoptest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"hanzo.ai/money"

	"hanzo.ai/commerce/agentic/seller"
	"hanzo.ai/commerce/checkout/retail"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/geozone"
	"hanzo.ai/commerce/models/inventory"
	"hanzo.ai/commerce/models/inventorylevel"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/price"
	"hanzo.ai/commerce/models/region"
	"hanzo.ai/commerce/models/shippingoption"
	"hanzo.ai/commerce/models/taxrate"
	"hanzo.ai/commerce/models/taxregion"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/models/variantinventorylink"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/util/test/ae"
)

// Card is a processor whose payments clear, recording every call. Set its mode to
// "decline" or "down" to refuse or lose them.
type Card struct {
	processor.PaymentProcessor

	mu    sync.Mutex
	mode  string
	Auths []processor.PaymentRequest
	// Taken are the amounts captured, in order; Captured (the method) says whether an
	// authorization was.
	Taken    []int64
	Refunds  []processor.RefundRequest
	refunded map[string]*processor.RefundResult
	// authByKey and captured make the card behave as a processor does: a key is one
	// payment and an authorization is captured once.
	authByKey map[string]string
	grant     *processor.Grant
	grantErr  error
	captured  map[string]bool
	took      map[string]money.Amount
}

// Type is Square: the card declares what Square declares, an authorization that honours
// its idempotency key and a read of whether one was captured.
func (*Card) Type() processor.ProcessorType { return processor.Square }

// IdempotentAuthorize implements processor.AuthorizeIdempotent. It is true because
// Authorize keeps to it: one key is one authorization, in every mode that authorizes
// ("lost" included, where the hold is made and the answer is not).
func (*Card) IdempotentAuthorize() bool { return true }

// Captured implements processor.CaptureReader: what Capture took.
func (c *Card) Captured(_ context.Context, authID string) (currency.Cents, currency.Type, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.captured[authID] {
		return 0, "", nil
	}
	amount := c.took[authID]
	return currency.Cents(amount.Minor().Int64()), currency.Type(strings.ToLower(amount.Currency().Code)), nil
}
func (*Card) IsAvailable(context.Context) bool { return true }
func (*Card) SupportedCurrencies() []currency.Type {
	return []currency.Type{currency.EUR, currency.GBP}
}

func (c *Card) Authorize(_ context.Context, r processor.PaymentRequest) (*processor.PaymentResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Auths = append(c.Auths, r)
	switch c.mode {
	case "decline":
		err := &processor.Answer{Err: errors.New("card declined")}
		return &processor.PaymentResult{Success: false, Error: err, ErrorMessage: err.Error()}, err
	case "down":
		return nil, errors.New("connection reset")
	case "lost":
		if c.authByKey == nil {
			c.authByKey = map[string]string{}
		}
		if _, ok := c.authByKey[r.IdempotencyKey]; !ok {
			c.authByKey[r.IdempotencyKey] = fmt.Sprintf("auth_%d", len(c.authByKey)+1)
		}
		return nil, errors.New("connection reset")
	}
	// A processor honours the idempotency key: the same key is the same payment.
	if c.authByKey == nil {
		c.authByKey = map[string]string{}
	}
	id, ok := c.authByKey[r.IdempotencyKey]
	if !ok {
		id = fmt.Sprintf("auth_%d", len(c.authByKey)+1)
		c.authByKey[r.IdempotencyKey] = id
	}
	return &processor.PaymentResult{Success: true, TransactionID: id, Status: "authorized"}, nil
}

func (c *Card) Capture(_ context.Context, id string, amount money.Amount) (*processor.PaymentResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.captured == nil {
		c.captured = map[string]bool{}
	}
	if c.captured[id] {
		err := &processor.Answer{Err: errors.New("payment already captured")}
		return &processor.PaymentResult{Success: false, Error: err}, err
	}
	c.captured[id] = true
	if c.took == nil {
		c.took = map[string]money.Amount{}
	}
	c.took[id] = amount
	c.Taken = append(c.Taken, amount.Minor().Int64())
	return &processor.PaymentResult{Success: true, TransactionID: id, Status: "captured"}, nil
}

func (c *Card) GetTransaction(_ context.Context, id string) (*processor.Transaction, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := "APPROVED"
	if c.captured[id] {
		st = "COMPLETED"
	}
	return &processor.Transaction{ID: id, Status: st}, nil
}

func (c *Card) Refund(_ context.Context, r processor.RefundRequest) (*processor.RefundResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refunded == nil {
		c.refunded = map[string]*processor.RefundResult{}
	}
	if prior, ok := c.refunded[r.IdempotencyKey]; ok {
		return prior, nil
	}
	c.Refunds = append(c.Refunds, r)
	res := &processor.RefundResult{Success: true, RefundID: fmt.Sprintf("re_%d", len(c.Refunds)), ProcessorRef: fmt.Sprintf("re_%d", len(c.Refunds))}
	c.refunded[r.IdempotencyKey] = res
	return res, nil
}

// SetGrant sets what the card answers when asked for a shared payment token's grant:
// the grant, or the error (the token is not this seller's).
func (c *Card) SetGrant(g *processor.Grant, err error) {
	c.mu.Lock()
	c.grant, c.grantErr = g, err
	c.mu.Unlock()
}

// Grant implements processor.GrantReader.
func (c *Card) Grant(context.Context, string) (*processor.Grant, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.grant == nil && c.grantErr == nil {
		return nil, &processor.Answer{Err: errors.New("not found")}
	}
	return c.grant, c.grantErr
}

// Authorized counts the distinct payments the card authorized: a key is one payment.
func (c *Card) Authorized() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.authByKey) }

// SetMode sets how the card answers: "", "decline", "down" or "lost".
func (c *Card) SetMode(m string) { c.mu.Lock(); c.mode = m; c.mu.Unlock() }

// Charges counts the authorizations asked of the card.
func (c *Card) Charges() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.Auths) }

// bare is the card seen through the base processor interface alone, under another
// processor type: it can neither read a capture nor promise an idempotent authorize,
// as Adyen, Braintree and PayPal cannot.
type bare struct {
	processor.PaymentProcessor
	kind processor.ProcessorType
}

func (b bare) Type() processor.ProcessorType { return b.kind }

// Bare presents the card as a processor of the given kind that declares no capability
// beyond the base interface.
func Bare(c *Card, kind processor.ProcessorType) processor.PaymentProcessor { return bare{c, kind} }

type reader struct {
	bare
	c *Card
}

func (r reader) Captured(ctx context.Context, id string) (currency.Cents, currency.Type, error) {
	return r.c.Captured(ctx, id)
}

// ReaderOnly presents the card as a processor that reads captures but does not honour
// an authorize idempotency key.
func ReaderOnly(c *Card, kind processor.ProcessorType) processor.PaymentProcessor {
	return reader{bare{c, kind}, c}
}

type keyed struct{ bare }

func (keyed) IdempotentAuthorize() bool { return true }

// KeyedOnly presents the card as a processor that honours the authorize idempotency key
// but cannot say whether an authorization was captured.
func KeyedOnly(c *Card, kind processor.ProcessorType) processor.PaymentProcessor {
	return keyed{bare{c, kind}}
}

// Shop is one seeded seller.
type Shop struct {
	T    *testing.T
	Ctx  context.Context
	Org  *organization.Organization
	DB   *datastore.Datastore
	Card *Card
	Svc  *retail.Service

	// Host is the host of the shop's storefront (its registered website).
	Host string
	// Claimed are further hosts the shop has verified claims on.
	Claimed []string

	// VarA is a splitter at EUR 100.00 (GBP 85.00) with 10 in stock, VarB a mirror
	// cap at EUR 25.00 (GBP 21.00) with 5.
	VarA, VarB string
	ItemA      string
	// ItemB is the inventory item of VarB.
	ItemB string
	// OptEU is Standard EU, EUR 12.00 to FR and DE; OptUK Standard UK, GBP 10.00.
	OptEU, OptUK string
}

// Sellers is a seller.Resolver over the shops, standing for the host's verified domain
// claims: each shop is claimed at its Host and at the extra hosts given for it by
// Claim, and nothing else resolves.
func Sellers(shops ...*Shop) seller.Resolver {
	return func(_ context.Context, host string) (*organization.Organization, error) {
		for _, s := range shops {
			for _, h := range append([]string{s.Host}, s.Claimed...) {
				if h == host {
					return s.Org, nil
				}
			}
		}
		return nil, seller.ErrUnknownHost
	}
}

// Context returns a datastore context closed with the test.
func Context(t *testing.T) context.Context {
	t.Helper()
	ctx := ae.NewContext()
	t.Cleanup(ctx.Close)
	return ctx
}

const loc = "loc-a"

// Seed seeds a seller named name into ctx's datastore.
func Seed(t *testing.T, ctx context.Context, name string) *Shop {
	t.Helper()
	name = strings.ToLower(strings.NewReplacer("/", "-", " ", "-").Replace(name))
	org := &organization.Organization{Name: name}
	c := &Card{}
	s := &Shop{Host: name + ".shop.example", T: t, Ctx: ctx, Org: org, Card: c, DB: datastore.NewNamespaced(org.Namespaced(ctx)), Svc: &retail.Service{Processor: c}}

	s.region("EU France", "eur", true, true, "FR")
	s.region("EU Germany", "eur", true, false, "DE")
	s.region("UK", "gbp", false, false, "GB")
	s.tax("FR", 0.20)
	s.tax("DE", 0.19)

	s.VarA, s.ItemA = s.sku("Splitter", "SPL-1", 10000, 8500, 10)
	s.VarB, s.ItemB = s.sku("Mirror cap", "MIR-1", 2500, 2100, 5)
	s.OptEU = s.shipping("Standard EU", "zone-eu", "eur", 1200, "FR", "DE")
	s.OptUK = s.shipping("Standard UK", "zone-uk", "gbp", 1000, "GB")
	return s
}

func (s *Shop) create(m interface{ Create() error }) {
	s.T.Helper()
	if err := m.Create(); err != nil {
		s.T.Fatalf("seed: %v", err)
	}
}

func (s *Shop) region(name, cur string, autoTax, inclusive bool, countries ...string) {
	r := region.New(s.DB)
	r.Name, r.CurrencyCode, r.AutomaticTaxes, r.TaxInclusiveEnabled = name, cur, autoTax, inclusive
	for _, c := range countries {
		r.Countries = append(r.Countries, region.Country{ISO2: c})
	}
	s.create(r)
}

func (s *Shop) tax(country string, rate float64) {
	tr := taxregion.New(s.DB)
	tr.CountryCode = country
	s.create(tr)
	r := taxrate.New(s.DB)
	r.TaxRegionId, r.Rate, r.IsDefault = tr.Id(), rate, true
	s.create(r)
}

func (s *Shop) priceRow(owner, cur string, cents int64) {
	p := price.New(s.DB)
	p.PriceSetId, p.CurrencyCode, p.Amount = owner, cur, currency.Cents(cents)
	s.create(p)
}

func (s *Shop) sku(name, sku string, eur, gbp int64, stock int) (variantID, itemID string) {
	v := variant.New(s.DB)
	v.ProductId, v.SKU, v.Name, v.Available = "prod-"+sku, sku, name, true
	s.create(v)
	s.priceRow(v.Id(), "eur", eur)
	s.priceRow(v.Id(), "gbp", gbp)
	it := inventory.New(s.DB)
	it.SKU, it.Title, it.RequiresShipping = sku, name, true
	s.create(it)
	link := variantinventorylink.New(s.DB)
	link.VariantId, link.InventoryItemId = v.Id(), it.Id()
	s.create(link)
	lv := inventorylevel.New(s.DB)
	lv.InventoryItemId, lv.LocationId, lv.StockedQuantity = it.Id(), loc, stock
	s.create(lv)
	return v.Id(), it.Id()
}

func (s *Shop) shipping(name, zone, cur string, cents int64, countries ...string) string {
	for _, c := range countries {
		z := geozone.New(s.DB)
		z.Type, z.CountryCode, z.ServiceZoneId = "country", c, zone
		s.create(z)
	}
	so := shippingoption.New(s.DB)
	so.Name, so.PriceType, so.ServiceZoneId = name, shippingoption.FlatRate, zone
	s.create(so)
	s.priceRow(so.Id(), cur, cents)
	return so.Id()
}

// Stock reads the stocked and reserved quantity of an inventory item.
func (s *Shop) Stock(item string) (stocked, reserved int) {
	s.T.Helper()
	lv := inventorylevel.New(s.DB)
	ok, err := lv.Query().Filter("InventoryItemId=", item).Filter("LocationId=", loc).Get()
	if err != nil || !ok {
		s.T.Fatalf("level of %s: %v %v", item, ok, err)
	}
	return lv.StockedQuantity, lv.ReservedQuantity
}

// AddUSMarket adds a US market in dollars, which the Card does not take: a region
// that adds no tax, a dollar price for the mirror cap and a flat shipping option to
// the US. It returns the option's id.
func (s *Shop) AddUSMarket() string {
	s.region("US", "usd", false, false, "US")
	s.priceRow(s.VarB, "usd", 3000)
	return s.shipping("Standard US", "zone-us", "usd", 800, "US")
}
