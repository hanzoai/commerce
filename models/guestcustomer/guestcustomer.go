// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package guestcustomer is a seller's record of a guest buyer: someone who bought by
// email, with a tokenized payment, and has no account. It lives in the seller's own
// store and is keyed by the digest of the normalized email, so the same email is one
// record however many first purchases race, and it is never a models/user: it holds no
// credentials, so a guest order can neither attach to nor be read through an account
// that happens to share the address.
package guestcustomer

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/orm"
)

func init() {
	orm.Register[Guest]("guest-customer", orm.WithStringKey[Guest]())
}

// Guest is one guest buyer of one seller.
type Guest struct {
	mixin.Model[Guest]

	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

var _ mixin.Entity = (*Guest)(nil)

func (g *Guest) Load(ps []datastore.Property) error  { return datastore.LoadStruct(g, ps) }
func (g *Guest) Save() ([]datastore.Property, error) { return datastore.SaveStruct(g) }

// Normalize is the one spelling of an email a record is keyed by.
func Normalize(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// ID is the record id of an email at a seller: "guest_" and the HMAC-SHA256 of the
// normalized address keyed by the seller's name. The seller's name separates sellers,
// so the same address is a different id at every seller, and one seller's records stay
// one per email. It is not a secret: the key is the public seller name, so anyone who
// can guess candidate emails can compute their ids and test them against an id offline.
// The id hides nothing from someone who holds a list of addresses to try.
func ID(seller, email string) string {
	m := hmac.New(sha256.New, []byte("guest-customer\x00"+strings.ToLower(strings.TrimSpace(seller))))
	m.Write([]byte(Normalize(email)))
	return "guest_" + hex.EncodeToString(m.Sum(nil))
}

// Query returns a query for guests in db.
func Query(db *datastore.Datastore) datastore.Query { return db.Query("guest-customer") }

// Ensure makes the guest of email at seller in db if there is none, and returns its id. The
// write is an insert-if-absent swap, so two purchases racing on one new email make one
// record, and a guest already there is left as it is.
func Ensure(db *datastore.Datastore, seller, email, name string) (string, error) {
	id := ID(seller, email)
	g := new(Guest)
	g.Init(db)
	g.SetId(id)
	g.Email, g.Name = Normalize(email), name
	if _, err := g.Swap(); err != nil {
		return "", err
	}
	return id, nil
}
