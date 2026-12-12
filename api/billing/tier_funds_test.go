package billing

import (
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"hanzo.ai/commerce/billing/creditledger"
	"hanzo.ai/commerce/billing/tier"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/util/test/ae"
)

// attoFundsLedger is a host-ledger test double with exact 18-dp atto-USD
// precision implementing both creditledger.CreditLedger and
// creditledger.FundsReader, flooring to whole cents (FloorMinor / CentsDown)
// so tests prove no 1-cent rounding drift and exact cash vs granted separation.
type attoFundsLedger struct {
	creditledger.CreditLedger
	mu     sync.RWMutex
	cash   map[string]*big.Int // atto-USD (1e18 = $1)
	credit map[string]*big.Int // atto-USD (1e18 = $1)
}

func newAttoFundsLedger() *attoFundsLedger {
	return &attoFundsLedger{
		CreditLedger: creditledger.NewMemCreditLedger(),
		cash:         map[string]*big.Int{},
		credit:       map[string]*big.Int{},
	}
}

var _ creditledger.FundsReader = (*attoFundsLedger)(nil)

func (l *attoFundsLedger) key(org, subject, cur string, test bool) string {
	if subject == "" {
		subject = org
	}
	return org + "|" + subject + "|" + cur + "|" + map[bool]string{true: "test", false: "live"}[test]
}

// setAtto sets exact cash and granted-credit atto-USD balances (1e18 = $1.00).
func (l *attoFundsLedger) setAtto(org, subject string, cashAtto, creditAtto *big.Int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := l.key(org, subject, "usd", false)
	l.cash[k] = new(big.Int).Set(cashAtto)
	l.credit[k] = new(big.Int).Set(creditAtto)
}

var attoPerCent = new(big.Int).Exp(big.NewInt(10), big.NewInt(16), nil)

func floorAttoToCents(v *big.Int) int64 {
	if v == nil || v.Sign() == 0 {
		return 0
	}
	return new(big.Int).Div(v, attoPerCent).Int64()
}

func formatAttoUSD(v *big.Int) string {
	if v == nil || v.Sign() == 0 {
		return "0"
	}
	r := new(big.Rat).SetFrac(v, new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil))
	s := r.FloatString(18)
	// Trim trailing zeros and optional trailing dot.
	end := len(s)
	for end > 0 && s[end-1] == '0' {
		end--
	}
	if end > 0 && s[end-1] == '.' {
		end--
	}
	return s[:end]
}

func (l *attoFundsLedger) Balance(_ context.Context, org, subject, cur string, test bool) (int64, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	k := l.key(org, subject, cur, test)
	total := new(big.Int)
	if c := l.cash[k]; c != nil {
		total.Add(total, c)
	}
	if g := l.credit[k]; g != nil {
		total.Add(total, g)
	}
	return floorAttoToCents(total), nil
}

func (l *attoFundsLedger) Funds(_ context.Context, org, subject, cur string, test bool) (creditledger.Funds, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	k := l.key(org, subject, cur, test)
	cash := new(big.Int)
	if c := l.cash[k]; c != nil {
		cash.Set(c)
	}
	credit := new(big.Int)
	if g := l.credit[k]; g != nil {
		credit.Set(g)
	}
	total := new(big.Int).Add(cash, credit)
	return creditledger.Funds{
		CashCents:   floorAttoToCents(cash),
		CreditCents: floorAttoToCents(credit),
		TotalCents:  floorAttoToCents(total),
		CashUSD:     formatAttoUSD(cash),
		CreditUSD:   formatAttoUSD(credit),
		TotalUSD:    formatAttoUSD(total),
	}, nil
}

func mustAtto(t *testing.T, s string) *big.Int {
	t.Helper()
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		t.Fatalf("invalid big.Int %q", s)
	}
	return v
}

func installTestLedger(t *testing.T, l creditledger.CreditLedger) {
	t.Helper()
	prev := creditledger.Get()
	creditledger.Set(l)
	t.Cleanup(func() { creditledger.Set(prev) })
}

