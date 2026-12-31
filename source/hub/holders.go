// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
)

// ShopHolder is an organization that holds, or has held, a shop's data: what a
// request to erase a shop's customer data must reach. It is kept in the system
// store and outlives the connection.
type ShopHolder struct {
	mixin.Model[ShopHolder]

	Shop     string `json:"shop"`
	OrgId    string `json:"orgId"`
	SourceId string `json:"sourceId"`
}

func (h *ShopHolder) Load(ps []datastore.Property) error  { return datastore.LoadStruct(h, ps) }
func (h *ShopHolder) Save() ([]datastore.Property, error) { return datastore.SaveStruct(h) }

func recordHolder(ctx context.Context, shop, org, sourceId string) error {
	if org == "" || sourceId == "" {
		return nil
	}
	h := new(ShopHolder)
	h.Init(SystemDB(ctx))
	h.UseStringKey = true
	sum := sha256.Sum256([]byte(shop + "\x00" + org + "\x00" + sourceId))
	h.SetId("shh_" + hex.EncodeToString(sum[:16]))
	h.Shop, h.OrgId, h.SourceId = shop, org, sourceId
	return h.Put()
}

// ShopHolders are every organization and source that has held shop.
func ShopHolders(ctx context.Context, shop string) ([]*ShopHolder, error) {
	rows := []*ShopHolder{}
	_, err := SystemDB(ctx).Query("source-shop-holder").Filter("Shop=", shop).GetAll(&rows)
	return rows, err
}
