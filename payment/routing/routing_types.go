package routing

import (
	"crypto/sha256"
	"encoding/binary"
	"strings"

	"hanzo.ai/commerce/payment/processor"
)

func strconvQ(s string) string { return "\"" + s + "\"" }

// Input is what a decision is about.
type Input struct {
	// Org and Key make the bucket: Key is the customer's stable id.
	Org, Key string
	// Country is the buyer's billing country, else the edge's geo country; "" if unknown.
	// It chooses methods (Cash App Pay is for US buyers) and never the processor.
	Country string
	// Assigned is the processor this payer was placed on before. It is a preference:
	// it applies while that processor can take this checkout, and a checkout it cannot
	// take is the other processor's without changing the assignment.
	Assigned processor.ProcessorType
	// Capable is what each processor says of this checkout, as the caller found it: a
	// Square location of ours that takes cards in the checkout's currency, a Stripe
	// account that can charge it. A processor the caller says nothing of can take it.
	Capable []Capability
	// Saved is the processor holding a card the buyer saved; "" for none.
	Saved processor.ProcessorType
	// Currency is what the checkout is paid in; the currency rules read it.
	Currency string
	// Method is how the buyer chose to pay when they have: cash_app is Square's, a
	// local method (pix, ideal, ...) is Stripe's. Empty or card decides nothing.
	Method string
	// Brand and IssuerCountry describe the card once it is entered; empty before.
	Brand, IssuerCountry string
}

// Capability is whether a processor can take this checkout, and why not.
type Capability struct {
	Processor processor.ProcessorType `json:"processor"`
	OK        bool                    `json:"ok"`
	Why       string                  `json:"why,omitempty"`
}

// Decision is the answer: who takes the checkout, why, and what to mount.
type Decision struct {
	Processor processor.ProcessorType `json:"processor"`
	Reason    string                  `json:"reason"`
	Methods   []string                `json:"methods"`
	Country   string                  `json:"country"`
	// Rule names the rule that decided: saved, merchant, currency, method, issuer,
	// brand, assigned, split, toggle or fallback.
	Rule string `json:"rule"`
	// Chain is the seven steps in the order they are taken, each applied or skipped and
	// why: saved, eligibility, method, overrides, sticky, weight, fallback.
	Chain []Step `json:"chain"`
	// LocalCurrency is what a local-method payment for this buyer would be quoted in:
	// the policy's, shown so the admin sees it applied.
	LocalCurrency string `json:"localCurrency"`
	// Version is the policy version this decision was made under.
	Version int `json:"version"`
	// Quote is the price of a local-currency payment for the amount the caller asked
	// about, when it asked and the checkout is Stripe's.
	Quote *Quote `json:"quote,omitempty"`
	// Crypto says, per asset the crypto rails name, which processor takes it for this
	// buyer, in the order the policy chose: "stripe" means the Payment Element's crypto
	// option on a dollar intent (no address, no watcher); another processor means a
	// deposit address minted for the payment.
	Crypto []CryptoOffer `json:"crypto"`
	// Alternatives are the other ways this buyer may pay, each its own button beside
	// the card slot: "paypal" where PayPal operates, "crypto" where a deposit watcher
	// is running. Filled by the caller, which knows what is configured.
	Alternatives []string `json:"alternatives"`
}

// Quote is what a local-currency payment will cost, disclosed before the buyer
// authorizes: Amount of Currency buys UsdCents of credit, at Rate per dollar, which
// is the rate the amount was made at. The amount charged at confirm is Amount.
// Amount is in the currency's minor unit and Decimals says how many digits that is
// past the point (0 for JPY, 2 for USD, 3 for KWD), so a page renders Amount/10^Decimals.
// Rate is per major unit. UsdCents is what the wallet is credited, exactly.
type Quote struct {
	Amount   int64   `json:"amount"`
	Decimals int     `json:"decimals"`
	Currency string  `json:"currency"`
	UsdCents int64   `json:"usdCents"`
	Rate     float64 `json:"rate"`
	// Source is where Rate came from: "processor" (Stripe's FX quote) or "reference". FXFee
	// says who bears the conversion cost: "pass" (Rate is Stripe's effective exchange_rate,
	// fee and premium in it) or "absorb" (Hanzo bears it). ExchangeRate is Stripe's
	// effective rate in USD per unit of Currency and LockExpiresAt when its lock lapses
	// (unix seconds), when the quote is Stripe's. QuoteID is the processor's locked quote the payment is bound
	// to, "" for a price shown and not yet bound. Increment is the minor-unit step the
	// amount was rounded up to. Disclosure is the sentence the buyer is shown.
	Source        string  `json:"source"`
	FXFee         string  `json:"fxFee"`
	ExchangeRate  float64 `json:"exchangeRate,omitempty"`
	LockExpiresAt int64   `json:"lockExpiresAt,omitempty"`
	QuoteID       string  `json:"quoteId,omitempty"`
	// ReferenceRate and ReferenceProvider are the market reference Stripe measured its
	// rate against (the ECB's), recorded with the bound quote.
	ReferenceRate     float64 `json:"referenceRate,omitempty"`
	ReferenceProvider string  `json:"referenceProvider,omitempty"`
	BaseRate          float64 `json:"baseRate,omitempty"`
	// FeeRate and Premium are the processor's conversion fee and lock premium, as
	// fractions: costs to Hanzo, recorded and never part of Amount.
	FeeRate    float64 `json:"feeRate,omitempty"`
	Premium    float64 `json:"premium,omitempty"`
	Increment  int64   `json:"increment"`
	Disclosure string  `json:"disclosure"`
}

