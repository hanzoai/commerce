package fulfillmentmodel

import (
	"errors"
	"fmt"
	"strconv"
)

// A split shipment is one Fulfillment per parcel, each carrying the units of
// each order line it holds. An order line has no id of its own, so a parcel
// names it by its position in the order's Items (LineKey), the same identity
// models/productionjob uses.

// ErrParcelInvalid is returned for a parcel that names no units, an unknown
// line, or a quantity that is not positive.
var ErrParcelInvalid = errors.New("fulfillment: invalid parcel")

// ErrOverShipment is returned when a parcel would ship more of a line than the
// order holds.
var ErrOverShipment = errors.New("fulfillment: shipment exceeds ordered quantity")

// ErrShippedParcel is returned when a parcel that has shipped is asked to be
// canceled: it left, and canceling it would free its units to ship twice.
var ErrShippedParcel = errors.New("fulfillment: parcel already shipped")

// CheckCancel reports whether f may be canceled. It is a pure function of the
// parcel as read, so the caller decides inside its swap's read.
func CheckCancel(f *Fulfillment) error {
	if f.ShippedAt != nil {
		return ErrShippedParcel
	}
	return nil
}

// LineKey is the LineItemId a parcel uses for the order's index-th line.
func LineKey(index int) string { return strconv.Itoa(index) }

// Shipped totals, per line, the units on the fulfillments that are not
// canceled. A canceled parcel never left (CheckCancel refuses one that did), so
// its units are shippable again.
func Shipped(fulfs []*Fulfillment) map[string]int {
	out := make(map[string]int)
	for _, f := range fulfs {
		if f.CanceledAt != nil {
			continue
		}
		for _, it := range f.Items {
			out[it.LineItemId] += it.Quantity
		}
	}
	return out
}

// Remaining is what each ordered line still has to ship.
func Remaining(ordered, shipped map[string]int) map[string]int {
	out := make(map[string]int, len(ordered))
	for k, n := range ordered {
		out[k] = max(n-shipped[k], 0)
	}
	return out
}

// CheckParcel verifies that parcel can be shipped on top of what already has
// been: every item names a line of the order (ordered, line key → units), asks
// for a positive quantity, and the line's shipped units plus the parcel's do
// not exceed the units ordered. A line named twice in one parcel counts both.
// It is a pure function of its arguments; the caller holds the order's shipment
// lease while it reads, checks and writes, so two parcels cannot each pass
// against the other's absence.
func CheckParcel(ordered, shipped map[string]int, parcel []FulfillmentItem) error {
	if len(parcel) == 0 {
		return fmt.Errorf("%w: a parcel holds at least one item", ErrParcelInvalid)
	}
	asked := make(map[string]int, len(parcel))
	for _, it := range parcel {
		if _, ok := ordered[it.LineItemId]; !ok {
			return fmt.Errorf("%w: the order has no line %q", ErrParcelInvalid, it.LineItemId)
		}
		if it.Quantity < 1 {
			return fmt.Errorf("%w: line %q needs a positive quantity", ErrParcelInvalid, it.LineItemId)
		}
		asked[it.LineItemId] += it.Quantity
	}
	for line, n := range asked {
		if shipped[line]+n > ordered[line] {
			return fmt.Errorf("%w: line %s orders %d, %d already shipped, %d requested",
				ErrOverShipment, line, ordered[line], shipped[line], n)
		}
	}
	return nil
}
