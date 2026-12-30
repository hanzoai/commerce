// Package routing decides which processor takes a NEW card checkout.
//
// The decision is a pure function of a policy and a few facts, so
// it is the same on every replica and for every asker: the checkout session, the
// public settings read and the admin readout all call Decide.
//
//   - A buyer with a card saved at a processor stays on it. A saved card is bound
//     to the processor that vaulted it; nothing here moves it.
//   - The MERCHANT decides first. A processor takes a card only where the merchant's
//     account with it can charge it (Square: a location with card processing, in the
//     checkout's currency); the caller states that per processor as Input.Capable.
//     A processor that cannot is out of every later step, decided before any payment
//     exists. Where the BUYER lives is not a condition: a German buyer paying dollars
//     to a US location is eligible.
//   - An eligible checkout is placed by weight across however many processors the
//     policy names, and placed the same way every time: the bucket is a hash of
//     (org, customer key), so a returning buyer lands where they landed before and
//     raising a weight only ever moves buyers toward that processor.
package routing

import (
	"math"
	"strconv"
	"strings"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/fx"
	"hanzo.ai/commerce/payment/processor"
)

// Policy is how an org's new card checkouts are divided.
type Policy struct {
	// Processors are the processors a checkout may be placed on, in the order the split
	// takes them: On takes one in or out of new checkouts, Weight is its share of the
	// buyers that are eligible for it (any whole number; only the proportions count).
	// A processor with weight 0 takes no share but is still a target of the rules and
	// the fallback, and PayPal and crypto are listed here to be switched on or off as
	// the other ways a buyer may pay.
	Processors []ProcessorRule `json:"processors"`
	// Accounts are the merchant accounts held with each processor (a Square location,
	// a Stripe account): where it is, the currency it charges in, whether it takes
	// cards. A processor with accounts is eligible for a checkout only where one of its
	// accounts that is on takes cards in the checkout's currency; a processor with none
	// is eligible wherever the processor itself says it can take the charge.
	Accounts []Account `json:"accounts"`
	// CryptoRails say, in order, which processor takes a crypto payment in an asset:
	// the first rule naming the asset (or "*") whose processor is on and able to take it.
	// An admin changes the order at runtime and the next attempt follows it.
	CryptoRails []CryptoRoute `json:"cryptoRails"`
	// LocalOn lets Stripe's Payment Element offer each country's native methods.
	LocalOn bool `json:"localOn"`
	// Sticky keeps a payer on the processor the split first placed them on. On by
	// default; off re-evaluates every checkout.
	Sticky bool `json:"sticky"`
	// CurrencyRules send a checkout in a currency to a processor.
	CurrencyRules []CurrencyRule `json:"currencyRules"`
	// CountryRules send buyers in a country to a processor (geographic routing). The
	// buyer's country is a preference here and never a condition of eligibility.
	CountryRules []CountryRule `json:"countryRules"`
	// BrandRules send a card brand (visa, mastercard, ...) to a processor. A brand is
	// known only once the card is entered.
	BrandRules []BrandRule `json:"brandRules"`
	// IssuerCountryRules send cards issued in a country to a processor (for example
	// every card issued outside the US to Stripe). Known only once the card is entered.
	IssuerCountryRules []IssuerRule `json:"issuerCountryRules"`
	// FXSource is where the rate comes from: "processor" (the default, and what "" means)
	// is Stripe's FX Quotes API bound to the PaymentIntent (its rate before Stripe's
	// fee and premium), with the market rate as the fallback when the account cannot use it; "reference" is the market reference rate always.
	FXSource string `json:"fxSource"`
	// FXFee is who bears Stripe's currency-conversion cost when the rate is Stripe's:
	// "pass" (the default) prices on Stripe's effective exchange_rate, which includes its
	// fx_fee_rate and duration_premium, so the dollars credited settle whole; "absorb"
	// prices on base_rate and Hanzo bears the cost. The market-rate fallback is always
	// "absorb": no fee is guessed, and the quote says Hanzo bears the conversion cost.
	// There is no percentage added on top of either.
	FXFee string `json:"fxFee"`
	// NoRounding turns off rounding a local price up to an increment; the price is then
	// rounded up only to the smallest amount Stripe takes. Rounding is on by default.
	NoRounding bool `json:"noRounding"`
	// RoundingIncrements set, per currency, the increment a local price is rounded UP
	// to, in major units (1 is a whole rupee, 100 is 100 won, 0.01 is one fils-cent of a
	// dinar). A currency with no entry takes the built-in default (DefaultIncrement).
	RoundingIncrements []RoundingIncrement `json:"roundingIncrements"`
	// LocalCurrencies sets the currency a buyer in a country is shown local methods in.
	// A country with no entry takes the built-in default; an entry of usd switches
	// local currency off for that country.
	LocalCurrencies []LocalCurrencyRule `json:"localCurrencies"`
	// Fallback is the order of processors tried when the preferred one is ineligible
	// or down, before any payment is started. Empty means the other card processor.
	Fallback []string `json:"fallback"`
	// LocalMethods holds the per-method switches the admin has set. A method with no
	// entry is on, so an empty list is every method on.
	LocalMethods []MethodRule `json:"methods"`
}