// Disclosure is the line shown with every local price.
const Disclosure = "Local price follows the exchange rate and can change at renewal"

// Step is one step of the reason chain.
type Step struct {
	Step    string `json:"step"`
	Applied bool   `json:"applied"`
	Why     string `json:"why"`
}

// buckets is how many places Bucket has.
const buckets = 100

// Bucket is the buyer's place in 0-99, stable per (org, key).
func Bucket(org, key string) int {
	h := sha256.Sum256([]byte(strings.ToLower(org) + "\x00" + strings.ToLower(key)))
	return int(binary.BigEndian.Uint64(h[:8]) % buckets)
}

// Usable says processor t can take this checkout at all: switched on, able to take it
// as the caller found, and, where the policy lists accounts for it, holding one that is
// on and takes cards in the checkout's currency.
func (p Policy) Usable(t processor.ProcessorType, in Input) bool {
	return p.unusable(t, in) == ""
}

// unusable says why t cannot take this checkout, or "" when it can.
func (p Policy) unusable(t processor.ProcessorType, in Input) string {
	if !p.On(t) {
		return string(t) + " is switched off"
	}
	for _, c := range in.Capable {
		if c.Processor == t && !c.OK {
			if c.Why != "" {
				return string(t) + " excluded: " + c.Why
			}
			return string(t) + " excluded: it cannot take this charge"
		}
	}
	var mine, ok int
	for _, a := range p.Accounts {
		if a.Processor != string(t) {
			continue
		}
		mine++
		if a.On && a.Cards && (a.Currency == "" || a.Currency == strings.ToLower(in.Currency)) {
			ok++
		}
	}
	if mine > 0 && ok == 0 {
		return string(t) + " excluded: none of its accounts takes cards in " + strings.ToUpper(in.Currency)
	}
	return ""
}

func (p Policy) ruled(proc string, in Input) (processor.ProcessorType, bool) {
	t := processor.ProcessorType(proc)
	return t, p.Usable(t, in)
}

