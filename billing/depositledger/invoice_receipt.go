package depositledger

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hanzoai/commerce/billing/depositwatch"
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/billinginvoice"
	"github.com/hanzoai/commerce/models/cryptopaymentintent"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/types"
)

// depositInvoiceID returns the deterministic storage ID for a crypto deposit's
// paid receipt invoice. Keyed on the deposit ID (falling back to DedupKey when
// no intent ID is attached) so retries and concurrent replicas never duplicate
// invoices.
func depositInvoiceID(depositKey string) string {
	sum := sha256.Sum256([]byte("crypto-deposit-invoice\x00" + depositKey))
	return "cdepinv_" + hex.EncodeToString(sum[:16])
}

// depositInvoiceKey builds the root-level datastore key (parent = nil) so
// Get(key), GetById(id), and Query(db) all resolve the exact same row on both
// SQLite and Postgres.
func depositInvoiceKey(db *datastore.Datastore, depositKey string) datastore.Key {
	return db.NewKey("billing-invoice", depositInvoiceID(depositKey), 0, nil)
}

// ensureDepositReceiptInvoice idempotently creates and marks paid a
// BillingInvoice receipt when a crypto deposit settles.
//
// When plan activation already created a paid subscription invoice covering the
// entire deposit, no second invoice is emitted. If an overpayment remains for
// wallet credit, or if this is a direct crypto deposit, a paid receipt invoice
// is persisted under depositInvoiceKey so GET /v1/billing/invoices and
// GET /v1/billing/invoices/:id/pdf immediately serve an official receipt.
func ensureDepositReceiptInvoice(
	db *datastore.Datastore,
	c depositwatch.Credit,
	intent *cryptopaymentintent.CryptoPaymentIntent,
	subID string,
	totalCents, consumedCents int64,
) (*billinginvoice.BillingInvoice, error) {
	if db == nil || c.Subject == "" || totalCents <= 0 {
		return nil, nil
	}

	depositKey := strings.TrimSpace(c.IntentID)
	if depositKey == "" {
		depositKey = strings.TrimSpace(c.DedupKey)
	}
	if depositKey == "" {
		return nil, nil
	}

	invKey := depositInvoiceKey(db, depositKey)
	existing := billinginvoice.New(db)
	switch err := existing.Get(invKey); {
	case err == nil:
		return existing, nil
	case errors.Is(err, datastore.ErrNoSuchEntity):
	default:
		return nil, fmt.Errorf("depositledger: check existing deposit invoice %s: %w", depositKey, err)
	}

	receiptCents := totalCents
	if subID != "" {
		subInvs := make([]*billinginvoice.BillingInvoice, 0, 1)
		if _, err := billinginvoice.Query(db).Filter("SubscriptionId=", subID).Limit(1).GetAll(&subInvs); err == nil && len(subInvs) > 0 {
			remainder := totalCents - consumedCents
			if remainder <= 0 {
				return subInvs[0], nil
			}
			receiptCents = remainder
		}
	}

	paymentRef := strings.TrimSpace(c.IntentID)
	if paymentRef == "" {
		paymentRef = strings.TrimSpace(c.TxHash)
	}

	now := time.Now().UTC()
	desc := depositInvoiceDescription(c, intent, subID != "" && receiptCents != totalCents)

	inv := billinginvoice.New(db)
	inv.Parent = nil
	if err := inv.SetKey(invKey); err != nil {
		return nil, fmt.Errorf("depositledger: set deposit invoice key: %w", err)
	}
	inv.UserId = c.Subject
	inv.Currency = currency.USD
	inv.ClientRef = paymentRef
	inv.PeriodStart = now
	inv.PeriodEnd = now
	inv.LineItems = []billinginvoice.LineItem{{
		Id:          "li_cdep_" + paymentRef,
		Type:        billinginvoice.LineOneOff,
		Description: desc,
		Quantity:    1,
		UnitPrice:   receiptCents,
		Amount:      receiptCents,
		Currency:    currency.USD,
		PeriodStart: now,
		PeriodEnd:   now,
	}}
	inv.RecalculateSubtotal()
	assignDepositInvoiceNumber(db, inv)

	meta := types.Map{
		"source":    "crypto-deposit",
		"depositId": c.IntentID,
		"chain":     c.Chain,
		"token":     c.Token,
		"txHash":    c.TxHash,
		"dedupKey":  c.DedupKey,
	}
	if c.Units != "" {
		meta["units"] = c.Units
	}
	if c.PegRate != "" {
		meta["rate"] = c.PegRate
	}
	if intent != nil && intent.Metadata != nil {
		if pid, _ := intent.Metadata["planId"].(string); strings.TrimSpace(pid) != "" {
			meta["planId"] = strings.TrimSpace(pid)
		}
	}
	inv.Metadata = meta

	if err := inv.Finalize(); err != nil {
		return nil, fmt.Errorf("depositledger: finalize deposit invoice %s: %w", depositKey, err)
	}
	if err := inv.MarkPaid("crypto", paymentRef); err != nil {
		return nil, fmt.Errorf("depositledger: mark deposit invoice paid %s: %w", depositKey, err)
	}
	if err := inv.Create(); err != nil {
		// Concurrent replica race: if the deterministic key was just written, return it.
		reread := billinginvoice.New(db)
		if gerr := reread.Get(invKey); gerr == nil {
			return reread, nil
		}
		return nil, fmt.Errorf("depositledger: create deposit invoice %s: %w", depositKey, err)
	}
	return inv, nil
}

