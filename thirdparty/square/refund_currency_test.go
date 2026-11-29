// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package square

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/square/square-go-sdk/v3/core"
	"github.com/square/square-go-sdk/v3/option"
	"github.com/square/square-go-sdk/v3/refunds"

	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/payment/processor"
)

// A refund is sent in the currency it is for. It used to be sent as USD whatever
// the charge was, so a EUR refund asked Square for dollars.
func TestRefundIsSentInItsOwnCurrency(t *testing.T) {
	for _, cur := range []currency.Type{currency.EUR, currency.GBP, currency.USD} {
		var sent struct {
			AmountMoney struct {
				Amount   int64  `json:"amount"`
				Currency string `json:"currency"`
			} `json:"amount_money"`
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&sent)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"refund":{"id":"rf_1","status":"PENDING","payment_id":"p_1","amount_money":{"amount":1000,"currency":"` + sent.AmountMoney.Currency + `"}}}`))
		}))
		defer srv.Close()

		sp := &SquareProcessor{
			BaseProcessor: processor.NewBaseProcessor(processor.Square, nil),
			refundsClient: refunds.NewClient(core.NewRequestOptions(option.WithToken("t"), option.WithBaseURL(srv.URL))),
		}
		res, err := sp.Refund(context.Background(), processor.RefundRequest{TransactionID: "p_1", Amount: cur.Amount(1000), IdempotencyKey: "k-" + string(cur)})
		if err != nil || res == nil || !res.Success {
			t.Fatalf("%s: refund = %+v %v", cur, res, err)
		}
		if sent.AmountMoney.Currency != cur.Code() || sent.AmountMoney.Amount != 1000 {
			t.Fatalf("%s: Square was asked for %d %s", cur, sent.AmountMoney.Amount, sent.AmountMoney.Currency)
		}
	}
}