// Decide places one buyer, and says why step by step. The order is the policy and
// it is fixed: (1) a saved card stays where it was saved; (2) the merchant: a processor
// that cannot take the charge is out of every later step; (3) the method the buyer
// chose; (4) the admin's overrides: currency, buyer country, then card issuing country
// and brand where that metadata is known; (5) the payer's earlier placement when
// stickiness is on; (6) the split weight; (7) the fallback, which the caller applies
// only before a payment exists.
func (p Policy) Decide(in Input) Decision {
	country := strings.ToUpper(strings.TrimSpace(in.Country))
	cur := strings.ToLower(strings.TrimSpace(in.Currency))
	method := strings.ToLower(strings.TrimSpace(in.Method))
	issuer := strings.ToUpper(strings.TrimSpace(in.IssuerCountry))
	brand := strings.ToLower(strings.TrimSpace(in.Brand))
	d := Decision{Country: country}
	decided := false
	step := func(name string, applied bool, why string) {
		d.Chain = append(d.Chain, Step{name, applied, why})
	}
	set := func(t processor.ProcessorType, reason, name string) {
		d.Processor, d.Reason, d.Rule, decided = t, reason, name, true
	}

	// 1. saved
	if in.Saved != "" && (method == "" || method == "card") && p.On(in.Saved) {
		set(in.Saved, "saved", "saved")
		step("saved", true, "a card is saved at "+string(in.Saved)+", so the charge stays there whatever the policy says")
	} else if in.Saved != "" && method != "" && method != "card" {
		step("saved", false, "a card is saved at "+string(in.Saved)+", but the buyer chose "+method)
	} else if in.Saved != "" {
		step("saved", false, "a card is saved at "+string(in.Saved)+", but "+string(in.Saved)+" is switched off")
	} else {
		step("saved", false, "no saved method")
	}

	// 2. eligibility
	var out []string
	for _, r := range p.Processors {
		if !takesCards(r.Processor) {
			continue
		}
		if why := p.unusable(processor.ProcessorType(r.Processor), in); why != "" {
			out = append(out, why)
		}
	}
	if len(out) > 0 {
		step("eligibility", true, strings.Join(out, "; "))
	} else {
		step("eligibility", false, "every processor that is on can take this charge")
	}

	// 3. explicit method
	if !decided && method != "" && method != "card" {
		want := processor.Stripe
		if method == "cash_app" {
			want = processor.Square
		}
		if p.Usable(want, in) {
			set(want, "method", "method")
			step("method", true, "the buyer chose "+method+", which "+string(want)+" takes")
		} else {
			step("method", false, "the buyer chose "+method+" but "+string(want)+" cannot take it here")
		}
	} else if decided {
		step("method", false, "skipped: already decided")
	} else {
		step("method", false, "the buyer has chosen no particular method")
	}

	// 4. overrides
	if decided {
		step("overrides", false, "skipped: already decided")
	} else {
		var why []string
		try := func(kind, key, proc, rule string) bool {
			t, ok := p.ruled(proc, in)
			if !ok {
				why = append(why, kind+" "+key+" -> "+proc+" ignored: "+proc+" cannot take this charge")
				return false
			}
			set(t, rule, rule)
			why = append(why, kind+" "+key+" -> "+proc)
			return true
		}
		if cur != "" {
			for _, r := range p.CurrencyRules {
				if r.Currency == cur && try("currency", cur, r.Processor, "currency") {
					break
				}
			}
		}
		if !decided && country != "" {
			for _, r := range p.CountryRules {
				if r.Country == country && try("buyer country", country, r.Processor, "country") {
					break
				}
			}
		}
		if !decided && issuer != "" {
			for _, r := range p.IssuerCountryRules {
				if r.Country == issuer && try("card issued in", issuer, r.Processor, "issuer") {
					break
				}
			}
		}
		if !decided && brand != "" {
			for _, r := range p.BrandRules {
				if r.Brand == brand && try("card brand", brand, r.Processor, "brand") {
					break
				}
			}
		}
		cardRules := len(p.IssuerCountryRules)+len(p.BrandRules) > 0
		if cardRules && issuer == "" && brand == "" {
			why = append(why, "card rules: not applicable: card metadata unknown before selection")
		}
		switch {
		case decided:
			step("overrides", true, strings.Join(why, "; "))
		case len(why) > 0:
			step("overrides", false, strings.Join(why, "; "))
		default:
			step("overrides", false, "no rule matches")
		}
	}

	// 5. sticky
	switch {
	case decided:
		step("sticky", false, "skipped: already decided")
	case !p.Sticky:
		step("sticky", false, "customer affinity is off")
	case in.Assigned == "":
		step("sticky", false, "this payer has not been placed yet")
	case p.Usable(in.Assigned, in):
		set(in.Assigned, "assigned", "assigned")
		step("sticky", true, "placed on "+string(in.Assigned)+" before, and it can take this charge")
	default:
		step("sticky", false, "placed on "+string(in.Assigned)+" before, but it cannot take this charge now; the placement is kept for the next eligible checkout")
	}

	// 6. weight
	var cut []string
	capability := false
	if decided {
		step("weight", false, "skipped: already decided")
	} else {
		var cand []ProcessorRule
		total := 0
		for _, r := range p.Processors {
			if !takesCards(r.Processor) {
				continue
			}
			if why := p.unusable(processor.ProcessorType(r.Processor), in); why != "" {
				// A processor cut from the checkout, share or none, is why the rest decide.
				cut = append(cut, why)
				capability = capability || p.On(processor.ProcessorType(r.Processor))
				continue
			}
			if r.Weight > 0 {
				cand = append(cand, r)
				total += r.Weight
			}
		}
		switch {
		case len(cand) == 0:
			step("weight", false, "no processor with a share can take this charge; the fallback decides")
		case len(cand) == 1:
			reason := "split"
			why := "the only processor with a share is " + cand[0].Processor
			if len(cut) > 0 {
				reason, why = "toggle", cand[0].Processor+" is the only processor with a share that can take this charge ("+strings.Join(cut, "; ")+")"
				if capability {
					reason = "merchant"
				}
			}
			set(processor.ProcessorType(cand[0].Processor), reason, reason)
			step("weight", true, why)
		default:
			// The buyer's bucket (0-99) scaled to the eligible weights: a processor takes the
			// buckets from its running total to the next, in the policy's order.
			pos, run, shares := Bucket(in.Org, in.Key)*total/buckets, 0, make([]string, 0, len(cand))
			chosen := cand[len(cand)-1]
			picked := false
			for _, r := range cand {
				shares = append(shares, r.Processor+" "+strconvI(r.Weight))
				run += r.Weight
				if !picked && pos < run {
					chosen, picked = r, true
				}
			}
			set(processor.ProcessorType(chosen.Processor), "split", "split")
			step("weight", true, "bucket "+strconvI(Bucket(in.Org, in.Key))+" of "+strconvI(buckets)+" falls on "+chosen.Processor+" among "+strings.Join(shares, ", "))
		}
	}

	// 7. fallback: when nothing with a share could take the charge, the first processor
	// of the admin's fallback order (else the card processors in the policy's order) that
	// can; the caller applies the same order again if the chosen one is down.
	if decided {
		step("fallback", false, "not needed: the chosen processor can take the charge")
	} else {
		for _, name := range p.FallbackOrder() {
			if t := processor.ProcessorType(name); p.Usable(t, in) {
				// When the processors with a share were cut, the reason is the cut: the
				// merchant's account, or the switch.
				reason := "fallback"
				if len(cut) > 0 {
					reason = "toggle"
					if capability {
						reason = "merchant"
					}
				}
				set(t, reason, reason)
				step("fallback", true, name+" is the first processor in the fallback order that can take this charge")
				break
			}
		}
		if !decided {
			for _, r := range p.Processors {
				if r.On && takesCards(r.Processor) {
					set(processor.ProcessorType(r.Processor), "none-eligible", "toggle")
					break
				}
			}
			step("fallback", true, "no processor can take this charge; "+string(d.Processor)+" is tried and the caller answers if it is down")
		}
	}

	d.Methods = p.Methods(d.Processor, country)
	d.Alternatives = []string{}
	if d.Reason == "saved" && d.Processor == processor.Stripe {
		// A card already saved at Stripe is topped up through the saved-card path, not a
		// fresh Payment Element: the plain card form, which also saves it again.
		d.Methods = p.wallets([]string{"card", "apple_pay", "google_pay"})
	}
	return d
}

