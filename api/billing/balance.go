package billing

import (
	"context"
	"strings"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/creditledger"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/transaction/util"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/util/json/http"
)

// GetBalance returns the current balance for an IAM user.
//
//	GET /v1/billing/balance?user=hanzo/alice&currency=usd
//
// All amounts in cents. available = balance - holds.
func GetBalance(c *zip.Ctx) error {
	org, _ := middleware.GetOrganizationOK(c)
	var ctx context.Context
	if org != nil {
		ctx = org.Namespaced(c.Context())
	} else {
		ctx = c.Context()
	}

	user := strings.ToLower(strings.TrimSpace(c.Query("user")))
	if user == "" {
		return http.Fail(c, 400, "user query parameter is required", nil)
	}

	cur := currency.Type(strings.ToLower(c.Query("currency")))
	if cur == "" {
		cur = "usd"
	}

	// Injected double-entry ledger (embedded-in-cloud path): the balance is
	// authoritative from the SAME account POST /billing/credit writes and the AI gate
	// reads — one ledger by construction.
	//
	// THE ORG AND THE SUBJECT ARE TWO VALUES, and passing one for both is what this
	// fixes. `user` is a SUBJECT — the org's pool key, or the finer "<org>/<user>" of
	// a member who spends from their own wallet, which is exactly what the datastore
	// path below hands bucketedSplit and what this endpoint's own example documents. It
	// was being passed as the LEDGER, so a person-scoped subject opened a namespace
	// named after the person: a different ledger, holding nothing, reported as a real
	// zero to a customer with money. The org is the request's own, the same one the
	// datastore path reads, and the subject is the subject.
	if org != nil {
		if led := creditledger.Get(); led != nil {
			orgName := strings.ToLower(strings.TrimSpace(org.Name))
			if fr, ok := led.(creditledger.FundsReader); ok {
				f, err := fr.Funds(c.Context(), orgName, user, string(cur), org.TestMode())
				if err != nil {
					return http.Fail(c, 500, "failed to query balance", err)
				}
				resp := map[string]any{
					"user":             user,
					"currency":         cur,
					"balance":          f.TotalCents,
					"holds":            int64(0),
					"available":        f.TotalCents,
					"cash":             f.CashCents,
					"credit":           f.CreditCents,
					"prepaidBalance":   f.CashCents,
					"prepaidAvailable": f.CashCents,
					"creditsRemaining": f.CreditCents,
					"grantedAvailable": f.CreditCents,
				}
				if f.TotalUSD != "" {
					resp["balanceUsd"] = f.TotalUSD
				}
				if f.CashUSD != "" {
					resp["cashUsd"] = f.CashUSD
				}
				if f.CreditUSD != "" {
					resp["creditUsd"] = f.CreditUSD
				}
				return c.JSON(200, resp)
			}
			avail, err := led.Balance(c.Context(), orgName, user, string(cur), org.TestMode())
			if err != nil {
				return http.Fail(c, 500, "failed to query balance", err)
			}
			return c.JSON(200, map[string]any{
				"user":      user,
				"currency":  cur,
				"balance":   avail,
				"holds":     int64(0),
				"available": avail,
			})
		}
	}

	testMode := false
	if org != nil {
		testMode = org.TestMode()
	}
	split, err := bucketedSplit(ctx, user, cur, testMode)
	if err != nil {
		return http.Fail(c, 500, "failed to query balance", err)
	}
	card := getCardOnFile(datastore.New(ctx), user)

	resp := map[string]any{
		"user":      user,
		"currency":  cur,
		"balance":   int64(split.Balance),
		"holds":     int64(split.Holds),
		"available": int64(split.Available),
	}
	for k, v := range bucketFields(split, card) {
		resp[k] = v
	}
	return c.JSON(200, resp)
}

// GetBalanceAll returns balances across all currencies for an IAM user.
//
//	GET /v1/billing/balance/all?user=hanzo/alice
func GetBalanceAll(c *zip.Ctx) error {
	org, _ := middleware.GetOrganizationOK(c)
	var ctx context.Context
	if org != nil {
		ctx = org.Namespaced(c.Context())
	} else {
		ctx = c.Context()
	}

	user := strings.ToLower(strings.TrimSpace(c.Query("user")))
	if user == "" {
		return http.Fail(c, 400, "user query parameter is required", nil)
	}

	testMode := false
	if org != nil {
		testMode = org.TestMode()
	}
	datas, err := util.GetTransactions(ctx, user, "iam-user", testMode)
	if err != nil {
		return http.Fail(c, 500, "failed to query balance", err)
	}

	balances := make([]map[string]any, 0, len(datas.Data))
	for cur, data := range datas.Data {
		available := data.Balance - data.Holds
		if available < 0 {
			available = 0
		}
		balances = append(balances, map[string]any{
			"currency":  cur,
			"balance":   data.Balance,
			"holds":     data.Holds,
			"available": available,
		})
	}

	return c.JSON(200, map[string]any{
		"user":     user,
		"balances": balances,
	})
}
