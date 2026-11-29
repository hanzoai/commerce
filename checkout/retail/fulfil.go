// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/fulfillmentmodel"
	"github.com/hanzoai/commerce/models/idempotencykey"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/organization"

	ct "github.com/hanzoai/commerce/types"
)

// Fulfil ships part or all of a paid order: some units of some lines.
//
// A shipment is a subset of the quantities ordered. It is recorded on the order
// in one swap that checks every line has the units left, so two shipments racing
// for the last unit cannot both have it (ErrOverFulfil), then the shipped units
// leave stock and a fulfilment record (models/fulfillmentmodel) is written. The
// order is "partially_fulfilled" until every unit has shipped, then "fulfilled"
// and, being paid, completed.
//
// in.Key names the shipment. Sending it again with the same items answers the
// same shipment, finishes whatever the first attempt did not (the stock, the
// record) and moves nothing twice: the stock step states the units still held
// rather than subtracting a quantity, so repeating it is a no-op. The same key
// with other items is ErrKeyReused.
//
// A shipment moves stock only. A parcel that comes back is not modelled here.
func (s *Service) Fulfil(ctx context.Context, org *organization.Organization, in FulfilIn) (*Order, error) {
	db, err := scope(ctx, org)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(in.Key)
	if key == "" {
		return nil, fmt.Errorf("%w: key is required", ErrInvalid)
	}
	items, err := cleanItems(in.Items)
	if err != nil {
		return nil, err
	}
	now := s.now()

	// One request works on a shipment key at a time: only the holder moves stock
	// and writes the record.
	lease, taken, err := idempotencykey.Hold(db, "retail-fulfil:"+strings.TrimSpace(in.OrderID), key)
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
		for _, f := range st.Fulfilments {
			if f.Key == key {
				if !sameItems(f.Items, items) {
					return ErrKeyReused
				}
				return errNoChange
			}
		}
		for _, it := range items {
			l := lineOf(st, it.LineID)
			if l == nil {
				return fmt.Errorf("%w: order has no line %q", ErrInvalid, it.LineID)
			}
			if left := l.Quantity - l.Fulfilled; it.Quantity > left {
				return fmt.Errorf("%w: line %s has %d left to ship, %d asked", ErrOverFulfil, it.LineID, left, it.Quantity)
			}
		}
		for _, it := range items {
			lineOf(st, it.LineID).Fulfilled += it.Quantity
		}
		st.Fulfilments = append(st.Fulfilments, Fulfilment{
			Key:            key,
			Items:          items,
			TrackingNumber: strings.TrimSpace(in.TrackingNumber),
			Carrier:        strings.TrimSpace(in.Carrier),
			CreatedAt:      now,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Finish the shipment: the stock, then the record. Both are safe to repeat.
	var f Fulfilment
	for _, c := range st.Fulfilments {
		if c.Key == key {
			f = c
		}
	}
	for _, it := range f.Items {
		if err := shipStock(db, o.Id(), *lineOf(st, it.LineID)); err != nil {
			return nil, err
		}
	}
	if f.ID == "" {
		row, err := writeFulfilment(db, o.Id(), st, f)
		if err != nil {
			return nil, err
		}
		o, st, err = mutate(db, o.Id(), func(_ *order.Order, cur *state) error {
			for i := range cur.Fulfilments {
				if cur.Fulfilments[i].Key == key && cur.Fulfilments[i].ID == "" {
					cur.Fulfilments[i].ID = row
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

// lineOf finds a line of an order by its id.
func lineOf(st *state, id string) *stateLine {
	for i := range st.Lines {
		if st.Lines[i].LineID == id {
			return &st.Lines[i]
		}
	}
	return nil
}

// cleanItems validates a shipment's items and puts them in line order, so two
// spellings of one shipment compare equal.
func cleanItems(in []FulfilItem) ([]FulfilItem, error) {
	if len(in) == 0 {
		return nil, fmt.Errorf("%w: a shipment has no items", ErrInvalid)
	}
	seen := map[string]bool{}
	out := make([]FulfilItem, 0, len(in))
	for _, it := range in {
		id := strings.TrimSpace(it.LineID)
		switch {
		case id == "":
			return nil, fmt.Errorf("%w: an item has no lineId", ErrInvalid)
		case it.Quantity < 1:
			return nil, fmt.Errorf("%w: quantity of %s must be at least 1", ErrInvalid, id)
		case seen[id]:
			return nil, fmt.Errorf("%w: line %s is named twice", ErrInvalid, id)
		}
		seen[id] = true
		out = append(out, FulfilItem{LineID: id, Quantity: it.Quantity})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LineID < out[j].LineID })
	return out, nil
}

func sameItems(a, b []FulfilItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// writeFulfilment writes the shipment's record, models/fulfillmentmodel: what
// shipped, from which locations, with the tracking the caller gave. It returns the
// record's id.
func writeFulfilment(db *datastore.Datastore, orderID string, st *state, f Fulfilment) (string, error) {
	// A record this key already made, left by an attempt that died before noting its
	// id, is the record: the order's records are read and matched on the key kept in
	// their stored metadata.
	var rows []*fulfillmentmodel.Fulfillment
	keys, err := fulfillmentmodel.Query(db).Filter("OrderId=", orderID).GetAll(&rows)
	if err != nil {
		return "", err
	}
	for i, r := range rows {
		var meta map[string]interface{}
		if r.Metadata_ != "" && json.Unmarshal([]byte(r.Metadata_), &meta) == nil && meta["key"] == f.Key {
			prior := fulfillmentmodel.New(db)
			if err := prior.SetKey(keys[i]); err != nil {
				return "", err
			}
			return prior.Id(), nil
		}
	}

	row := fulfillmentmodel.New(db)
	row.OrderId = orderID
	row.ShippingOptionId = st.Shipping.OptionID
	row.ProviderId = "manual"
	shipped := f.CreatedAt
	row.ShippedAt = &shipped

	locations := map[string]bool{}
	for _, it := range f.Items {
		l := lineOf(st, it.LineID)
		if l == nil {
			continue
		}
		// One unit of the line consumes one unit of each inventory item behind it.
		for _, item := range l.InventoryItemIDs {
			row.Items = append(row.Items, fulfillmentmodel.FulfillmentItem{
				Title:           l.Title,
				SKU:             l.SKU,
				Quantity:        it.Quantity,
				LineItemId:      orderID + ":" + l.LineID,
				InventoryItemId: item,
			})
		}
		for _, a := range l.Allocs {
			locations[a.LocationID] = true
		}
	}
	if len(locations) == 1 {
		for loc := range locations {
			row.LocationId = loc
		}
	}
	if f.TrackingNumber != "" {
		row.Labels = append(row.Labels, fulfillmentmodel.FulfillmentLabel{TrackingNumber: f.TrackingNumber})
	}
	if row.Metadata == nil {
		row.Metadata = make(ct.Map)
	}
	row.Metadata["key"] = f.Key
	if f.Carrier != "" {
		row.Metadata["carrier"] = f.Carrier
	}
	if err := row.Create(); err != nil {
		return "", err
	}
	return row.Id(), nil
}
