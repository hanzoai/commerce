// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/inventorylevel"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/models/reservation"

	ct "github.com/hanzoai/commerce/types"
)

// Stock is the existing inventory model: an InventoryLevel per (inventory item,
// location) with StockedQuantity, ReservedQuantity and the quantity left to sell,
// their difference.
//
// A hold is a reservation of some units at one level, and it is written the only
// way a change to money-grade state can be written here: as a swap of the level
// (mixin.Model.Swap), which lands only while the level is still the one that was
// read. Two orders racing for the last unit therefore cannot both take it, and
// the level never goes below zero. datastore.RunInTransaction does nothing on
// this backend and is not used.
//
// Every hold is recorded on the level itself, as holds[key] = units, in the same
// swap that moves ReservedQuantity. That makes each operation a statement about
// the END state rather than a step:
//
//   - hold(key, n) leaves exactly n units held under key, whatever it was before;
//   - consume(key, n) leaves exactly n units still held under key, and takes the
//     difference out of stock;
//   - the same call made twice, by a retry or a crash resume or two replicas,
//     changes nothing the second time.
//
// So a hold needs no lock, no lease and no coordination, and a stock count cannot
// drift from the holds that explain it. The ReservationItem rows
// (models/reservation) are the readable record of those holds; the level is the
// authority.

// levelRef is a level, as listed.
type levelRef struct {
	Item     string
	Location string
	Free     int
}

// levelsOf lists the levels of an inventory item, sorted by location so every
// caller walks them in the same order.
func levelsOf(db *datastore.Datastore, itemID string) ([]levelRef, error) {
	var rows []*inventorylevel.InventoryLevel
	if _, err := inventorylevel.Query(db).Filter("InventoryItemId=", itemID).GetAll(&rows); err != nil {
		return nil, err
	}
	out := make([]levelRef, 0, len(rows))
	for _, r := range rows {
		out = append(out, levelRef{Item: itemID, Location: r.LocationId, Free: r.AvailableQuantity()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Location < out[j].Location })
	return out, nil
}

// freeOf is the units of an inventory item left to sell across its locations.
func freeOf(db *datastore.Datastore, itemID string) (int, error) {
	levels, err := levelsOf(db, itemID)
	if err != nil {
		return 0, err
	}
	free := 0
	for _, l := range levels {
		free += max(l.Free, 0)
	}
	return free, nil
}

// holdKey names the units held for one line of one order at one level.
func holdKey(holdID, lineID, item, location string) string {
	return holdID + "/" + lineID + "/" + item + "/" + location
}

// metaOf is the level's metadata, read the way every writer of a level must: from
// its stored form (see inventorylevel.Meta).
func metaOf(l *inventorylevel.InventoryLevel) ct.Map { return l.Meta() }

func holdsOf(l *inventorylevel.InventoryLevel) map[string]int {
	out := map[string]int{}
	raw, ok := metaOf(l)["holds"]
	if !ok {
		return out
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]int{}
	}
	return out
}

func setHolds(l *inventorylevel.InventoryLevel, holds map[string]int) {
	m := metaOf(l)
	if len(holds) == 0 {
		delete(m, "holds")
	} else {
		m["holds"] = holds
	}
	l.Metadata = m
}

// level reads one level, bound to the datastore so it can be swapped. ok is false
// when the item is not stocked at the location.
func level(db *datastore.Datastore, item, location string) (*inventorylevel.InventoryLevel, bool, error) {
	l := inventorylevel.New(db)
	ok, err := l.Query().Filter("InventoryItemId=", item).Filter("LocationId=", location).Get()
	return l, ok, err
}

// hold leaves under key as many units of the level as the level can give, up to
// want, and returns how many that is. Units already held under key count as
// available to it: asking again for the same want is a no-op, and asking for less
// gives the difference back.
func hold(db *datastore.Datastore, item, location, key string, want int) (int, error) {
	for range mixin.Rounds() {
		l, ok, err := level(db, item, location)
		if err != nil {
			return 0, err
		}
		if !ok {
			return 0, nil
		}
		holds := holdsOf(l)
		held := holds[key]
		// A level an outside edit left oversold (reserved above stocked) has nothing
		// free; it never has less than the units already held under this key.
		free := max(l.AvailableQuantity(), 0)
		target := max(min(want, held+free), 0)
		if target == held {
			return target, nil
		}
		l.ReservedQuantity += target - held
		if target == 0 {
			delete(holds, key)
		} else {
			holds[key] = target
		}
		setHolds(l, holds)
		swapped, err := l.Swap()
		if err != nil {
			return 0, err
		}
		if swapped {
			return target, nil
		}
	}
	return 0, fmt.Errorf("%w: inventory level %s at %s", ErrConflict, item, location)
}