// ProcessorRule is one processor in the policy: whether it takes new checkouts and its
// share of the split.
type ProcessorRule struct {
	Processor string `json:"processor"`
	On        bool   `json:"on"`
	Weight    int    `json:"weight"`
}

// Account is one merchant account the org holds with a processor: a Square location, a
// Stripe account. Country is where the account is and Currency what it charges in ("" for
// any); neither is about the buyer. Cards says it takes card payments; On takes it in or
// out of checkouts without deleting it.
//
// A custody or deposit account also says what it watches or talks to: Network and Asset
// (base / usdc), Token (the contract, mint or issuer that defines the asset there),
// Endpoint (the read endpoint, or the custody service), Address (the one pooled account
// every payer sends to, on chains that have one), Confirmations (how many it waits for),
// FeeCents and SlippageBps (the deductions on a sweep). SecretRef is a KMS path to the
// credential the account needs, never the credential: admin edits the path, the
// secret stays in KMS.
type Account struct {
	Processor     string `json:"processor"`
	ID            string `json:"id"`
	Country       string `json:"country,omitempty"`
	Currency      string `json:"currency,omitempty"`
	Cards         bool   `json:"cards"`
	On            bool   `json:"on"`
	Network       string `json:"network,omitempty"`
	Asset         string `json:"asset,omitempty"`
	Token         string `json:"token,omitempty"`
	Endpoint      string `json:"endpoint,omitempty"`
	Address       string `json:"address,omitempty"`
	Confirmations int    `json:"confirmations,omitempty"`
	FeeCents      int64  `json:"feeCents,omitempty"`
	SlippageBps   int    `json:"slippageBps,omitempty"`
	SecretRef     string `json:"secretRef,omitempty"`
	// Endpoints and Secrets are the account's other named endpoints and credentials (the mpc
	// account's "kms" control plane and "zap" address; its "webhook" secret). A secret's
	// value is a KMS path, like SecretRef.
	Endpoints []Named `json:"endpoints,omitempty"`
	Secrets   []Named `json:"secrets,omitempty"`
	// Settings are the account's other plain configuration (environment, location, public
	// keys, webhook URL), by name.
	Settings []Named `json:"settings,omitempty"`
}

// Named is a name and its value, in a list because the policy holds no maps.
type Named struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Get is the value named name, or "".
func Get(l []Named, name string) string {
	for _, n := range l {
		if n.Name == name {
			return n.Value
		}
	}
	return ""
}

// CryptoRoute sends payments in Asset ("*" for any) to Processor.
type CryptoRoute struct {
	Asset     string `json:"asset"`
	Processor string `json:"processor"`
}

