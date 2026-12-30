// Package kraken implements the Kraken exchange CryptoProcessor for Hanzo Commerce.
//
// Why Kraken for crypto payments:
//   - Calling POST /0/private/DepositAddresses with new=true mints a fresh,
//     single-use deposit address from our Kraken exchange account for each
//     crypto payment (1 address per payment).
//   - Deposits into Kraken addresses are swept by Kraken into exchange
//     liquidity pools behind the scenes, so external observers cannot track a
//     single merchant treasury wallet or correlate payments across customers.
package kraken

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hanzo.ai/money"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
)

const (
	defaultBaseURL = "https://api.kraken.com"
	defaultTimeout = 15 * time.Second
)

var supportedChains = []string{
	"ethereum",
	"base",
	"arbitrum",
	"optimism",
	"polygon",
	"avalanche",
	"solana",
	"bitcoin",
	"ton",
	"xrpl",
	"litecoin",
	"dogecoin",
	"cardano",
	"sui",
	"polkadot",
	"cosmos",
	"stellar",
	"bitcoincash",
	"tron",
	"hedera",
	"bsc",
}

var supportedCurrencies = []currency.Type{
	currency.BTC,
	currency.XBT,
	currency.ETH,
	"sol",
	"usdc",
	"usdt",
	"rlusd",
	"dai",
	"pyusd",
	"ton",
	"xrp",
	"avax",
	"pol",
	"matic",
	"ltc",
	"doge",
	"xdg",
	"ada",
	"sui",
	"link",
	"aave",
	"uni",
	"dot",
	"atom",
	"xlm",
	"bch",
	"trx",
	"hbar",
	"bnb",
}

// Config holds Kraken API credentials and options.
type Config struct {
	APIKey             string
	APISecret          string
	APIURL             string
	OTP                string
	Timeout            time.Duration
	AutoSellUSD        *bool
	NonStableSpreadBps *int
}

var (
	globalNonceMu   sync.Mutex
	globalLastNonce int64
)

// Processor implements processor.PaymentProcessor and processor.CryptoProcessor
// backed by the Kraken Exchange Funding REST API.
type Processor struct {
	*processor.BaseProcessor
	apiKey     string
	apiSecret  []byte
	baseURL    string
	otp        string
	httpClient *http.Client

	methodMu    sync.RWMutex
	methodCache map[string][]DepositMethod

	poolMu           sync.Mutex
	pools            map[string]*addressPool
	retired          map[string]bool
	pendingReplenish map[string]poolTarget

	tickerMu    sync.RWMutex
	tickerCache map[string]cachedPrice

	pairMu      sync.RWMutex
	pairCache   map[string]assetPairInfo
	pairCacheAt time.Time

	liqMu       sync.Mutex
	liquidated  map[string]processor.LiquidationResult
	liqInFlight map[string]bool
	permWarned  atomic.Bool

	discoveredMu    sync.RWMutex
	discoveredPairs []processor.CryptoAssetPair
	discoveredAt    time.Time

	autoSellOverride  *bool
	spreadBpsOverride *int
}

// DepositMethod represents a single entry returned by Kraken's
// /0/private/DepositMethods endpoint.
type DepositMethod struct {
	Method     string      `json:"method"`
	Limit      interface{} `json:"limit"`
	Fee        string      `json:"fee,omitempty"`
	GenAddress bool        `json:"gen-address"`
	Minimum    string      `json:"minimum,omitempty"`
}

// DepositAddress represents a single entry returned by Kraken's
// /0/private/DepositAddresses endpoint.
type DepositAddress struct {
	Address  string      `json:"address"`
	ExpireTm interface{} `json:"expiretm"`
	New      bool        `json:"new"`
	Tag      string      `json:"tag,omitempty"`
	Memo     string      `json:"memo,omitempty"`
}

// DepositRecord represents a single entry returned by Kraken's
// /0/private/DepositStatus endpoint.
type DepositRecord struct {
	Method  string `json:"method"`
	AClass  string `json:"aclass"`
	Asset   string `json:"asset"`
	RefID   string `json:"refid"`
	TxID    string `json:"txid"`
	Info    string `json:"info"`
	Amount  string `json:"amount"`
	Fee     string `json:"fee"`
	Time    int64  `json:"time"`
	Status  string `json:"status"`
	StatusP string `json:"status-prop,omitempty"`
}