// TestReadTier_FractionalAttoFloorAndGrantedOnly proves:
//  1. A fractional atto-USD balance like $62.596421 floors via FloorMinor to
//     6259 cents (never rounded up to 6260), matching /v1/billing/balance and
//     /v1/billing/credit-balance/breakdown.
//  2. A granted-only org NEVER reports granted credit as prepaidAvailable:
//     prepaidAvailable == 0, creditsRemaining == 6259, grantedAvailable == 6259,
//     totalAvailable == 6259, effectiveAvailable == 6259.
func TestReadTier_FractionalAttoFloorAndGrantedOnly(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()

	led := newAttoFundsLedger()
	installTestLedger(t, led)

	org := moneyOrg("tier-granted-floor")
	const user = "tier-granted-floor/jason"

	// $62.596421 in granted credit, $0.00 in paid cash.
	led.setAtto(org.Name, user, big.NewInt(0), mustAtto(t, "62596421000000000000"))

	view, err := ReadTier(context.Background(), org, user)
	if err != nil {
		t.Fatalf("ReadTier: %v", err)
	}

	b := view.Balance
	if b.PrepaidAvailable != 0 {
		t.Fatalf("prepaidAvailable = %d, want 0 (granted credit must never be mislabeled as prepaid cash)", b.PrepaidAvailable)
	}
	if b.CreditsRemaining != 6259 {
		t.Fatalf("creditsRemaining = %d, want 6259 (floored, never 6260)", b.CreditsRemaining)
	}
	if b.GrantedAvailable != 6259 {
		t.Fatalf("grantedAvailable = %d, want 6259", b.GrantedAvailable)
	}
	if b.TotalAvailable != 6259 {
		t.Fatalf("totalAvailable = %d, want 6259", b.TotalAvailable)
	}
	if b.EffectiveAvailable != 6259 {
		t.Fatalf("effectiveAvailable = %d, want 6259", b.EffectiveAvailable)
	}
	if b.PrepaidAvailableUsd != "0" || b.GrantedAvailableUsd != "62.596421" || b.TotalAvailableUsd != "62.596421" {
		t.Fatalf("usd fields = (prepaid=%q granted=%q total=%q), want (0, 62.596421, 62.596421)",
			b.PrepaidAvailableUsd, b.GrantedAvailableUsd, b.TotalAvailableUsd)
	}

	// Verify GET /v1/billing/tier and GET /v1/billing/balance agree to the exact floored cent.
	reqTier := httptest.NewRequest(http.MethodGet, "/v1/billing/tier?user="+user, nil)
	wTier := driveSeeded(tierSeed(org), "/v1/billing/tier", reqTier, GetTier)
	if wTier.StatusCode != 200 {
		t.Fatalf("GetTier status = %d", wTier.StatusCode)
	}
	var tierJSON struct {
		Balance TierBalance `json:"balance"`
	}
	tierBytes, _ := io.ReadAll(wTier.Body)
	if err := json.Unmarshal(tierBytes, &tierJSON); err != nil {
		t.Fatalf("unmarshal tier: %v", err)
	}

	reqBal := httptest.NewRequest(http.MethodGet, "/v1/billing/balance?user="+user, nil)
	wBal := driveSeeded(tierSeed(org), "/v1/billing/balance", reqBal, GetBalance)
	if wBal.StatusCode != 200 {
		t.Fatalf("GetBalance status = %d", wBal.StatusCode)
	}
	var balJSON map[string]any
	balBytes, _ := io.ReadAll(wBal.Body)
	if err := json.Unmarshal(balBytes, &balJSON); err != nil {
		t.Fatalf("unmarshal balance: %v", err)
	}

	if got := int64(balJSON["available"].(float64)); got != int64(tierJSON.Balance.TotalAvailable) || got != 6259 {
		t.Fatalf("balance.available=%d vs tier.totalAvailable=%d, want both 6259", got, tierJSON.Balance.TotalAvailable)
	}
	if got := int64(balJSON["prepaidAvailable"].(float64)); got != 0 {
		t.Fatalf("balance.prepaidAvailable=%d, want 0", got)
	}
	if got := int64(balJSON["grantedAvailable"].(float64)); got != 6259 {
		t.Fatalf("balance.grantedAvailable=%d, want 6259", got)
	}
}