func strconvI(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

// wallets drops the wallet entries an admin has switched off.
func (p Policy) wallets(m []string) []string {
	out := make([]string, 0, len(m))
	for _, x := range m {
		if (x == "apple_pay" || x == "google_pay" || x == "cash_app") && !p.MethodOn(x) {
			continue
		}
		out = append(out, x)
	}
	return out
}

// Methods are what the checkout mounts for a processor: Square's card form with
// the wallets (and Cash App Pay in the US), or Stripe's Payment Element, which
// offers each country's native methods, or Stripe's plain card form when local
// methods are off.
func (p Policy) Methods(t processor.ProcessorType, country string) []string {
	if t == processor.Square {
		m := []string{"card", "apple_pay", "google_pay"}
		if strings.EqualFold(country, "US") {
			m = append(m, "cash_app")
		}
		return p.wallets(m)
	}
	if p.LocalOn {
		return []string{"payment_element"}
	}
	return p.wallets([]string{"card", "apple_pay", "google_pay"})
}

// countryCurrency is the currency each country's buyers are shown prices and local
// methods in, so Stripe's local methods (UPI in INR, Kakao Pay in KRW, Pix in BRL,
// WeChat Pay in CNY, ...) appear. Every value is a currency in Stripe's presentment
// list for this account (stripe.Presentment, from https://docs.stripe.com/currencies):
// a country whose own currency Stripe cannot present is absent and takes "usd", as does
// a dollarised one. The euro area, and the markets Stripe's euro methods (iDEAL,
// Bancontact, SEPA debit, EPS, ...) reach, map to "eur". Sanctioned jurisdictions
// (processor.Sanctioned) are absent: no fiat processor here takes a payment from them.
var countryCurrency = map[string]string{
	"AD": "eur", "AE": "aed", "AF": "afn", "AG": "xcd", "AI": "xcd", "AL": "all",
	"AM": "amd", "AO": "aoa", "AR": "ars", "AT": "eur", "AU": "aud", "AW": "awg",
	"AX": "eur", "AZ": "azn", "BA": "bam", "BB": "bbd", "BD": "bdt", "BE": "eur",
	"BF": "xof", "BG": "eur", "BI": "bif", "BJ": "xof", "BL": "eur", "BM": "bmd",
	"BN": "bnd", "BO": "bob", "BR": "brl", "BS": "bsd", "BV": "nok", "BW": "bwp",
	"BZ": "bzd", "CA": "cad", "CC": "aud", "CD": "cdf", "CF": "xaf", "CG": "xaf",
	"CH": "chf", "CI": "xof", "CK": "nzd", "CL": "clp", "CM": "xaf", "CN": "cny",
	"CO": "cop", "CR": "crc", "CV": "cve", "CW": "xcg", "CX": "aud", "CY": "eur",
	"CZ": "czk", "DE": "eur", "DJ": "djf", "DK": "dkk", "DM": "xcd", "DO": "dop",
	"DZ": "dzd", "EE": "eur", "EG": "egp", "EH": "mad", "ES": "eur", "ET": "etb",
	"FI": "eur", "FJ": "fjd", "FK": "fkp", "FO": "dkk", "FR": "eur", "GA": "xaf",
	"GB": "gbp", "GD": "xcd", "GE": "gel", "GF": "eur", "GG": "gbp", "GI": "gip",
	"GL": "dkk", "GM": "gmd", "GN": "gnf", "GP": "eur", "GQ": "xaf", "GR": "eur",
	"GS": "gbp", "GT": "gtq", "GW": "xof", "GY": "gyd", "HK": "hkd", "HM": "aud",
	"HN": "hnl", "HR": "eur", "HT": "htg", "HU": "huf", "ID": "idr", "IE": "eur",
	"IL": "ils", "IM": "gbp", "IN": "inr", "IS": "isk", "IT": "eur", "JE": "gbp",
	"JM": "jmd", "JP": "jpy", "KE": "kes", "KG": "kgs", "KH": "khr", "KI": "aud",
	"KM": "kmf", "KN": "xcd", "KR": "krw", "KY": "kyd", "KZ": "kzt", "LA": "lak",
	"LB": "lbp", "LC": "xcd", "LI": "chf", "LK": "lkr", "LR": "lrd", "LS": "lsl",
	"LT": "eur", "LU": "eur", "LV": "eur", "MA": "mad", "MC": "eur", "MD": "mdl",
	"ME": "eur", "MF": "eur", "MG": "mga", "MK": "mkd", "ML": "xof", "MM": "mmk",
	"MN": "mnt", "MO": "mop", "MQ": "eur", "MS": "xcd", "MT": "eur", "MU": "mur",
	"MV": "mvr", "MW": "mwk", "MX": "mxn", "MY": "myr", "MZ": "mzn", "NA": "nad",
	"NC": "xpf", "NE": "xof", "NF": "aud", "NG": "ngn", "NI": "nio", "NL": "eur",
	"NO": "nok", "NP": "npr", "NR": "aud", "NU": "nzd", "NZ": "nzd", "PA": "pab", "PE": "pen",
	"PF": "xpf", "PG": "pgk", "PH": "php", "PK": "pkr", "PL": "pln", "PM": "eur",
	"PN": "nzd", "PS": "ils", "PT": "eur", "PY": "pyg", "QA": "qar", "RE": "eur",
	"RO": "ron", "RS": "rsd", "RW": "rwf", "SA": "sar", "SB": "sbd", "SC": "scr",
	"SE": "sek", "SG": "sgd", "SH": "shp", "SI": "eur", "SJ": "nok", "SK": "eur",
	"SL": "sle", "SM": "eur", "SN": "xof", "SO": "sos", "SR": "srd", "SX": "xcg",
	"SZ": "szl", "TD": "xaf", "TF": "eur", "TG": "xof", "TH": "thb", "TJ": "tjs",
	"TK": "nzd", "TO": "top", "TR": "try", "TT": "ttd", "TV": "aud", "TW": "twd",
	"TZ": "tzs", "UA": "uah", "UG": "ugx", "UY": "uyu", "UZ": "uzs", "VA": "eur",
	"VC": "xcd", "VN": "vnd", "VU": "vuv", "WF": "xpf", "WS": "wst", "YE": "yer",
	"YT": "eur", "ZA": "zar", "ZM": "zmw",
}

// LocalCurrency is the currency a buyer in country is shown local methods in: the
// policy's entry for the country, else the built-in default, or "usd" when the country
// has none Stripe can present (a card, Link, a wallet or a buy-now-pay-later method
// all take dollars). Amounts are counted in the currency's own minor unit, which is
// not always hundredths: see fx.Step and currency.Type.Decimals.
func (p Policy) LocalCurrency(country string) string {
	c := strings.ToUpper(strings.TrimSpace(country))
	for _, r := range p.LocalCurrencies {
		if r.Country == c {
			return r.Currency
		}
	}
	return DefaultLocalCurrency(c)
}

// DefaultLocalCurrency is the built-in table a country with no policy entry takes.
func DefaultLocalCurrency(country string) string {
	c := strings.ToUpper(strings.TrimSpace(country))
	if processor.Sanctioned(c) {
		return "usd"
	}
	if cur, ok := countryCurrency[c]; ok {
		return cur
	}
	return "usd"
}

// KnownCountry says code is an ISO 3166-1 alpha-2 country.
func KnownCountry(code string) bool {
	return strings.Contains(" "+isoCountries+" ", " "+strings.ToUpper(code)+" ") && len(code) == 2
}

const isoCountries = "AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW"

// BankMethods are the bank payment methods Stripe takes from a buyer in country, in the
// policy's method names; "us_bank_account" is ACH. A method is offered only where the
// account's capability for it is active (processor.Capable) and the policy has it on.
// Netbanking has no Stripe method of its own: Stripe takes Indian bank payments as UPI.
func BankMethods(country string) []string {
	country = strings.ToUpper(strings.TrimSpace(country))
	var out []string
	switch country {
	case "US":
		out = append(out, "us_bank_account")
	case "CA":
		out = append(out, "acss_debit")
	case "GB":
		out = append(out, "bacs_debit")
	case "AU":
		out = append(out, "au_becs_debit")
	case "BR":
		out = append(out, "pix")
	case "IN":
		out = append(out, "upi")
	case "MY":
		out = append(out, "fpx")
	case "NL":
		out = append(out, "ideal")
	case "BE":
		out = append(out, "bancontact")
	case "PL":
		out = append(out, "blik", "p24")
	case "AT":
		out = append(out, "eps")
	case "PT":
		out = append(out, "multibanco")
	}
	if sepaCountries[country] {
		out = append(out, "sepa_debit")
	}
	return out
}

// sepaCountries are the countries of the European Economic Area, whose banks take SEPA Direct
// Debit from Stripe, in euros.
var sepaCountries = map[string]bool{
	"AT": true, "BE": true, "BG": true, "HR": true, "CY": true, "CZ": true, "DK": true, "EE": true, "FI": true, "FR": true,
	"DE": true, "GR": true, "HU": true, "IE": true, "IT": true, "LV": true, "LT": true, "LU": true, "MT": true, "NL": true,
	"PL": true, "PT": true, "RO": true, "SK": true, "SI": true, "ES": true, "SE": true, "NO": true, "IS": true, "LI": true,
}

// DelayedMethod says a method settles after the buyer has left: a bank debit (days), a voucher or a
// bank transfer. A payment opened where one is offered waits for its settlement past the
// hour a card is given, and credits only when the processor reports it settled.
func DelayedMethod(method string) bool {
	switch strings.ToLower(method) {
	case "pix", "boleto", "oxxo", "sepa_debit", "us_bank_account", "acss_debit", "bacs_debit", "au_becs_debit", "multibanco":
		return true
	}
	return false
}

// ACHMaxCents is the most one bank-debit attempt may take, in US cents: a debit can be
// returned for days after it settles, so a single attempt is bounded.
const ACHMaxCents = 500000

// BankMethodNames are the bank payment methods whose availability is read from the
// account (every method BankMethods can name).
func BankMethodNames() []string {
	return []string{"us_bank_account", "acss_debit", "bacs_debit", "au_becs_debit", "sepa_debit", "ideal", "bancontact", "blik", "p24", "eps", "pix", "upi", "fpx", "multibanco"}
}

// CheckoutCurrency is the currency a checkout in country is in when the buyer chose none: the
// country's own when local currencies are on, else dollars.
func (p Policy) CheckoutCurrency(country, explicit string) string {
	if c := strings.ToLower(strings.TrimSpace(explicit)); c != "" {
		return c
	}
	if !p.LocalOn {
		return "usd"
	}
	return p.LocalCurrency(country)
}