// DefaultCryptoRails is crypto as Stripe stablecoins only: USDC, USDP and USDG go to Stripe
// (settled in USD into its balance, presented in USD only, no custody, no address minted by
// us, no watcher). Kraken and MPC are processors an admin can add to the rails and switch
// on; by default they take nothing.
func DefaultCryptoRails() []CryptoRoute {
	return []CryptoRoute{
		{"usdc", string(processor.Stripe)}, {"usdp", string(processor.Stripe)}, {"usdg", string(processor.Stripe)},
	}
}

// CryptoOffer is one asset a buyer may pay in and who takes it: the processor, the
// currency the payment is presented in (stablecoins are USD only) and the networks it
// takes it on.
type CryptoOffer struct {
	Asset     string   `json:"asset"`
	Processor string   `json:"processor"`
	Currency  string   `json:"currency"`
	Networks  []string `json:"networks,omitempty"`
}

// StripeCrypto says Stripe's own crypto, stablecoins settled in USD into its balance and
// credited on the same path as a card, is the rail for USDC: the crypto switch is on,
// Stripe is on, and the rails put Stripe first for USDC.
func (p Policy) StripeCrypto() bool {
	if !p.On(CryptoRail) || !p.On(processor.Stripe) {
		return false
	}
	procs := p.CryptoProcessors("usdc", nil)
	return len(procs) > 0 && procs[0] == processor.Stripe
}

