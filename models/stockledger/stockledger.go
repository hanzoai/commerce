// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package stockledger is the record of stock held for checkouts in progress.
// It lives in the same entity as the inventory count it adjusts (a variant or a
// product), so one compare-and-swap of that entity moves the count and the hold
// together: a retry, a crash or a second worker can never take the same hold
// twice, or return it twice.
package stockledger

import (
	"encoding/json"
	"errors"
)

// ErrInsufficient reports a hold larger than the stock left.
var ErrInsufficient = errors.New("stockledger: insufficient stock")

// Hold is quantity taken from stock for one checkout line until Expires (unix
// seconds).
type Hold struct {
	Qty     int   `json:"q"`
	Expires int64 `json:"e"`
}

// Ledger is the holds of one entity. Managed is set by the first hold and never
// cleared: a managed entity that sells out has zero left, where an unmanaged
// (made to order) one has no limit.
type Ledger struct {
	Managed bool            `json:"m,omitempty"`
	Holds   map[string]Hold `json:"h,omitempty"`
	// Sold are the most recent holds that became sales. A hold under one of them
	// is not taken again: a worker that held late, after another sold, takes nothing.
	Sold []string `json:"s,omitempty"`
}

const soldKept = 200

// Decode reads a stored ledger. Empty or unreadable text is an empty ledger.
func Decode(raw string) Ledger {
	var l Ledger
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			l = Ledger{}
		}
	}
	return l
}

// Encode is the text stored for l.
func (l Ledger) Encode() string {
	if !l.Managed && len(l.Holds) == 0 && len(l.Sold) == 0 {
		return ""
	}
	b, _ := json.Marshal(l)
	return string(b)
}

// Track records that the entity's stock is counted: a count was stated for it, so
// it sells out at zero from then on.
func Track(raw string) string {
	l := Decode(raw)
	l.Managed = true
	return l.Encode()
}

// Stated is the count a written body names, zero included, if it names one.
func Stated(body []byte) (int, bool) {
	var f struct {
		Inventory *int `json:"inventory"`
	}
	if json.Unmarshal(body, &f) != nil || f.Inventory == nil {
		return 0, false
	}
	return *f.Inventory, true
}

// Count is the count an entity has, and whether it has one: it has stock, is
// marked counted, or states that it is finite (a sold-out Shopify part). A
// record with none of these has no count, which is not zero.
func Count(raw string, inventory int, policy string) (int, bool) {
	return inventory, inventory != 0 || policy == Finite || Decode(raw).Managed
}

// A product or variant states how it is stocked. Finite is counted and sells out at
// zero; MadeToOrder is made after the sale and has no limit. Unstated is inferred
// from the stock it has, as before the attribute existed: counted once it has had
// stock or a hold, otherwise not counted.
const (
	Finite      = "finite"
	MadeToOrder = "made_to_order"
)

// counted reports whether an entity's stock is counted.
func counted(l Ledger, inventory int, policy string) bool {
	switch policy {
	case MadeToOrder:
		return false
	case Finite:
		return true
	}
	return l.Managed || inventory > 0
}

// Limit is the sellable quantity of a counted entity, and whether it is counted; an
// uncounted entity has no limit.
func Limit(raw string, inventory int, policy string) (limit int, managed bool) {
	if counted(Decode(raw), inventory, policy) {
		return inventory, true
	}
	return 0, false
}

// Reserve takes qty under id. A hold already under id is left as it is (a retry
// takes nothing more). Holds past now are returned to stock first. An
// unmanaged entity takes no hold and reports false.
func Reserve(raw string, inventory int, policy, id string, qty int, now, expires int64) (newRaw string, newInventory int, held bool, err error) {
	l := Decode(raw)
	if _, ok := l.Holds[id]; ok {
		return raw, inventory, true, nil
	}
	for _, s := range l.Sold {
		if s == id {
			return raw, inventory, true, nil
		}
	}
	if !counted(l, inventory, policy) {
		return raw, inventory, false, nil
	}
	for k, h := range l.Holds {
		if h.Expires <= now {
			inventory += h.Qty
			delete(l.Holds, k)
		}
	}
	if inventory < qty {
		return raw, inventory, false, ErrInsufficient
	}
	if l.Holds == nil {
		l.Holds = map[string]Hold{}
	}
	l.Managed = true
	l.Holds[id] = Hold{Qty: qty, Expires: expires}
	return l.Encode(), inventory - qty, true, nil
}

// Commit makes the hold under id a sale: the stock stays taken and the hold goes.
func Commit(raw, id string) string {
	l := Decode(raw)
	delete(l.Holds, id)
	for _, s := range l.Sold {
		if s == id {
			return l.Encode()
		}
	}
	l.Sold = append(l.Sold, id)
	if len(l.Sold) > soldKept {
		l.Sold = l.Sold[len(l.Sold)-soldKept:]
	}
	return l.Encode()
}

// Release returns the hold under id to stock. No hold under id changes nothing.
func Release(raw string, inventory int, id string) (string, int) {
	l := Decode(raw)
	h, ok := l.Holds[id]
	if !ok {
		return raw, inventory
	}
	delete(l.Holds, id)
	return l.Encode(), inventory + h.Qty
}

// Held reports whether a hold is under id.
func Held(raw, id string) bool {
	_, ok := Decode(raw).Holds[id]
	return ok
}