func assignDepositInvoiceNumber(db *datastore.Datastore, inv *billinginvoice.BillingInvoice) {
	top := make([]*billinginvoice.BillingInvoice, 0, 1)
	if _, err := billinginvoice.Query(db).Order("-Number").Limit(1).GetAll(&top); err == nil && len(top) == 1 {
		inv.SetNumber(top[0].Number + 1)
	} else {
		inv.SetNumber(1)
	}
}

func depositInvoiceDescription(c depositwatch.Credit, intent *cryptopaymentintent.CryptoPaymentIntent, isRemainder bool) string {
	asset := formatCryptoAssetLabel(c.Token, c.Chain)
	prefix := "Crypto deposit"
	if !isRemainder && intent != nil && intent.Metadata != nil {
		if name, _ := intent.Metadata["planName"].(string); strings.TrimSpace(name) != "" {
			prefix = strings.TrimSpace(name)
		} else if pid, _ := intent.Metadata["planId"].(string); strings.TrimSpace(pid) != "" {
			prefix = formatPlanSlug(pid)
		}
	}
	if asset == "" {
		return prefix
	}
	return fmt.Sprintf("%s (%s)", prefix, asset)
}

func formatCryptoAssetLabel(token, chain string) string {
	tok := strings.ToUpper(strings.TrimSpace(token))
	ch := formatChainDisplayName(chain)
	switch {
	case tok != "" && ch != "":
		return tok + " · " + ch
	case tok != "":
		return tok
	case ch != "":
		return ch
	default:
		return ""
	}
}

func formatChainDisplayName(chain string) string {
	switch strings.ToLower(strings.TrimSpace(chain)) {
	case "":
		return ""
	case "base":
		return "Base"
	case "ethereum", "eth":
		return "Ethereum"
	case "solana", "sol":
		return "Solana"
	case "arbitrum", "arb":
		return "Arbitrum"
	case "optimism", "op":
		return "Optimism"
	case "polygon", "matic":
		return "Polygon"
	case "avalanche", "avax":
		return "Avalanche"
	case "bsc":
		return "BNB Chain"
	case "bitcoin", "btc":
		return "Bitcoin"
	case "litecoin", "ltc":
		return "Litecoin"
	case "dogecoin", "doge":
		return "Dogecoin"
	case "bitcoincash", "bch":
		return "Bitcoin Cash"
	case "tron", "trx":
		return "Tron"
	case "ton":
		return "TON"
	case "xrpl", "xrp":
		return "XRPL"
	case "stellar", "xlm":
		return "Stellar"
	case "cardano", "ada":
		return "Cardano"
	case "sui":
		return "Sui"
	case "polkadot", "dot":
		return "Polkadot"
	case "cosmos", "atom":
		return "Cosmos"
	case "hedera", "hbar":
		return "Hedera"
	case "lux":
		return "Lux"
	case "zoo":
		return "Zoo"
	default:
		s := strings.TrimSpace(chain)
		return strings.ToUpper(s[:1]) + s[1:]
	}
}

func formatPlanSlug(slug string) string {
	parts := strings.FieldsFunc(strings.TrimSpace(slug), func(r rune) bool {
		return r == '-' || r == '_' || r == ' '
	})
	if len(parts) == 0 {
		return "Crypto deposit"
	}
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + strings.ToLower(p[1:])
		}
	}
	return strings.Join(parts, " ")
}
