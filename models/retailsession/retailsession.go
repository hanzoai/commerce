// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package retailsession records the retail checkout an agent opens for a buyer
// through a commerce protocol (UCP, ACP): what is in the basket, where it ships,
// what the buyer was last shown it costs, and how it ended.
//
// A session lives in the SELLER's own store, like every other record of the
// retail core (checkout/retail): one organization can neither read nor complete
// another's, because there is no other store to read. Holder names the principal
// that opened it, so a second principal of the same seller cannot read it either.
//
// The basket itself is one JSON document the protocol layer (agentic/basket)
// owns; this package keeps the lifecycle: open, completing, complete, canceled,
// failed, and the swap that moves between them.
package retailsession

import (
	"errors"
	"strings"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/orm"
)

func init() {
	orm.Register[Session]("retail-session", orm.WithStringKey[Session]())
}

// Statuses of a session.
const (
	Open     = "open"     // may still be changed and completed
	Pending  = "pending"  // a completion is under way, under Key
	Complete = "complete" // paid; OrderID names the order
	Canceled = "canceled"
	Failed   = "failed" // a completion was refused; the session stays usable
)

// Session is one retail checkout.
type Session struct {
	mixin.Model[Session]

	// Holder is the principal that opened the session.
	Holder string `json:"holder"`
	Status string `json:"status"`

	// Cart is the basket document: lines, buyer, destination, shipping option and
	// the total the buyer was last shown.
	Cart string `json:"cart" datastore:",noindex"`

	// Claim is the idempotency key of the completion under way or that paid it.
	Claim string `json:"claim,omitempty"`
	// Attempt counts completions that started, so each has its own order key.
	Attempt int `json:"attempt,omitempty"`
	// Pay is a digest (SHA-256, hex) of the payment of the completion under way, kept
	// only while the session is pending: the same key must present the same payment
	// to move it. It is never the token or the billing address, which are not stored.
	Pay string `json:"pay,omitempty" datastore:",noindex"`
	// Customer is the seller's customer the order is recorded for (a guest by email,
	// made on first purchase), fixed at the first drive so a retry orders for the same one.
	Customer string `json:"customer,omitempty"`
	// OrderID is the order a complete session placed.
	OrderID string `json:"orderId,omitempty"`
	// Failure is why the last completion was refused.
	Failure string `json:"failure,omitempty"`
}

var _ mixin.Entity = (*Session)(nil)

func (s *Session) Load(ps []datastore.Property) error  { return datastore.LoadStruct(s, ps) }
func (s *Session) Save() ([]datastore.Property, error) { return datastore.SaveStruct(s) }

// New returns a session bound to db, which must be the seller's own store.
func New(db *datastore.Datastore) *Session {
	s := new(Session)
	s.Init(db)
	return s
}

// Query returns a query for sessions in db.
func Query(db *datastore.Datastore) datastore.Query { return db.Query("retail-session") }

// Create stores s under id if nothing is stored there. It reports false when a
// session already holds the id.
func Create(db *datastore.Datastore, id string, s *Session) (bool, error) {
	s.Init(db)
	s.SetId(id)
	return s.Swap()
}

// Get reads the session stored under id in db. found is false when there is none.
func Get(db *datastore.Datastore, id string) (s *Session, found bool, err error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, false, nil
	}
	s = New(db)
	err = s.Get(db.NewKey(s.Kind(), id, 0, nil))
	switch {
	case err == nil:
		return s, true, nil
	case errors.Is(err, datastore.ErrNoSuchEntity):
		return nil, false, nil
	}
	return nil, false, err
}

// Change applies f to the session under id and stores it, reading again when
// another writer got there first. f answers false to leave the session as it is.
// changed is false when f declined, the session is missing, or contention outlasted
// mixin.Swaps rounds (then err says so).
func Change(db *datastore.Datastore, id string, f func(*Session) bool) (cur *Session, changed bool, err error) {
	for range mixin.Rounds() {
		s, found, err := Get(db, id)
		if err != nil || !found {
			return nil, false, err
		}
		if !f(s) {
			return s, false, nil
		}
		ok, err := s.Swap()
		if err != nil {
			return nil, false, err
		}
		if ok {
			return s, true, nil
		}
	}
	return nil, false, errors.New("retailsession: the session changed under every read")
}