type krakenEnvelope struct {
	Error  []string        `json:"error"`
	Result json.RawMessage `json:"result"`
}

// init registers the processor unconfigured: its credentials come from the policy's
// kraken account (Configure), at runtime, never from the environment.
func init() {
	processor.Register(NewProcessor(Config{}))
}

// NewProcessor creates a Kraken processor instance from the given Config.
func NewProcessor(cfg Config) *Processor {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.APIURL), "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	p := &Processor{
		BaseProcessor:     processor.NewBaseProcessor(processor.Kraken, supportedCurrencies),
		apiKey:            strings.TrimSpace(cfg.APIKey),
		baseURL:           baseURL,
		otp:               strings.TrimSpace(cfg.OTP),
		httpClient:        &http.Client{Timeout: timeout},
		methodCache:       make(map[string][]DepositMethod),
		pools:             make(map[string]*addressPool),
		retired:           make(map[string]bool),
		pendingReplenish:  make(map[string]poolTarget),
		tickerCache:       make(map[string]cachedPrice),
		liquidated:        make(map[string]processor.LiquidationResult),
		liqInFlight:       make(map[string]bool),
		autoSellOverride:  cfg.AutoSellUSD,
		spreadBpsOverride: cfg.NonStableSpreadBps,
	}
	p.configureCredentials(cfg.APIKey, cfg.APISecret)
	return p
}

// Configure reloads credentials at runtime, preserving the rolling pool cursor,
// retired address set and method cache when the account key and API origin match.
func (p *Processor) Configure(cfg Config) {
	nextURL := p.baseURL
	if strings.TrimSpace(cfg.APIURL) != "" {
		nextURL = strings.TrimRight(strings.TrimSpace(cfg.APIURL), "/")
	}
	changed := nextURL != p.baseURL || strings.TrimSpace(cfg.APIKey) != p.apiKey
	p.baseURL = nextURL
	if strings.TrimSpace(cfg.OTP) != "" {
		p.otp = strings.TrimSpace(cfg.OTP)
	}
	p.configureCredentials(cfg.APIKey, cfg.APISecret)
	if changed {
		p.methodMu.Lock()
		p.methodCache = make(map[string][]DepositMethod)
		p.methodMu.Unlock()
		p.poolMu.Lock()
		p.pools = make(map[string]*addressPool)
		p.pendingReplenish = make(map[string]poolTarget)
		p.poolMu.Unlock()
		p.discoveredMu.Lock()
		p.discoveredPairs = nil
		p.discoveredAt = time.Time{}
		p.discoveredMu.Unlock()
		p.permWarned.Store(false)
	}
	if cfg.AutoSellUSD != nil {
		p.autoSellOverride = cfg.AutoSellUSD
	}
	if cfg.NonStableSpreadBps != nil {
		p.spreadBpsOverride = cfg.NonStableSpreadBps
	}
}

func (p *Processor) configureCredentials(apiKey, apiSecret string) {
	apiKey = strings.TrimSpace(apiKey)
	apiSecret = strings.TrimSpace(apiSecret)
	if apiKey == "" || apiSecret == "" {
		p.SetConfigured(false)
		return
	}
	decoded, err := base64.StdEncoding.DecodeString(apiSecret)
	if err != nil || len(decoded) == 0 {
		p.SetConfigured(false)
		return
	}
	p.apiKey = apiKey
	p.apiSecret = decoded
	p.SetConfigured(true)
}

// IsAvailable reports whether Kraken API credentials are configured.
func (p *Processor) IsAvailable(ctx context.Context) bool {
	return p.BaseProcessor.IsAvailable(ctx)
}

// SupportedChains returns the blockchain networks supported via Kraken.
func (p *Processor) SupportedChains() []string {
	out := make([]string, len(supportedChains))
	copy(out, supportedChains)
	return out
}