// TestReadTier_PaidMonthlyPlanAndPrepaidCash proves a paid monthly plan
// subscriber with real prepaid cash reports tier=Pro, prepaidAvailable > 0,
// and grantedAvailable == 0.
func TestReadTier_PaidMonthlyPlanAndPrepaidCash(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()

	led := creditledger.NewMemCreditLedger()
	installTestLedger(t, led)

	org := moneyOrg("tier-paid-cash")
	db := tierDeriveDB(org)
	const user = "tier-paid-cash/paige"

	seedSub(t, db, user, "dev", subscription.Active, "stripe", "inv_paid_1")
	if _, _, err := led.Credit(context.Background(), creditledger.CreditInput{
		Org:            org.Name,
		Subject:        user,
		Currency:       "usd",
		Reason:         "card top-up",
		IdempotencyKey: "pay_cash_1",
		AmountCents:    5000,
		Cash:           true,
	}); err != nil {
		t.Fatalf("Credit cash: %v", err)
	}

	view, err := ReadTier(context.Background(), org, user)
	if err != nil {
		t.Fatalf("ReadTier: %v", err)
	}
	if view.Tier.Name != tier.Pro {
		t.Fatalf("tier = %q, want %q", view.Tier.Name, tier.Pro)
	}
	if view.Balance.PrepaidAvailable != 5000 {
		t.Fatalf("prepaidAvailable = %d, want 5000", view.Balance.PrepaidAvailable)
	}
	if view.Balance.CreditsRemaining != 0 || view.Balance.GrantedAvailable != 0 {
		t.Fatalf("creditsRemaining=%d grantedAvailable=%d, want 0", view.Balance.CreditsRemaining, view.Balance.GrantedAvailable)
	}
	if view.Balance.TotalAvailable != 5000 || view.Balance.EffectiveAvailable != 5000 {
		t.Fatalf("total=%d effective=%d, want 5000", view.Balance.TotalAvailable, view.Balance.EffectiveAvailable)
	}
	if view.Balance.PrepaidAvailableUsd != "50" || view.Balance.GrantedAvailableUsd != "0" || view.Balance.TotalAvailableUsd != "50" {
		t.Fatalf("usd = (%q, %q, %q), want (50, 0, 50)",
			view.Balance.PrepaidAvailableUsd, view.Balance.GrantedAvailableUsd, view.Balance.TotalAvailableUsd)
	}
}

// TestReadTier_MixedCashAndGrantedCredit proves a wallet holding both paid cash
// and promotional granted credit separates them cleanly and floors each bucket
// and the combined total identically to FloorMinor.
func TestReadTier_MixedCashAndGrantedCredit(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()

	led := newAttoFundsLedger()
	installTestLedger(t, led)

	org := moneyOrg("tier-mixed")
	const user = "tier-mixed/morgan"

	// $25.004 cash + $62.597 credit = $87.601 total.
	// FloorMinor: cash=2500, credit=6259, total=8760 (NOT 2500+6260=8760 by accident,
	// and never rounding credit up to 6260).
	led.setAtto(org.Name, user, mustAtto(t, "25004000000000000000"), mustAtto(t, "62597000000000000000"))

	view, err := ReadTier(context.Background(), org, user)
	if err != nil {
		t.Fatalf("ReadTier: %v", err)
	}
	b := view.Balance
	if b.PrepaidAvailable != currency.Cents(2500) {
		t.Fatalf("prepaidAvailable = %d, want 2500", b.PrepaidAvailable)
	}
	if b.CreditsRemaining != currency.Cents(6259) || b.GrantedAvailable != currency.Cents(6259) {
		t.Fatalf("creditsRemaining=%d grantedAvailable=%d, want 6259", b.CreditsRemaining, b.GrantedAvailable)
	}
	if b.TotalAvailable != currency.Cents(8760) || b.EffectiveAvailable != 8760 {
		t.Fatalf("total=%d effective=%d, want 8760", b.TotalAvailable, b.EffectiveAvailable)
	}
	if b.PrepaidAvailableUsd != "25.004" || b.GrantedAvailableUsd != "62.597" || b.TotalAvailableUsd != "87.601" {
		t.Fatalf("usd = (%q, %q, %q), want (25.004, 62.597, 87.601)",
			b.PrepaidAvailableUsd, b.GrantedAvailableUsd, b.TotalAvailableUsd)
	}

	// Also prove MemCreditLedger mixed cash + promo grants.
	mem := creditledger.NewMemCreditLedger()
	installTestLedger(t, mem)
	org2 := moneyOrg("tier-mixed-mem")
	const user2 = "tier-mixed-mem/alex"

	if _, _, err := mem.Credit(context.Background(), creditledger.CreditInput{
		Org: org2.Name, Subject: user2, Currency: "usd", Reason: "card", IdempotencyKey: "c1", AmountCents: 3000, Cash: true,
	}); err != nil {
		t.Fatalf("credit cash: %v", err)
	}
	if _, _, err := mem.Credit(context.Background(), creditledger.CreditInput{
		Org: org2.Name, Subject: user2, Currency: "usd", Reason: "promo", IdempotencyKey: "g1", AmountCents: 1500, Cash: false,
	}); err != nil {
		t.Fatalf("credit promo: %v", err)
	}
	v2, err := ReadTier(context.Background(), org2, user2)
	if err != nil {
		t.Fatalf("ReadTier(mem): %v", err)
	}
	if v2.Balance.PrepaidAvailable != 3000 || v2.Balance.GrantedAvailable != 1500 || v2.Balance.CreditsRemaining != 1500 || v2.Balance.TotalAvailable != 4500 || v2.Balance.EffectiveAvailable != 4500 {
		t.Fatalf("mem mixed balance = %+v, want prepaid=3000 granted=1500 total=4500", v2.Balance)
	}
}
