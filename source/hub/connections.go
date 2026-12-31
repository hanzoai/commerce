// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
)

// ShopConnection is the record of a person connecting a shop to an
// organization. It is kept in the system store: it concerns two organizations
// when a shop passes from one to another.
type ShopConnection struct {
	mixin.Model[ShopConnection]

	Shop string `json:"shop"`
	// Person is IAM's subject for who confirmed, Email their address then.
	Person string `json:"person"`
	Email  string `json:"email"`
	OrgId  string `json:"orgId"`
	// FromOrgId is the organization that held the shop before, when another did.
	FromOrgId string `json:"fromOrgId,omitempty"`
	// Done is false for a connection that was asked for and did not complete.
	Done bool `json:"done"`
}

func (c *ShopConnection) Load(ps []datastore.Property) error  { return datastore.LoadStruct(c, ps) }
func (c *ShopConnection) Save() ([]datastore.Property, error) { return datastore.SaveStruct(c) }

// RecordShopConnection keeps c before the connection is made: with no record,
// there is no connection.
func RecordShopConnection(ctx context.Context, c ShopConnection) (*ShopConnection, error) {
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	out := new(ShopConnection)
	out.Init(SystemDB(ctx))
	out.UseStringKey = true
	out.SetId("sco_" + hex.EncodeToString(id[:]))
	out.Shop, out.Person, out.Email, out.OrgId, out.FromOrgId = c.Shop, c.Person, c.Email, c.OrgId, c.FromOrgId
	return out, out.Put()
}

// ShopConnections are the records of shop.
func ShopConnections(ctx context.Context, shop string) ([]*ShopConnection, error) {
	rows := []*ShopConnection{}
	_, err := SystemDB(ctx).Query("source-shop-connection").Filter("Shop=", shop).GetAll(&rows)
	return rows, err
}