// GenerateAddress requests a brand-new deposit address (new=true) from Kraken
// for the given customer and chain (with token read from processor.TokenFromContext).
//
// Each crypto payment gets its own fresh Kraken deposit address so external
// observers cannot link payments or track a single merchant wallet.
func (p *Processor) GenerateAddress(ctx context.Context, customerID string, chain string) (processor.Wallet, error) {
	if !p.IsAvailable(ctx) {
		return processor.Wallet{}, processor.NewPaymentError(processor.Kraken, "NOT_CONFIGURED",
			"kraken processor is not configured (missing KRAKEN_API_KEY or KRAKEN_API_SECRET)", nil)
	}

	chain = strings.ToLower(strings.TrimSpace(chain))
	if chain == "" {
		chain = "ethereum"
	}
	if !isChainSupported(chain) {
		return processor.Wallet{}, processor.NewPaymentError(processor.Kraken, "UNSUPPORTED_CHAIN",
			fmt.Sprintf("kraken: unsupported chain %q", chain), nil)
	}

	token := strings.ToLower(strings.TrimSpace(processor.TokenFromContext(ctx)))
	asset := krakenAsset(token, chain)

	method, err := p.resolveDepositMethod(ctx, chain, token, asset)
	if err != nil {
		return processor.Wallet{}, err
	}

	chosen, err := p.acquirePoolAddress(ctx, chain, asset, method)
	if err != nil {
		return processor.Wallet{}, err
	}

	tag := strings.TrimSpace(chosen.Tag)
	if tag == "" {
		tag = strings.TrimSpace(chosen.Memo)
	}

	return processor.Wallet{
		Address: chosen.Address,
		ID:      fmt.Sprintf("kraken:%s:%s:%s", chain, strings.ToLower(asset), chosen.Address),
		Tag:     tag,
	}, nil
}

// ListDeposits queries Kraken's /0/private/DepositStatus for recent deposits of
// (chain, token).
func (p *Processor) ListDeposits(ctx context.Context, chain, token string) ([]DepositRecord, error) {
	if !p.IsAvailable(ctx) {
		return nil, processor.NewPaymentError(processor.Kraken, "NOT_CONFIGURED", "kraken processor not configured", nil)
	}
	chain = strings.ToLower(strings.TrimSpace(chain))
	token = strings.ToLower(strings.TrimSpace(token))
	asset := krakenAsset(token, chain)

	form := url.Values{}
	form.Set("asset", asset)
	if chain != "" {
		if method, err := p.resolveDepositMethod(ctx, chain, token, asset); err == nil && method != "" {
			form.Set("method", method)
		}
	}

	var records []DepositRecord
	if err := p.privatePost(ctx, "/0/private/DepositStatus", form, &records); err != nil {
		return nil, err
	}
	return records, nil
}

// GetBalance checks deposits recorded by Kraken for a specific deposit address.
func (p *Processor) GetBalance(ctx context.Context, address string, chain string) (*processor.Balance, error) {
	if !p.IsAvailable(ctx) {
		return nil, processor.NewPaymentError(processor.Kraken, "NOT_CONFIGURED", "kraken processor not configured", nil)
	}
	token := processor.TokenFromContext(ctx)
	records, err := p.ListDeposits(ctx, chain, token)
	if err != nil {
		return nil, err
	}

	var available, pending currency.Cents
	for _, r := range records {
		if !strings.EqualFold(strings.TrimSpace(r.Info), strings.TrimSpace(address)) {
			continue
		}
		cents := parseDecimalToCents(r.Amount)
		switch strings.ToLower(strings.TrimSpace(r.Status)) {
		case "success", "settled":
			available += cents
		case "pending", "initial":
			pending += cents
		}
	}

	return &processor.Balance{
		Available: available,
		Pending:   pending,
		Currency:  currency.USD,
	}, nil
}

// EstimateFee returns 0 for inbound Kraken crypto deposits (payer pays network gas).
func (p *Processor) EstimateFee(ctx context.Context, req processor.PaymentRequest) (currency.Cents, error) {
	return 0, nil
}

// Charge verifies or initiates a crypto deposit payment via Kraken.
func (p *Processor) Charge(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	if !p.IsAvailable(ctx) {
		return nil, processor.NewPaymentError(processor.Kraken, "NOT_CONFIGURED", "kraken processor not configured", nil)
	}
	chain := req.Chain
	if chain == "" {
		chain = "ethereum"
	}
	wallet, err := p.GenerateAddress(ctx, req.CustomerID, chain)
	if err != nil {
		return &processor.PaymentResult{
			Success:      false,
			ErrorMessage: err.Error(),
			Error:        err,
			Status:       "failed",
		}, err
	}
	return &processor.PaymentResult{
		Success:       true,
		TransactionID: wallet.ID,
		ProcessorRef:  wallet.Address,
		Status:        "pending",
		Metadata: map[string]interface{}{
			"depositAddress": wallet.Address,
			"walletId":       wallet.ID,
			"tag":            wallet.Tag,
			"chain":          chain,
		},
	}, nil
}

