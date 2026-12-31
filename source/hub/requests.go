// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	netmail "net/mail"
	"slices"
	"strings"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/mail"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/pkg/org"
)

// A customer's request for their data: a store's platform asks the app, and the
// app owes it to the store's owner. The request is kept, the holder's
// administrators are told, and they take the data from a link that asks them to
// sign in. No data travels in the message.

// DataRequestTime is how long the link answers: what Shopify gives for it.
const DataRequestTime = 30 * 24 * time.Hour

// DataRequest is one such request, in the system store.
type DataRequest struct {
	mixin.Model[DataRequest]

	Shop     string `json:"shop"`
	OrgId    string `json:"orgId"`
	SourceId string `json:"sourceId"`
	// Customer is the store's id for them, Email their address: what the export
	// is made from. Both go when the request expires or they are erased.
	Customer string    `json:"customer"`
	Email    string    `json:"email"`
	Orders   string    `json:"orders"`
	Link     string    `json:"link"`
	Asked    time.Time `json:"asked"`
	Told     bool      `json:"told"`
}

func (r *DataRequest) Load(ps []datastore.Property) error  { return datastore.LoadStruct(r, ps) }
func (r *DataRequest) Save() ([]datastore.Property, error) { return datastore.SaveStruct(r) }

// ErrNoRequest is a data request that is not there, or no longer.
var ErrNoRequest = errors.New("source: no such data request")

// RecordDataRequest keeps r under an id made from what names it, so a delivery
// made twice is one request. link is the export address without its id.
func RecordDataRequest(ctx context.Context, r DataRequest, ref, link string) (*DataRequest, error) {
	sum := sha256.Sum256([]byte(r.Shop + "\x00" + r.OrgId + "\x00" + r.SourceId + "\x00" + ref))
	id := "sdr_" + hex.EncodeToString(sum[:16])
	if held, err := GetDataRequest(ctx, id); err == nil {
		return held, nil
	} else if !errors.Is(err, ErrNoRequest) {
		return nil, err
	}
	out := newDataRequest(SystemDB(ctx))
	out.SetId(id)
	out.Shop, out.OrgId, out.SourceId, out.Customer, out.Email, out.Orders, out.Asked = r.Shop, r.OrgId, r.SourceId, r.Customer, r.Email, r.Orders, r.Asked
	out.Link = link + "?request=" + id
	return out, out.Put()
}

func newDataRequest(db *datastore.Datastore) *DataRequest {
	r := new(DataRequest)
	r.Init(db)
	r.UseStringKey = true
	return r
}

// GetDataRequest is the request of id.
func GetDataRequest(ctx context.Context, id string) (*DataRequest, error) {
	db := SystemDB(ctx)
	r := newDataRequest(db)
	key := db.NewKey(r.Kind(), id, 0, nil)
	if err := r.Get(key); err != nil {
		if errors.Is(err, datastore.ErrNoSuchEntity) {
			return nil, ErrNoRequest
		}
		return nil, err
	}
	r.SetId(id)
	return r, r.SetKey(key)
}

// administrators are the addresses of the people known to administer orgId's
// store: those who connected shop or signed in to it, and the organization's
// billing address.
func administrators(ctx context.Context, orgId, shop string) []string {
	out := []string{}
	add := func(a string) {
		if at, err := netmail.ParseAddress(strings.TrimSpace(a)); err == nil && !slices.Contains(out, at.Address) {
			out = append(out, at.Address)
		}
	}
	connections, _ := ShopConnections(ctx, shop)
	for _, c := range connections {
		if c.OrgId == orgId && c.Done {
			add(c.Email)
		}
	}
	if o, err := org.Resolve(ctx, orgId); err == nil && o != nil {
		add(o.BillingEmail)
	}
	return out
}

// Tell emails the holder's administrators where to take the data.
func (r *DataRequest) Tell(ctx context.Context) error {
	to := administrators(ctx, r.OrgId, r.Shop)
	if len(to) == 0 {
		return errors.New("source: nobody is known to administer " + r.OrgId)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// The wording is proposed, not approved.
	subject := "Customer data request for " + r.Shop
	body := fmt.Sprintf("Shopify passed on a customer's request for their data held from %s.\n\n"+
		"Download it within 30 days, signed in as an administrator of %s:\n%s\n", r.Shop, r.OrgId, r.Link)
	if err := mail.Send(ctx, to, subject, body); err != nil {
		return err
	}
	r.Told = true
	return r.Put()
}

// DropDataRequests forgets the requests for a customer who has been erased.
func DropDataRequests(ctx context.Context, shop, customer string) error {
	return eachDataRequest(ctx, func(r *DataRequest) bool { return r.Shop == shop && r.Customer == customer })
}

// eachDataRequest removes those gone picks.
func eachDataRequest(ctx context.Context, gone func(*DataRequest) bool) error {
	rows := []*DataRequest{}
	if _, err := SystemDB(ctx).Query("source-data-request").GetAll(&rows); err != nil {
		return err
	}
	for _, row := range rows {
		if !gone(row) {
			continue
		}
		r, err := GetDataRequest(ctx, row.Id_)
		if errors.Is(err, ErrNoRequest) {
			continue
		}
		if err != nil {
			return err
		}
		if err := r.Delete(); err != nil {
			return err
		}
	}
	return nil
}

// tendDataRequests drops the expired and tells of those nobody has been told of.
func tendDataRequests(ctx context.Context, now time.Time) {
	if err := eachDataRequest(ctx, func(r *DataRequest) bool { return now.Sub(r.Asked) > DataRequestTime }); err != nil {
		log.Warn("source sweep: data requests: %v", err, ctx)
		return
	}
	rows := []*DataRequest{}
	if _, err := SystemDB(ctx).Query("source-data-request").GetAll(&rows); err != nil {
		log.Warn("source sweep: data requests: %v", err, ctx)
		return
	}
	for _, row := range rows {
		if row.Told {
			continue
		}
		if r, err := GetDataRequest(ctx, row.Id_); err == nil {
			if err := r.Tell(ctx); err != nil {
				log.Error("source: data request for %s held by %s is not delivered: %v", r.Shop, r.OrgId, err, ctx)
			}
		}
	}
}
