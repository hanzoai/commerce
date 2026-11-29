package fulfillmentmodel

import (
	"errors"
	"testing"
	"time"
)

func parcelOf(line string, qty int) FulfillmentItem {
	return FulfillmentItem{LineItemId: line, Quantity: qty}
}

func TestCheckParcel(t *testing.T) {
	ordered := map[string]int{"0": 3, "1": 2}
	shipped := map[string]int{"0": 2}

	cases := []struct {
		name   string
		parcel []FulfillmentItem
		want   error
	}{
		{"within the remainder", []FulfillmentItem{parcelOf("0", 1), parcelOf("1", 2)}, nil},
		{"exactly the ordered total of an untouched line", []FulfillmentItem{parcelOf("1", 2)}, nil},
		{"one past the remainder", []FulfillmentItem{parcelOf("0", 2)}, ErrOverShipment},
		{"the same line twice adds up", []FulfillmentItem{parcelOf("1", 1), parcelOf("1", 2)}, ErrOverShipment},
		{"empty parcel", nil, ErrParcelInvalid},
		{"unknown line", []FulfillmentItem{parcelOf("7", 1)}, ErrParcelInvalid},
		{"zero units", []FulfillmentItem{parcelOf("0", 0)}, ErrParcelInvalid},
		{"negative units", []FulfillmentItem{parcelOf("0", -1)}, ErrParcelInvalid},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := CheckParcel(ordered, shipped, c.parcel); !errors.Is(err, c.want) {
				t.Fatalf("CheckParcel = %v, want %v", err, c.want)
			}
		})
	}
}

func TestShipped_IgnoresCanceledParcels(t *testing.T) {
	now := time.Now()
	live := &Fulfillment{Items: []FulfillmentItem{parcelOf("0", 2), parcelOf("1", 1)}}
	gone := &Fulfillment{CanceledAt: &now, Items: []FulfillmentItem{parcelOf("0", 5)}}
	more := &Fulfillment{Items: []FulfillmentItem{parcelOf("0", 1)}}

	got := Shipped([]*Fulfillment{live, gone, more})
	if got["0"] != 3 || got["1"] != 1 {
		t.Fatalf("Shipped = %v, want 0:3 1:1", got)
	}
	rem := Remaining(map[string]int{"0": 3, "1": 2, "2": 4}, got)
	if rem["0"] != 0 || rem["1"] != 1 || rem["2"] != 4 {
		t.Fatalf("Remaining = %v, want 0:0 1:1 2:4", rem)
	}
	if LineKey(4) != "4" {
		t.Fatalf("LineKey(4) = %q", LineKey(4))
	}
}

// A parcel that has shipped has left: canceling it would free its units to ship
// a second time, so the rule refuses it. A parcel not yet shipped, or one
// already canceled, is the caller's to decide on.
func TestCheckCancel(t *testing.T) {
	now := time.Now()
	if err := CheckCancel(&Fulfillment{}); err != nil {
		t.Fatalf("CheckCancel of an unshipped parcel = %v, want nil", err)
	}
	if err := CheckCancel(&Fulfillment{ShippedAt: &now}); !errors.Is(err, ErrShippedParcel) {
		t.Fatalf("CheckCancel of a shipped parcel = %v, want ErrShippedParcel", err)
	}
}
