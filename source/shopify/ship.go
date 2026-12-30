// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"errors"
	"fmt"
	"slices"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/source/hub"
)

func centsOf(n int) currency.Cents { return currency.Cents(n) }

// ---- fulfilment -----------------------------------------------------------

const shipments = `query shipments($id: ID!) {
	order(id: $id) {
		fulfillments { trackingInfo { number } }
		fulfillmentOrders(first: 10) { nodes {
			id status assignedLocation { location { id } }
			lineItems(first: 50) { nodes { id remainingQuantity lineItem { sku } } }
		} }
	}
}`

// fulfil records a shipment against the order's fulfilment orders: the lines
// named, or everything left. A tracking number already recorded is done.
func (w writer) fulfil(in hub.CanonicalFulfillment) (hub.OutboundResult, error) {
	var res struct {
		Order *struct {
			Fulfillments []struct {
				Tracking []struct{ Number string } `json:"trackingInfo"`
			} `json:"fulfillments"`
			Orders struct {
				Nodes []struct {
					ID       string `json:"id"`
					Status   string `json:"status"`
					Assigned struct {
						Location *struct{ ID string } `json:"location"`
					} `json:"assignedLocation"`
					Lines struct {
						Nodes []struct {
							ID        string               `json:"id"`
							Remaining int                  `json:"remainingQuantity"`
							Item      struct{ SKU string } `json:"lineItem"`
						} `json:"nodes"`
					} `json:"lineItems"`
				} `json:"nodes"`
			} `json:"fulfillmentOrders"`
		} `json:"order"`
	}
	if err := w.do(shipments, map[string]any{"id": orderGID(in.OrderExternalId)}, &res); err != nil {
		return hub.OutboundResult{}, err
	}
	if res.Order == nil {
		return hub.OutboundResult{}, errors.New("shopify: no such order")
	}
	for _, f := range res.Order.Fulfillments {
		for _, t := range f.Tracking {
			if in.TrackingNumber != "" && t.Number == in.TrackingNumber {
				return hub.OutboundResult{}, nil
			}
		}
	}
	want := map[string]int{}
	for _, l := range in.Lines {
		want[l.SKU] += l.Quantity
	}
	location, groups := "", []map[string]any{}
	for _, fo := range res.Order.Orders.Nodes {
		if fo.Status != "OPEN" && fo.Status != "IN_PROGRESS" {
			continue
		}
		items := []map[string]any{}
		for _, l := range fo.Lines.Nodes {
			n := l.Remaining
			if len(in.Lines) > 0 {
				n = min(n, want[l.Item.SKU])
				want[l.Item.SKU] -= n
			}
			if n > 0 {
				items = append(items, map[string]any{"id": l.ID, "quantity": n})
			}
		}
		if len(items) == 0 {
			continue
		}
		at := ""
		if fo.Assigned.Location != nil {
			at = fo.Assigned.Location.ID
		}
		if len(groups) > 0 && at != location {
			return hub.OutboundResult{}, errors.New("shopify: these lines ship from more than one location; record one shipment for each")
		}
		location = at
		groups = append(groups, map[string]any{"fulfillmentOrderId": fo.ID, "fulfillmentOrderLineItems": items})
	}
	for sku, n := range want {
		if n > 0 {
			return hub.OutboundResult{}, fmt.Errorf("shopify: %d more of %s than is left to ship", n, sku)
		}
	}
	if len(groups) == 0 {
		return hub.OutboundResult{}, errors.New("shopify: nothing is left to ship")
	}
	var out struct {
		Create struct {
			Fulfillment *struct{ ID string } `json:"fulfillment"`
			UserErrors  userErrors           `json:"userErrors"`
		} `json:"fulfillmentCreate"`
	}
	const q = `mutation fulfillmentCreate($fulfillment: FulfillmentInput!) {
		fulfillmentCreate(fulfillment: $fulfillment) { fulfillment { id } userErrors { field message } } }`
	if err := w.do(q, map[string]any{"fulfillment": map[string]any{
		"lineItemsByFulfillmentOrder": groups,
		"notifyCustomer":              in.NotifyCustomer,
		"trackingInfo":                map[string]any{"company": in.Carrier, "number": in.TrackingNumber, "url": in.TrackingURL},
	}}, &out); err != nil {
		return hub.OutboundResult{}, err
	}
	if err := out.Create.UserErrors.err(); err != nil || out.Create.Fulfillment == nil {
		return hub.OutboundResult{}, errors.Join(err, errors.New("shopify: the shipment was not recorded"))
	}
	return hub.OutboundResult{ExternalId: stripGID(out.Create.Fulfillment.ID)}, nil
}

// ---- refund ---------------------------------------------------------------

const refundLines = `query refundLines($id: ID!) {
	order(id: $id) { lineItems(first: 100) { nodes { id sku refundableQuantity unfulfilledQuantity } } }
	locations(first: 2) { nodes { id } }
}`

const refundable = `query refundable($id: ID!, $lines: [RefundLineItemInput!], $full: Boolean) {
	order(id: $id) {
		suggestedRefund(refundLineItems: $lines, suggestFullRefund: $full) {
			amountSet { shopMoney { amount } }
			maximumRefundableSet { shopMoney { amount } }
			suggestedTransactions { gateway parentTransaction { id } maximumRefundableSet { shopMoney { amount } } }
		}
	}
}`

