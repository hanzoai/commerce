// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/orm"
)

func init() {
	orm.Register[Handoff]("source-handoff", orm.WithStringKey[Handoff]())
}

// Handoff is a cart sent to Shopify's checkout, kept in the org's store so that
// the paid order finds its cart and its shopper. Only the cart id travels to
// Shopify; everything else here never leaves commerce.
type Handoff struct {
	mixin.Model[Handoff]

	SourceId string `json:"sourceId"`
	CartId   string `json:"cartId"`
	// Shopper is the IAM subject signed in when checkout started, "" for a guest.
	Shopper string `json:"shopper,omitempty"`
	// Variants are the Shopify variant ids handed over, over every attempt.
	Variants []string `json:"variants" datastore:",noindex"`
	// OrderId is the one commerce order this cart became.
	OrderId string `json:"orderId,omitempty"`
}

func (h *Handoff) Load(ps []datastore.Property) error  { return datastore.LoadStruct(h, ps) }
func (h *Handoff) Save() ([]datastore.Property, error) { return datastore.SaveStruct(h) }

func newHandoff(db *datastore.Datastore) *Handoff {
	h := new(Handoff)
	h.Init(db)
	h.UseStringKey = true
	return h
}

func handoffID(sourceID, cartID string) string {
	sum := sha256.Sum256([]byte(sourceID + "\x00" + cartID))
	return "hof_" + hex.EncodeToString(sum[:16])
}

// GetHandoff is the hand-off of cartID to sourceID, or nil when there was none.
func GetHandoff(db *datastore.Datastore, sourceID, cartID string) (*Handoff, error) {
	h := newHandoff(db)
	id := handoffID(sourceID, cartID)
	err := h.Get(db.NewKey(h.Kind(), id, 0, nil))
	if errors.Is(err, datastore.ErrNoSuchEntity) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	h.SetId(id)
	return h, nil
}

// SaveHandoff records that cartID went to sourceID's checkout with variants,
// started by shopper. The latest start names the shopper.
func SaveHandoff(db *datastore.Datastore, sourceID, cartID, shopper string, variants []string) error {
	h, err := GetHandoff(db, sourceID, cartID)
	if err != nil {
		return err
	}
	if h == nil {
		h = newHandoff(db)
		h.SetId(handoffID(sourceID, cartID))
		h.SourceId, h.CartId = sourceID, cartID
	}
	if h.OrderId != "" {
		return errors.New("source: cart is already ordered")
	}
	h.Shopper = shopper
	for _, v := range variants {
		if !slices.Contains(h.Variants, v) {
			h.Variants = append(h.Variants, v)
		}
	}
	return h.Put()
}

// VariantExternalID is the id sourceID knows commerce's variant by.
func VariantExternalID(db *datastore.Datastore, sourceID, variantID string) (string, bool) {
	l, err := GetLedger(db, sourceID, EntityVariant, variantID)
	if err != nil || l == nil || l.ExternalId == "" {
		return "", false
	}
	return l.ExternalId, true
}
