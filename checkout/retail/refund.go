// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"fmt"
	"strings"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/idempotencykey"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/refund"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/payment/processor"
)

// Refund returns part or all of what an order captured.
//
// The bound is what was captured less what has been refunded, pending refunds
// included: a refund holds its amount from the moment it is recorded, in the same
// swap that checks the bound, so two refunds racing for the last of it cannot
// both have it (ErrRefundCap). The processor is then asked, keyed by the order and
// in.Key, and the result recorded; a successful refund is also written as a
// models/refund row.
//
// in.Key names the refund. Sending it again with the same amount answers the same
// refund, finishes what the first attempt did not and never refunds twice; with
// another amount it is ErrKeyReused. A processor that could not be reached leaves
// the refund pending (ErrPaymentUnknown) and still holding its amount: repeat the
// request to settle it.
//
// A refund moves money only. It does not restock goods or cancel a shipment.
func (s *Service) Refund(ctx context.Context, org *organization.Organization, in RefundIn) (*Order, error) {
	db, err := scope(ctx, org)
	if err != nil {
		return nil, err
	}
	if s.Processor == nil {
		return nil, fmt.Errorf("%w: no payment processor", ErrInvalid)
	}
	if !Offered(s.Processor) {
		return nil, fmt.Errorf("%w: %s", ErrProcessorNotOffered, s.Processor.Type())
	}
	key := strings.TrimSpace(in.Key)
	switch {
	case key == "":
		return nil, fmt.Errorf("%w: key is required", ErrInvalid)
	case in.AmountCents < 1:
		return nil, fmt.Errorf("%w: amountCents must be positive", ErrInvalid)
	}
	now := s.now()

	// One request works on a refund key at a time: only the holder calls the
	// processor and writes the row. A request that cannot take the lease finds the
	// refund running.
	lease, taken, err := idempotencykey.Hold(db, "retail-refund:"+strings.TrimSpace(in.OrderID), key)
	if err != nil {
		return nil, err
	}
	if !taken {
		return nil, ErrInProgress
	}
	defer lease.Release()

	o, st, err := mutate(db, in.OrderID, func(_ *order.Order, st *state) error {
		if st.Stage != stagePaid {
			return fmt.Errorf("%w: order is %s", ErrNotPaid, st.Stage)
		}
		var held int64
		for _, r := range st.Refunds {
			if r.Key == key {
				if r.Cents != in.AmountCents {
					return ErrKeyReused
				}
				return errNoChange
			}
			if r.Status == "pending" || r.Status == "succeeded" {
				held += r.Cents
			}
		}
		if refundable := st.CapturedCents - held; in.AmountCents > refundable {
			return fmt.Errorf("%w: %d asked, %d refundable", ErrRefundCap, in.AmountCents, refundable)
		}
		st.Refunds = append(st.Refunds, RefundRecord{
			Key:       key,
			Cents:     in.AmountCents,
			Status:    "pending",
			Reason:    strings.TrimSpace(in.Reason),
			CreatedAt: now,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	id := o.Id()
	rec := refundOf(st, key)

	if rec.Status == "pending" {
		cur := currency.Type(strings.ToLower(st.Currency))
		res, err := s.Processor.Refund(ctx, processor.RefundRequest{
			TransactionID:  st.PaymentRef,
			Amount:         cur.Amount(currency.Cents(rec.Cents)),
			Reason:         rec.Reason,
			IdempotencyKey: "retail-" + id + "-refund-" + key,
			Metadata:       map[string]interface{}{"orderId": id, "key": key},
		})
		switch {
		case err != nil && !declined(err):
			return nil, fmt.Errorf("%w: refund: %v", ErrPaymentUnknown, err)
		case err == nil && res == nil:
			// Nothing answered: the refund may have been made. Left pending.
			return nil, fmt.Errorf("%w: the processor answered nothing to the refund", ErrPaymentUnknown)
		case err != nil || !res.Success:
			if _, _, merr := mutate(db, id, func(_ *order.Order, cur *state) error {
				return setRefund(cur, key, "failed", "")
			}); merr != nil {
				return nil, merr
			}
			return nil, ErrRefundDeclined
		}
		o, st, err = mutate(db, id, func(_ *order.Order, cur *state) error {
			return setRefund(cur, key, "succeeded", firstOf(res.ProcessorRef, res.RefundID))
		})
		if err != nil {
			return nil, err
		}
		rec = refundOf(st, key)
	}
	if rec.Status == "failed" {
		return nil, ErrRefundDeclined
	}

	if rec.ID == "" {
		row, err := writeRefund(db, id, st, rec)
		if err != nil {
			return nil, err
		}
		o, st, err = mutate(db, id, func(_ *order.Order, cur *state) error {
			for i := range cur.Refunds {
				if cur.Refunds[i].Key == key && cur.Refunds[i].ID == "" {
					cur.Refunds[i].ID = row
					return nil
				}
			}
			return errNoChange
		})
		if err != nil {
			return nil, err
		}
	}
	return viewOf(o, st), nil
}

// refundOf finds a refund of an order by its key.
func refundOf(st *state, key string) RefundRecord {
	for _, r := range st.Refunds {
		if r.Key == key {
			return r
		}
	}
	return RefundRecord{}
}

// setRefund settles a pending refund. A refund already settled is left as it is.
func setRefund(st *state, key, status, ref string) error {
	for i := range st.Refunds {
		if st.Refunds[i].Key != key {
			continue
		}
		if st.Refunds[i].Status != "pending" {
			return errNoChange
		}
		st.Refunds[i].Status = status
		st.Refunds[i].ProviderRef = ref
		return nil
	}
	return errNoChange
}

// writeRefund writes a succeeded refund as a models/refund row and returns its id.
// It writes the row once per (order, key): a row the key already made, left by an
// attempt that died before noting its id, is the row.
func writeRefund(db *datastore.Datastore, orderID string, st *state, rec RefundRecord) (string, error) {
	// The order's refund rows share its payment reference, a top-level field every
	// store can filter on; the key is matched in Go on the row's own metadata.
	var rows []*refund.Refund
	keys, err := refund.Query(db).Filter("PaymentIntentId=", st.PaymentRef).GetAll(&rows)
	if err != nil {
		return "", err
	}
	for i, row := range rows {
		if row.Metadata["orderId"] == orderID && row.Metadata["key"] == rec.Key {
			prior := refund.New(db)
			if err := prior.SetKey(keys[i]); err != nil {
				return "", err
			}
			return prior.Id(), nil
		}
	}
	r := refund.New(db)
	r.Amount = rec.Cents
	r.Currency = currency.Type(strings.ToLower(st.Currency))
	r.Status = refund.Succeeded
	r.ProviderRef = rec.ProviderRef
	r.Reason = rec.Reason
	r.PaymentIntentId = st.PaymentRef
	r.Metadata = map[string]interface{}{"orderId": orderID, "key": rec.Key}
	if err := r.Create(); err != nil {
		return "", err
	}
	return r.Id(), nil
}