type suggestion struct {
	Amount       money `json:"amountSet"`
	Maximum      money `json:"maximumRefundableSet"`
	Transactions []struct {
		Gateway string               `json:"gateway"`
		Parent  *struct{ ID string } `json:"parentTransaction"`
		Maximum money                `json:"maximumRefundableSet"`
	} `json:"suggestedTransactions"`
}

func (w writer) suggest(order string, lines []map[string]any, full bool) (suggestion, error) {
	var res struct {
		Order *struct {
			Suggested suggestion `json:"suggestedRefund"`
		} `json:"order"`
	}
	err := w.do(refundable, map[string]any{"id": order, "lines": lines, "full": full}, &res)
	if err == nil && res.Order == nil {
		err = errors.New("shopify: no such order")
	}
	if err != nil {
		return suggestion{}, err
	}
	return res.Order.Suggested, nil
}

// refund gives money back for named lines, an amount, or everything left, and
// never more than the store says is refundable.
func (w writer) refund(in hub.CanonicalRefund) (hub.OutboundResult, error) {
	order := orderGID(in.OrderExternalId)
	var held struct {
		Order *struct {
			Lines struct {
				Nodes []struct {
					ID          string `json:"id"`
					SKU         string `json:"sku"`
					Refundable  int    `json:"refundableQuantity"`
					Unfulfilled int    `json:"unfulfilledQuantity"`
				} `json:"nodes"`
			} `json:"lineItems"`
		} `json:"order"`
		Locations struct{ Nodes []struct{ ID string } } `json:"locations"`
	}
	if err := w.do(refundLines, map[string]any{"id": order}, &held); err != nil {
		return hub.OutboundResult{}, err
	}
	if held.Order == nil {
		return hub.OutboundResult{}, errors.New("shopify: no such order")
	}
	want := map[string]int{}
	for _, l := range in.Lines {
		want[l.SKU] += l.Quantity
	}
	lines, suggested := []map[string]any{}, []map[string]any{}
	for _, l := range held.Order.Lines.Nodes {
		n := min(l.Refundable, want[l.SKU])
		if in.Full {
			n = l.Refundable
		}
		want[l.SKU] -= n
		if n <= 0 {
			continue
		}
		line := map[string]any{"lineItemId": l.ID, "quantity": n, "restockType": "NO_RESTOCK"}
		if in.Restock {
			// Not yet shipped is a cancellation, shipped is a return.
			line["restockType"] = "RETURN"
			if l.Unfulfilled >= n {
				line["restockType"] = "CANCEL"
			}
			at, err := w.location(held.Locations.Nodes)
			if err != nil {
				return hub.OutboundResult{}, err
			}
			line["locationId"] = at
		}
		lines = append(lines, line)
		suggested = append(suggested, map[string]any{"lineItemId": l.ID, "quantity": n})
	}
	if !in.Full {
		for sku, n := range want {
			if n > 0 {
				return hub.OutboundResult{}, fmt.Errorf("shopify: %d more of %s than can be refunded", n, sku)
			}
		}
	}

	// Everything still refundable, and the payments it can go back to.
	whole, err := w.suggest(order, nil, true)
	if err != nil {
		return hub.OutboundResult{}, err
	}
	cur := w.src.Currency
	amount, maximum := in.AmountCents, ParseMoneyCents(whole.Maximum.ShopMoney.Amount, cur)
	switch {
	case amount == 0 && in.Full:
		amount = maximum
	case amount == 0 && len(suggested) > 0:
		part, err := w.suggest(order, suggested, false)
		if err != nil {
			return hub.OutboundResult{}, err
		}
		amount = ParseMoneyCents(part.Amount.ShopMoney.Amount, cur)
	}
	if amount <= 0 || amount > maximum {
		return hub.OutboundResult{}, fmt.Errorf("shopify: %s cannot be refunded; %s is refundable",
			FormatMoneyDecimal(amount, cur), FormatMoneyDecimal(maximum, cur))
	}
	left, txs := amount, []map[string]any{}
	for _, t := range whole.Transactions {
		n := min(left, ParseMoneyCents(t.Maximum.ShopMoney.Amount, cur))
		if n <= 0 || t.Parent == nil {
			continue
		}
		left -= n
		txs = append(txs, map[string]any{"orderId": order, "parentId": t.Parent.ID, "gateway": t.Gateway, "kind": "REFUND", "amount": FormatMoneyDecimal(n, cur)})
	}
	if left > 0 {
		return hub.OutboundResult{}, errors.New("shopify: no payment can take this refund back")
	}
	var out struct {
		Create struct {
			Refund     *struct{ ID string } `json:"refund"`
			UserErrors userErrors           `json:"userErrors"`
		} `json:"refundCreate"`
	}
	const q = `mutation refundCreate($input: RefundInput!, $key: String!) {
		refundCreate(input: $input) @idempotent(key: $key) { refund { id } userErrors { field message } } }`
	input := map[string]any{"orderId": order, "note": in.Note, "transactions": txs}
	if len(lines) > 0 {
		input["refundLineItems"] = slices.Clip(lines)
	}
	if err := w.do(q, map[string]any{"input": input, "key": w.job.JobId}, &out); err != nil {
		return hub.OutboundResult{}, err
	}
	if err := out.Create.UserErrors.err(); err != nil || out.Create.Refund == nil {
		return hub.OutboundResult{}, errors.Join(err, errors.New("shopify: the refund was not made"))
	}
	return hub.OutboundResult{ExternalId: stripGID(out.Create.Refund.ID)}, nil
}