// Authorize is not supported for push crypto deposits.
func (p *Processor) Authorize(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	return nil, processor.NewPaymentError(processor.Kraken, "NOT_SUPPORTED", "authorize not supported for kraken crypto deposits", nil)
}

// Capture is not supported for push crypto deposits.
func (p *Processor) Capture(ctx context.Context, transactionID string, amount money.Amount) (*processor.PaymentResult, error) {
	return nil, processor.NewPaymentError(processor.Kraken, "NOT_SUPPORTED", "capture not supported for kraken crypto deposits", nil)
}

// Refund is not supported automatically via Deposit APIs.
func (p *Processor) Refund(ctx context.Context, req processor.RefundRequest) (*processor.RefundResult, error) {
	return nil, processor.NewPaymentError(processor.Kraken, "NOT_SUPPORTED", "automated refund not supported for kraken deposit rail", nil)
}

// GetTransaction looks up a deposit by txid or refid in Kraken's DepositStatus.
func (p *Processor) GetTransaction(ctx context.Context, transactionID string) (*processor.Transaction, error) {
	if !p.IsAvailable(ctx) {
		return nil, processor.NewPaymentError(processor.Kraken, "NOT_CONFIGURED", "kraken processor not configured", nil)
	}
	records, err := p.ListDeposits(ctx, "", "usdc")
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		if r.TxID == transactionID || r.RefID == transactionID {
			return &processor.Transaction{
				ID:           r.RefID,
				ProcessorRef: r.TxID,
				Type:         "deposit",
				Amount:       parseDecimalToCents(r.Amount),
				Currency:     currency.Type(strings.ToLower(r.Asset)),
				Status:       strings.ToLower(r.Status),
				CreatedAt:    r.Time,
				UpdatedAt:    r.Time,
			}, nil
		}
	}
	return nil, processor.NewPaymentError(processor.Kraken, "NOT_FOUND", fmt.Sprintf("kraken deposit %q not found", transactionID), nil)
}

// ValidateWebhook validates Kraken webhook callbacks if configured.
func (p *Processor) ValidateWebhook(ctx context.Context, payload []byte, signature string) (*processor.WebhookEvent, error) {
	return nil, processor.ErrWebhookValidationFailed
}

func (p *Processor) fetchDepositAddresses(ctx context.Context, asset, method string, requestNew bool) ([]DepositAddress, error) {
	form := url.Values{}
	form.Set("asset", asset)
	form.Set("method", method)
	if requestNew {
		form.Set("new", "true")
	}

	var addrs []DepositAddress
	if err := p.privatePost(ctx, "/0/private/DepositAddresses", form, &addrs); err != nil {
		return nil, err
	}
	return addrs, nil
}

func (p *Processor) resolveDepositMethod(ctx context.Context, chain, token, asset string) (string, error) {
	// 1. Check the kraken account's explicit overrides first, its settings
	//    depositMethod.<chain>.<token> or depositMethod.<chain>.
	acct := processor.AccountOf(processor.Kraken, "exchange")
	if token != "" {
		if m := strings.TrimSpace(acct.Setting("depositMethod." + chain + "." + token)); m != "" {
			return m, nil
		}
	}
	if m := strings.TrimSpace(acct.Setting("depositMethod." + chain)); m != "" {
		return m, nil
	}

	// 2. Query Kraken's /0/private/DepositMethods for the asset (cached per asset).
	methods, err := p.depositMethodsForAsset(ctx, asset)
	if err != nil {
		return "", err
	}
	if len(methods) == 0 {
		return "", processor.NewPaymentError(processor.Kraken, "NO_DEPOSIT_METHODS",
			fmt.Sprintf("kraken: no deposit methods available for asset %s", asset), nil)
	}

	if matched, ok := matchMethodForChain(methods, chain); ok {
		return matched, nil
	}

	return "", processor.NewPaymentError(processor.Kraken, "UNSUPPORTED_METHOD",
		fmt.Sprintf("kraken: no deposit method on chain %q for asset %s", chain, asset), nil)
}