// CryptoProcessors are the processors that can take a crypto asset, in the order the
// rails name them for it. able says a processor can take the asset now.
func (p Policy) CryptoProcessors(asset string, able func(processor.ProcessorType) bool) []processor.ProcessorType {
	asset = strings.ToLower(strings.TrimSpace(asset))
	out := []processor.ProcessorType{}
	seen := map[processor.ProcessorType]bool{}
	for _, r := range p.CryptoRails {
		if r.Asset != asset && r.Asset != "*" {
			continue
		}
		t := processor.ProcessorType(r.Processor)
		if seen[t] || !p.On(t) || (able != nil && !able(t)) {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

// SquareCountries are the eight markets where Square operates and takes checkouts
// by default instead of Stripe: US, CA, AU, GB, JP, FR, IE and ES.
var SquareCountries = []string{"US", "CA", "AU", "GB", "JP", "FR", "IE", "ES"}

// IsSquareCountry says code is one of Square's eight markets.
func IsSquareCountry(code string) bool {
	return in(SquareCountries, strings.ToUpper(strings.TrimSpace(code)))
}

// DefaultCountryRules sends buyers in all eight Square markets to Square so Stripe
// is not used there by default; the rest of the globe routes to Stripe by weight.
func DefaultCountryRules() []CountryRule {
	out := make([]CountryRule, len(SquareCountries))
	for i, c := range SquareCountries {
		out[i] = CountryRule{Country: c, Processor: string(processor.Square)}
	}
	return out
}

// DefaultLocalCurrencies keeps non-US Square markets in USD by default so a US USD
// Square merchant location can process checkouts in CA, AU, GB, JP, FR, IE and ES
// without falling through to Stripe for local-currency presentment. When a local-currency
// Square location is configured for a market, an admin can override its currency.
func DefaultLocalCurrencies() []LocalCurrencyRule {
	out := make([]LocalCurrencyRule, 0, len(SquareCountries)-1)
	for _, c := range SquareCountries {
		if c == "US" {
			continue
		}
		out = append(out, LocalCurrencyRule{Country: c, Currency: "usd"})
	}
	return out
}

// CountryProcessor is the processor a buyer-country rule names for country, or "" if none.
func (p Policy) CountryProcessor(country string) processor.ProcessorType {
	c := strings.ToUpper(strings.TrimSpace(country))
	for _, r := range p.CountryRules {
		if strings.EqualFold(r.Country, c) {
			return processor.ProcessorType(r.Processor)
		}
	}
	return ""
}

// DefaultProcessors routes Square's eight markets (US, CA, AU, GB, JP, FR, IE, ES)
// via DefaultCountryRules and sends the rest of the globe to Stripe (weight 100),
// with PayPal and crypto on as the other ways to pay.
func DefaultProcessors() []ProcessorRule {
	return []ProcessorRule{
		{string(processor.Square), true, 0},
		{string(processor.Stripe), true, 100},
		{string(processor.PayPal), true, 0},
		{CryptoRail, true, 0},
		// Crypto custody and trading: they never take a buyer's card charge (weight 0),
		// and are used only where the crypto rails name them. Kraken and MPC are off
		// until an admin turns them on.
		{string(processor.Kraken), false, 0},
		{string(processor.MPC), false, 0},
	}
}

// CryptoRail names the native crypto rail among the processors a policy lists.
const CryptoRail = "crypto"

// KnownProcessor says name is one a policy may list: a card or wallet processor commerce
// has, or the native crypto rail.
func KnownProcessor(name string) bool {
	return name == CryptoRail || processor.KnownType(name)
}

// takesCards says a processor takes new card checkouts, as opposed to being another way
// to pay beside the card slot (PayPal, crypto).
func takesCards(name string) bool {
	switch processor.ProcessorType(name) {
	case processor.Square, processor.Stripe, processor.Adyen, processor.Braintree, processor.Recurly, processor.LemonSqueezy:
		return true
	}
	return false
}

// FallbackOrder is the order processors are tried in when the chosen one cannot take a
// charge: the admin's list, else the processors that take cards in the policy's order.
func (p Policy) FallbackOrder() []string {
	if len(p.Fallback) > 0 {
		return p.Fallback
	}
	order := []string{}
	for _, r := range p.Processors {
		if takesCards(r.Processor) {
			order = append(order, r.Processor)
		}
	}
	return order
}

// rule is the policy's entry for t.
func (p Policy) rule(t processor.ProcessorType) (ProcessorRule, bool) {
	for _, r := range p.Processors {
		if r.Processor == string(t) {
			return r, true
		}
	}
	return ProcessorRule{}, false
}

// On says processor t is switched on in the policy.
func (p Policy) On(t processor.ProcessorType) bool {
	r, ok := p.rule(t)
	return ok && r.On
}

// RoundingIncrement is the increment, in major units, a price in Currency rounds up to.
type RoundingIncrement struct {
	Currency  string  `json:"currency"`
	Increment float64 `json:"increment"`
}

// DefaultIncrement is the increment, in major units, a price in cur rounds up to when
// the policy names none: one whole unit, except 100 won and 10 yen (a single won or yen
// is under a hundredth of a cent, so a whole one is not a price), and 0.01 for the
// three-decimal currencies. Stripe requires a three-decimal amount to end in 0
// (https://docs.stripe.com/currencies#special-cases), so 0.005 is not chargeable and
// 0.01 is the finest increment; ISK and UGX are stated in hundredths with the fraction
// 00, so a whole unit is their finest.
func DefaultIncrement(cur string) float64 {
	switch strings.ToLower(cur) {
	case "krw":
		return 100
	case "jpy":
		return 10
	case "bhd", "jod", "kwd", "omr", "tnd", "iqd", "lyd":
		return 0.01
	}
	return 1
}

// Step is the increment a price in cur rounds up to, in cur's minor units: the policy's
// entry, else the default; the smallest amount Stripe takes when rounding is off.
func (p Policy) Step(cur string) int64 {
	cur = strings.ToLower(cur)
	if p.NoRounding {
		return fx.Granule(cur)
	}
	inc := DefaultIncrement(cur)
	for _, r := range p.RoundingIncrements {
		if r.Currency == cur {
			inc = r.Increment
		}
	}
	return fx.Minor(inc, cur)
}

// CurrencyRule sends checkouts in Currency (lower-case ISO 4217) to Processor.
type CurrencyRule struct {
	Currency  string `json:"currency"`
	Processor string `json:"processor"`
}

// LocalCurrencyRule sets the currency for buyers in Country.
type LocalCurrencyRule struct {
	Country  string `json:"country"`
	Currency string `json:"currency"`
}

// MethodNote is a plain statement about what a method's switch does, for the admin to label it.
type MethodNote struct {
	Method string `json:"method"`
	// Enforceable says the switch really turns the method off at the processor (or in
	// the list commerce mounts). A switch that cannot be enforced is shown as such.
	Enforceable bool   `json:"enforceable"`
	Note        string `json:"note"`
}

// MethodNotes are the limits of the method switches, as data.
var MethodNotes = []MethodNote{
	{"apple_pay", true, "Stripe cannot exclude Apple Pay by method type, so commerce keeps its own Payment Method Configuration with Apple Pay off and passes it on each intent while this switch is off; it also leaves Apple Pay out of the card and wallet lists commerce mounts."},
	{"google_pay", true, "Stripe cannot exclude Google Pay by method type, so commerce keeps its own Payment Method Configuration with Google Pay off and passes it on each intent while this switch is off; it also leaves Google Pay out of the card and wallet lists commerce mounts."},
	{"cash_app", true, "Cash App Pay is mounted by commerce on a Square location in the United States; this switch removes it from that list."},
}

// CountryRule sends buyers in Country (ISO 3166-1 alpha-2) to Processor.
type CountryRule struct {
	Country   string `json:"country"`
	Processor string `json:"processor"`
}

// BrandRule sends cards of Brand to Processor.
type BrandRule struct {
	Brand     string `json:"brand"`
	Processor string `json:"processor"`
}

// IssuerRule sends cards issued in Country (ISO 3166-1 alpha-2) to Processor.
type IssuerRule struct {
	Country   string `json:"country"`
	Processor string `json:"processor"`
}

// MethodRule switches one payment method on or off.
type MethodRule struct {
	Method string `json:"method"`
	On     bool   `json:"on"`
}

// FXProcessor and FXReference are the rate sources a policy may name.
const (
	FXProcessor = "processor"
	FXReference = "reference"
	// FXPass and FXAbsorb say who bears the processor's conversion cost.
	FXPass   = "pass"
	FXAbsorb = "absorb"
)

// Brands are the card brands a rule may name.
var Brands = []string{"visa", "mastercard", "amex", "discover", "jcb", "unionpay", "diners"}

// MethodNames are the payment methods an admin may switch. Excludable are the ones
// Stripe's Payment Element can be told to leave out (excluded_payment_method_types);
// apple_pay, google_pay and cash_app are mounted by this service, not by the Element,
// so their switches shape the lists the checkout mounts.
var (
	Excludable = []string{"pix", "boleto", "oxxo", "ideal", "bancontact", "sepa_debit", "p24", "blik", "eps", "paynow", "promptpay", "grabpay", "alipay", "wechat_pay", "klarna", "affirm", "afterpay_clearpay", "link", "cashapp",
		"upi", "kakao_pay", "naver_pay", "payco", "samsung_pay", "kr_card", "twint", "swish", "mobilepay", "multibanco", "fpx",
		"us_bank_account", "acss_debit", "bacs_debit", "au_becs_debit"}
	MethodNames = append(append([]string{}, Excludable...), "apple_pay", "google_pay", "cash_app")
)

func in(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// MethodCurrencies is the currency each local method can be paid in. A method not
// listed takes any currency the account supports (cards, wallets, Link, BNPL).
var MethodCurrencies = map[string][]string{
	"pix": {"brl"}, "boleto": {"brl"}, "oxxo": {"mxn"}, "ideal": {"eur"}, "bancontact": {"eur"}, "sepa_debit": {"eur"},
	"p24": {"pln", "eur"}, "blik": {"pln"}, "eps": {"eur"}, "paynow": {"sgd"}, "promptpay": {"thb"}, "grabpay": {"sgd", "myr", "php"},
	"us_bank_account": {"usd"}, "acss_debit": {"cad"}, "bacs_debit": {"gbp"}, "au_becs_debit": {"aud"},
	"upi": {"inr"}, "kakao_pay": {"krw"}, "naver_pay": {"krw"}, "payco": {"krw"}, "samsung_pay": {"krw"}, "kr_card": {"krw"},
	"wechat_pay": {"cny", "usd"}, "twint": {"chf"}, "swish": {"sek"}, "mobilepay": {"dkk", "eur"}, "multibanco": {"eur"}, "fpx": {"myr"},
}

// MethodViable says method can be paid in cur ("" or card methods: always).
func MethodViable(method, cur string) bool {
	m, ok := MethodCurrencies[strings.ToLower(method)]
	if !ok {
		return true
	}
	return in(m, strings.ToLower(cur))
}

// KnownBrand and KnownMethod say a name is one an admin may use.
func KnownBrand(b string) bool  { return in(Brands, b) }
func KnownMethod(m string) bool { return in(MethodNames, m) }

// MethodOn says a method is on: it is unless a rule switches it off.
func (p Policy) MethodOn(method string) bool {
	for _, r := range p.LocalMethods {
		if r.Method == method {
			return r.On
		}
	}
	return true
}

// Off lists the Stripe-excludable methods switched off, to leave out of the Payment Element.
func (p Policy) Off() []string {
	out := []string{}
	if !p.StripeCrypto() {
		// Crypto in the Payment Element is Stripe's stablecoin rail: it is offered only
		// while the crypto rails send a stablecoin to Stripe.
		out = append(out, "crypto")
	}
	for _, m := range Excludable {
		if !p.MethodOn(m) {
			out = append(out, m)
		}
	}
	return out
}

// Default is the platform policy: Square across its eight markets (US, CA, AU, GB, JP,
// FR, IE, ES) and Stripe for the rest of the globe.
func Default() Policy {
	return Policy{
		Processors:         DefaultProcessors(),
		Accounts:           []Account{},
		CryptoRails:        DefaultCryptoRails(),
		LocalOn:            true,
		Sticky:             true,
		FXSource:           FXProcessor,
		FXFee:              FXPass,
		RoundingIncrements: []RoundingIncrement{},
		LocalCurrencies:    DefaultLocalCurrencies(),
		CurrencyRules:      []CurrencyRule{},
		CountryRules:       DefaultCountryRules(),
		BrandRules:         []BrandRule{},
		IssuerCountryRules: []IssuerRule{},
		Fallback:           []string{},
		LocalMethods:       []MethodRule{},
	}
}

// Normal is p with its weight inside 0-100.
func (p Policy) Normal() Policy {
	pr := []ProcessorRule{}
	for _, r := range p.Processors {
		pr = append(pr, ProcessorRule{strings.ToLower(strings.TrimSpace(r.Processor)), r.On, max(0, r.Weight)})
	}
	p.Processors = pr
	ac := []Account{}
	for _, a := range p.Accounts {
		a.Processor, a.ID = strings.ToLower(strings.TrimSpace(a.Processor)), strings.TrimSpace(a.ID)
		a.Country, a.Currency = strings.ToUpper(strings.TrimSpace(a.Country)), strings.ToLower(strings.TrimSpace(a.Currency))
		ac = append(ac, a)
	}
	p.Accounts = ac
	rails := []CryptoRoute{}
	for _, r := range p.CryptoRails {
		rails = append(rails, CryptoRoute{strings.ToLower(strings.TrimSpace(r.Asset)), strings.ToLower(strings.TrimSpace(r.Processor))})
	}
	p.CryptoRails = rails
	cr := []CurrencyRule{}
	for _, r := range p.CurrencyRules {
		cr = append(cr, CurrencyRule{strings.ToLower(strings.TrimSpace(r.Currency)), strings.ToLower(strings.TrimSpace(r.Processor))})
	}
	lc := []LocalCurrencyRule{}
	for _, r := range p.LocalCurrencies {
		lc = append(lc, LocalCurrencyRule{strings.ToUpper(strings.TrimSpace(r.Country)), strings.ToLower(strings.TrimSpace(r.Currency))})
	}
	p.LocalCurrencies = lc
	co := []CountryRule{}
	for _, r := range p.CountryRules {
		co = append(co, CountryRule{strings.ToUpper(strings.TrimSpace(r.Country)), strings.ToLower(strings.TrimSpace(r.Processor))})
	}
	br := []BrandRule{}
	for _, r := range p.BrandRules {
		br = append(br, BrandRule{strings.ToLower(strings.TrimSpace(r.Brand)), strings.ToLower(strings.TrimSpace(r.Processor))})
	}
	ir := []IssuerRule{}
	for _, r := range p.IssuerCountryRules {
		ir = append(ir, IssuerRule{strings.ToUpper(strings.TrimSpace(r.Country)), strings.ToLower(strings.TrimSpace(r.Processor))})
	}
	fb := []string{}
	for _, f := range p.Fallback {
		fb = append(fb, strings.ToLower(strings.TrimSpace(f)))
	}
	mr := []MethodRule{}
	for _, r := range p.LocalMethods {
		mr = append(mr, MethodRule{strings.ToLower(strings.TrimSpace(r.Method)), r.On})
	}
	ri := []RoundingIncrement{}
	for _, r := range p.RoundingIncrements {
		ri = append(ri, RoundingIncrement{strings.ToLower(strings.TrimSpace(r.Currency)), r.Increment})
	}
	p.RoundingIncrements = ri
	if p.FXSource == "" {
		p.FXSource = FXProcessor
	}
	if p.FXFee == "" {
		p.FXFee = FXPass
	}
	p.CurrencyRules, p.CountryRules, p.BrandRules, p.IssuerCountryRules, p.Fallback, p.LocalMethods = cr, co, br, ir, fb, mr
	return p
}

// Valid says why p cannot be stored, or "".
func (p Policy) Valid() string {
	seenP := map[string]bool{}
	anyOn := false
	for _, r := range p.Processors {
		if !KnownProcessor(r.Processor) {
			return "processors: " + strconvQ(r.Processor) + " is not a processor"
		}
		if seenP[r.Processor] {
			return "processors: " + r.Processor + " is named twice"
		}
		seenP[r.Processor] = true
		if r.Weight > 1000 {
			return "processors: " + r.Processor + " weight must be between 0 and 1000"
		}
		anyOn = anyOn || (r.On && takesCards(r.Processor))
	}
	if !anyOn {
		return "at least one processor that takes cards must be on"
	}
	for _, r := range p.CryptoRails {
		if r.Asset == "" {
			return "cryptoRails: a rule names no asset"
		}
		if !KnownProcessor(r.Processor) {
			return "cryptoRails: " + strconvQ(r.Processor) + " is not a processor"
		}
	}
	seenA := map[string]bool{}
	for _, a := range p.Accounts {
		switch {
		case !seenP[a.Processor]:
			return "accounts: " + strconvQ(a.Processor) + " is not a processor named in processors"
		case a.ID == "":
			return "accounts: an account of " + a.Processor + " has no id"
		case seenA[a.Processor+"\x00"+a.ID]:
			return "accounts: " + a.Processor + " " + a.ID + " is named twice"
		case a.Country != "" && !KnownCountry(a.Country):
			return "accounts: " + strconvQ(a.Country) + " is not an ISO 3166-1 country"
		case a.Currency != "" && len(a.Currency) != 3:
			return "accounts: " + strconvQ(a.Currency) + " is not an ISO 4217 currency"
		}
		seenA[a.Processor+"\x00"+a.ID] = true
	}
	if p.FXFee != "" && p.FXFee != FXPass && p.FXFee != FXAbsorb {
		return "fxCost must be pass or absorb"
	}
	if p.FXSource != "" && p.FXSource != FXProcessor && p.FXSource != FXReference {
		return "fxSource must be processor or reference"
	}
	seenRI := map[string]bool{}
	for _, r := range p.RoundingIncrements {
		if len(r.Currency) != 3 {
			return "roundingIncrements: " + strconvQ(r.Currency) + " is not an ISO 4217 currency"
		}
		if seenRI[r.Currency] {
			return "roundingIncrements: " + r.Currency + " is named twice"
		}
		seenRI[r.Currency] = true
		if m := fx.Minor(r.Increment, r.Currency); r.Increment <= 0 || m <= 0 || m%fx.Granule(r.Currency) != 0 || float64(m) != math.Round(r.Increment*math.Pow10(int(currency.Type(r.Currency).Decimals()))*1e6)/1e6 {
			return "roundingIncrements: " + r.Currency + " cannot be rounded to " + strconv.FormatFloat(r.Increment, 'f', -1, 64) + " (Stripe takes " + r.Currency + " in steps of " + strconv.FormatFloat(float64(fx.Granule(r.Currency))/math.Pow10(int(currency.Type(r.Currency).Decimals())), 'f', -1, 64) + ")"
		}
	}
	seenLC := map[string]bool{}
	for _, r := range p.LocalCurrencies {
		if !KnownCountry(r.Country) {
			return "localCurrencies: " + strconvQ(r.Country) + " is not an ISO 3166-1 country"
		}
		if len(r.Currency) != 3 {
			return "localCurrencies: " + strconvQ(r.Currency) + " is not an ISO 4217 currency"
		}
		if seenLC[r.Country] {
			return "localCurrencies: " + r.Country + " is named twice"
		}
		seenLC[r.Country] = true
	}
	card := func(proc string) bool { return proc == string(processor.Square) || proc == string(processor.Stripe) }
	seen := map[string]bool{}
	for _, r := range p.CurrencyRules {
		if len(r.Currency) != 3 {
			return "currencyRules: " + strconvQ(r.Currency) + " is not an ISO 4217 currency"
		}
		if !card(r.Processor) {
			return "currencyRules: " + strconvQ(r.Processor) + " is not a card processor (square or stripe)"
		}
		if seen["c"+r.Currency] {
			return "currencyRules: " + r.Currency + " is named twice"
		}
		seen["c"+r.Currency] = true
	}
	for _, r := range p.CountryRules {
		if len(r.Country) != 2 {
			return "countryRules: " + strconvQ(r.Country) + " is not an ISO 3166-1 alpha-2 country"
		}
		if !card(r.Processor) {
			return "countryRules: " + strconvQ(r.Processor) + " is not a card processor (square or stripe)"
		}
		if seen["k"+r.Country] {
			return "countryRules: " + r.Country + " is named twice"
		}
		seen["k"+r.Country] = true
	}
	for _, r := range p.BrandRules {
		if !KnownBrand(r.Brand) {
			return "brandRules: " + strconvQ(r.Brand) + " is not a card brand (" + strings.Join(Brands, ", ") + ")"
		}
		if !card(r.Processor) {
			return "brandRules: " + strconvQ(r.Processor) + " is not a card processor (square or stripe)"
		}
		if seen["b"+r.Brand] {
			return "brandRules: " + r.Brand + " is named twice"
		}
		seen["b"+r.Brand] = true
	}
	for _, r := range p.IssuerCountryRules {
		if len(r.Country) != 2 {
			return "issuerCountryRules: " + strconvQ(r.Country) + " is not an ISO 3166-1 alpha-2 country"
		}
		if !card(r.Processor) {
			return "issuerCountryRules: " + strconvQ(r.Processor) + " is not a card processor (square or stripe)"
		}
		if seen["i"+r.Country] {
			return "issuerCountryRules: " + r.Country + " is named twice"
		}
		seen["i"+r.Country] = true
	}
	for _, f := range p.Fallback {
		if !card(f) {
			return "fallback: " + strconvQ(f) + " is not a card processor (square or stripe)"
		}
		if seen["f"+f] {
			return "fallback: " + f + " is named twice"
		}
		seen["f"+f] = true
	}
	for _, r := range p.LocalMethods {
		if !KnownMethod(r.Method) {
			return "methods: " + strconvQ(r.Method) + " is not a payment method an admin may switch"
		}
		if seen["m"+r.Method] {
			return "methods: " + r.Method + " is named twice"
		}
		seen["m"+r.Method] = true
	}
	return ""
}