// consume leaves left units still held under key and takes the rest out of stock:
// they shipped. Calling it again with the same left changes nothing.
func consume(db *datastore.Datastore, item, location, key string, left int) error {
	for range mixin.Rounds() {
		l, ok, err := level(db, item, location)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		holds := holdsOf(l)
		held := holds[key]
		if held <= left {
			return nil
		}
		shipped := held - left
		l.StockedQuantity -= shipped
		l.ReservedQuantity -= shipped
		if left == 0 {
			delete(holds, key)
		} else {
			holds[key] = left
		}
		setHolds(l, holds)
		swapped, err := l.Swap()
		if err != nil {
			return err
		}
		if swapped {
			return nil
		}
	}
	return fmt.Errorf("%w: inventory level %s at %s", ErrConflict, item, location)
}

// reserve holds the stock for every line, walking each item's locations in order
// and taking what each can give until the line is covered. The allocations it
// returns are what is held. It is safe to run again for the same holdID: holds
// already made are kept, extra ones are given back, and the result is the same.
// When some line cannot be covered it returns ErrOutOfStock and the caller
// releases.
func reserve(db *datastore.Datastore, holdID string, lines []stateLine) ([][]Allocation, error) {
	out := make([][]Allocation, len(lines))
	for i, l := range lines {
		for _, item := range l.InventoryItemIDs {
			levels, err := levelsOf(db, item)
			if err != nil {
				return out, err
			}
			needed := l.Quantity
			for _, lv := range levels {
				key := holdKey(holdID, l.LineID, item, lv.Location)
				got, err := hold(db, item, lv.Location, key, needed)
				if err != nil {
					return out, err
				}
				if got > 0 {
					out[i] = append(out[i], Allocation{InventoryItemID: item, LocationID: lv.Location, Qty: got, Hold: key})
					needed -= got
				}
			}
			if needed > 0 {
				return out, fmt.Errorf("%w: %s (%d short)", ErrOutOfStock, l.VariantID, needed)
			}
		}
	}
	return out, nil
}

// release gives back every hold an order's lines may hold, whether or not they
// were recorded: it asks each level of each item to hold nothing for the order.
func release(db *datastore.Datastore, holdID string, lines []stateLine) error {
	for _, l := range lines {
		for _, item := range l.InventoryItemIDs {
			levels, err := levelsOf(db, item)
			if err != nil {
				return err
			}
			for _, lv := range levels {
				if _, err := hold(db, item, lv.Location, holdKey(holdID, l.LineID, item, lv.Location), 0); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// stillHeld is, for each allocation of a line in order, how many of its units
// have not shipped once fulfilled units of the line have: the shipped units come
// off the allocations front to back. It is a function of the numbers alone, so
// shipping the same quantity twice leaves the same holds.
func stillHeld(allocs []Allocation, fulfilled int) []int {
	out := make([]int, len(allocs))
	left := fulfilled
	for i, a := range allocs {
		take := min(left, a.Qty)
		out[i] = a.Qty - take
		left -= take
	}
	return out
}

// shipStock takes the shipped units of a line of order orderID out of stock. A
// unit of the line consumes one unit of EACH inventory item behind its variant, so
// the shipped units come off each item's allocations separately, front to back.
func shipStock(db *datastore.Datastore, orderID string, l stateLine) error {
	for _, item := range l.InventoryItemIDs {
		var own []Allocation
		for _, a := range l.Allocs {
			if a.InventoryItemID == item {
				own = append(own, a)
			}
		}
		for i, left := range stillHeld(own, l.Fulfilled) {
			a := own[i]
			if err := consume(db, a.InventoryItemID, a.LocationID, a.Hold, left); err != nil {
				return err
			}
			if err := recordReservation(db, orderID+":"+l.LineID, a, left); err != nil {
				return err
			}
		}
	}
	return nil
}

// recordReservation brings the readable reservation row of an allocation in line
// with what is held: it writes it when absent, shrinks it as units ship and
// removes it once nothing is held. lineRef is "<order id>:<line id>".
func recordReservation(db *datastore.Datastore, lineRef string, a Allocation, left int) error {
	r := reservation.New(db)
	ok, err := r.Query().Filter("ExternalId=", a.Hold).Get()
	if err != nil {
		return err
	}
	switch {
	case !ok && left == 0:
		return nil
	case !ok:
		r = reservation.New(db)
		r.InventoryItemId = a.InventoryItemID
		r.LocationId = a.LocationID
		r.LineItemId = lineRef
		r.ExternalId = a.Hold
		r.Quantity = left
		r.Description = "retail order hold"
		return r.Create()
	case left == 0:
		return r.Delete()
	case r.Quantity == left:
		return nil
	}
	r.Quantity = left
	return r.Update()
}
