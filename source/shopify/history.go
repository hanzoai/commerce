// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"hanzo.ai/outbound"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/source/hub"
)

// A connect brings in what the store already holds: the catalog page by page,
// its discount codes, then customers and orders by Shopify's bulk operation.
// The stage and the place in it are kept on the source, so an interrupted
// import carries on, and everything goes through the handlers a webhook uses,
// so deliveries arriving meanwhile do no harm.

// orderWindow is how far back orders are read unless the source says. Older
// orders need the read_all_orders scope.
const orderWindow = 60 * 24 * time.Hour

// progressEvery is how often the place in a bulk result is kept.
const progressEvery = 100

const orderFields = `id test number name email currencyCode createdAt updatedAt cancelledAt displayFinancialStatus displayFulfillmentStatus
	totalPriceSet { shopMoney { amount } } subtotalPriceSet { shopMoney { amount } } totalTaxSet { shopMoney { amount } }
	totalShippingPriceSet { shopMoney { amount } } totalDiscountsSet { shopMoney { amount } } totalRefundedSet { shopMoney { amount } }
	customer { id } customAttributes { key value }
	shippingLine { title }
	shippingAddress { name firstName lastName address1 address2 city provinceCode zip countryCodeV2 }`

const lineFields = `id sku title variantTitle product { id } quantity variant { id } originalUnitPriceSet { shopMoney { amount } }`

const customerFields = `id firstName lastName defaultEmailAddress { emailAddress marketingState marketingUpdatedAt }`

// Import carries src's history forward until it is complete.
func (d *Driver) Import(ctx context.Context, e *hub.Engine, src *hub.StoreSource, counts map[string]int) error {
	creds, err := hub.OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
	if err != nil {
		return err
	}
	if creds, err = d.fresh(ctx, src, creds); err != nil {
		return err
	}
	keep := func() error {
		// The place is kept even when the run is out of time.
		return hub.Update(context.WithoutCancel(ctx), src.OrgId, src.SourceId, func(s *hub.StoreSource) {
			s.ImportStage, s.ImportSince, s.ImportBulkId, s.ImportOffset = src.ImportStage, src.ImportSince, src.ImportBulkId, src.ImportOffset
			s.ImportedOrders, s.ImportedCustomers, s.Cursor, s.Currency = src.ImportedOrders, src.ImportedCustomers, src.Cursor, src.Currency
			s.LastBackfillStatus = "RUNNING"
			if src.ImportStage == hub.ImportDone {
				s.LastBackfillStatus = "COMPLETED"
			}
		})
	}
	if src.ImportStage == "" {
		src.ImportStage = "catalog"
		src.Cursor = d.now().UTC() // what changes from here on is compared later
		if src.ImportSince.IsZero() {
			src.ImportSince = src.Cursor.Add(-orderWindow)
		}
	}
	for src.ImportStage != hub.ImportDone {
		if err := keep(); err != nil {
			return err
		}
		next := ""
		switch src.ImportStage {
		case "catalog":
			next, err = "discounts", d.importCatalog(ctx, e, src, creds, counts)
		case "discounts":
			next, err = "customers", d.importDiscounts(ctx, e, src, creds.AccessToken, counts)
		case "customers":
			next, err = "orders", d.bulk(ctx, src, keep, `{ customers { edges { node { `+customerFields+` } } } }`,
				func(n bulkRecord) error {
					var c customerNode
					if err := json.Unmarshal(n.root, &c); err != nil {
						return err
					}
					_, _, err := e.IngestCustomer(ctx, src.OrgId, src.SourceId, c.canonical())
					src.ImportedCustomers++
					counts["imported_customers"]++
					return err
				})
		case "orders":
			since := src.ImportSince.UTC().Format(time.RFC3339)
			next, err = hub.ImportDone, d.bulk(ctx, src, keep,
				`{ orders(query: "updated_at:>='`+since+`'") { edges { node { `+orderFields+` lineItems { edges { node { `+lineFields+` } } } } } } }`,
				func(n bulkRecord) error {
					o, err := n.order()
					if err != nil {
						return err
					}
					_, _, err = e.IngestOrder(ctx, src.OrgId, src.SourceId, o)
					src.ImportedOrders++
					counts["imported_orders"]++
					return err
				})
		default:
			return fmt.Errorf("shopify: unknown import stage %q", src.ImportStage)
		}
		if err != nil {
			return errors.Join(fmt.Errorf("shopify: importing %s: %w", src.ImportStage, err), keep())
		}
		src.ImportStage, src.ImportBulkId, src.ImportOffset = next, "", 0
	}
	return keep()
}

func (d *Driver) importCatalog(ctx context.Context, e *hub.Engine, src *hub.StoreSource, creds hub.SourceCredentials, counts map[string]int) error {
	products, collections, err := d.Pull(ctx, src, creds)
	if err != nil {
		return err
	}
	for _, p := range products {
		if _, _, err := e.IngestProduct(ctx, src.OrgId, src.SourceId, p); err != nil {
			return err
		}
		counts["imported_products"]++
	}
	for _, c := range collections {
		if _, _, err := e.IngestCollection(ctx, src.OrgId, src.SourceId, c); err != nil {
			return err
		}
		counts["imported_collections"]++
	}
	return nil
}

// ---- discounts ------------------------------------------------------------

const discountFields = `id discount { __typename ... on DiscountCodeBasic {
	title status codes(first: 1) { nodes { code } } usageLimit appliesOncePerCustomer
	customerGets { value { __typename ... on DiscountPercentage { percentage } ... on DiscountAmount { amount { amount } } } } } }`

type discountNode struct {
	ID       string `json:"id"`
	Discount struct {
		Type   string `json:"__typename"`
		Title  string `json:"title"`
		Status string `json:"status"`
		Codes  struct{ Nodes []struct{ Code string } }
		Limit  *int `json:"usageLimit"`
		Once   bool `json:"appliesOncePerCustomer"`
		Gets   struct {
			Value struct {
				Percentage *float64                 `json:"percentage"`
				Amount     *struct{ Amount string } `json:"amount"`
			} `json:"value"`
		} `json:"customerGets"`
	} `json:"discount"`
}

// coupon is the code commerce shows a storefront; other discount kinds stay in
// Shopify, which applies them at checkout itself.
func (n discountNode) coupon(currency string) (hub.CanonicalCoupon, bool) {
	ds := n.Discount
	if ds.Type != "DiscountCodeBasic" || len(ds.Codes.Nodes) == 0 {
		return hub.CanonicalCoupon{}, false
	}
	c := hub.CanonicalCoupon{ExternalId: stripGID(n.ID), Code: ds.Codes.Nodes[0].Code, Name: ds.Title, Once: ds.Once, Enabled: ds.Status == "ACTIVE"}
	if ds.Limit != nil {
		c.Limit = *ds.Limit
	}
	switch v := ds.Gets.Value; {
	case v.Percentage != nil:
		c.Type, c.Amount = "percent", int(*v.Percentage*100+0.5)
	case v.Amount != nil:
		c.Type, c.Amount = "flat", int(ParseMoneyCents(v.Amount.Amount, currency))
	default:
		return c, false
	}
	return c, true
}

func (d *Driver) importDiscounts(ctx context.Context, e *hub.Engine, src *hub.StoreSource, token string, counts map[string]int) error {
	const q = `query discounts($after: String) { discountNodes(first: 50, after: $after) { pageInfo { hasNextPage endCursor } nodes { ` + discountFields + ` } } }`
	after := any(nil)
	for {
		var res struct {
			Nodes struct {
				PageInfo pageInfo       `json:"pageInfo"`
				Nodes    []discountNode `json:"nodes"`
			} `json:"discountNodes"`
		}
		if err := d.GraphQL(ctx, src, token, q, map[string]any{"after": after}, &res); err != nil {
			// Without read_discounts the rest of the history still comes in.
			log.Warn("shopify: discounts of %s not read: %v", src.Shop, err, ctx)
			return nil
		}
		for _, n := range res.Nodes.Nodes {
			if c, ok := n.coupon(src.Currency); ok {
				if _, _, err := e.IngestCoupon(ctx, src.OrgId, src.SourceId, c); err != nil {
					return err
				}
				counts["imported_discounts"]++
			}
		}
		if !res.Nodes.PageInfo.HasNextPage {
			return nil
		}
		after = res.Nodes.PageInfo.EndCursor
	}
}

// discountOf reads one discount; false when commerce does not show its kind.
func (d *Driver) discountOf(ctx context.Context, src *hub.StoreSource, token, gid string) (hub.CanonicalCoupon, bool, error) {
	var res struct {
		Node *discountNode `json:"discountNode"`
	}
	const q = `query discount($id: ID!) { discountNode(id: $id) { ` + discountFields + ` } }`
	if err := d.GraphQL(ctx, src, token, q, map[string]any{"id": "gid://shopify/DiscountNode/" + stripGID(gid)}, &res); err != nil || res.Node == nil {
		return hub.CanonicalCoupon{}, false, err
	}
	c, ok := res.Node.coupon(src.Currency)
	return c, ok, nil
}

// ---- bulk -----------------------------------------------------------------

type bulkRecord struct {
	root     []byte
	children [][]byte
}

// bulkDownload reads a result file, which may be large.
var bulkDownload = outbound.Client(outbound.Options{Timeout: 30 * time.Minute})

const pollEvery = 2 * time.Second

// bulk runs query as a bulk operation, or takes up the one already running, and
// applies each record not yet applied.
func (d *Driver) bulk(ctx context.Context, src *hub.StoreSource, keep func() error, query string, apply func(bulkRecord) error) error {
	creds, err := hub.OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
	if err != nil {
		return err
	}
	token := func() (string, error) { // an import can outlast an access token
		creds, err = d.fresh(ctx, src, creds)
		return creds.AccessToken, err
	}
	at, err := token()
	if err != nil {
		return err
	}
	if src.ImportBulkId == "" {
		var res struct {
			Run struct {
				Operation  *struct{ ID string } `json:"bulkOperation"`
				UserErrors userErrors           `json:"userErrors"`
			} `json:"bulkOperationRunQuery"`
		}
		const q = `mutation bulkOperationRunQuery($query: String!) { bulkOperationRunQuery(query: $query) { bulkOperation { id status } userErrors { field message } } }`
		if err := d.GraphQL(ctx, src, at, q, map[string]any{"query": query}, &res); err != nil {
			return err
		}
		if err := res.Run.UserErrors.err(); err != nil || res.Run.Operation == nil {
			return errors.Join(err, errors.New("shopify: the bulk operation did not start"))
		}
		src.ImportBulkId, src.ImportOffset = res.Run.Operation.ID, 0
		if err := keep(); err != nil {
			return err
		}
	}
	var url string
	for {
		if at, err = token(); err != nil {
			return err
		}
		var res struct {
			Operation *struct{ Status, ErrorCode, URL string } `json:"bulkOperation"`
		}
		const q = `query bulk($id: ID!) { bulkOperation(id: $id) { status errorCode objectCount url } }`
		if err := d.GraphQL(ctx, src, at, q, map[string]any{"id": src.ImportBulkId}, &res); err != nil {
			return err
		}
		if res.Operation != nil && res.Operation.Status == "COMPLETED" {
			url = res.Operation.URL
			break
		}
		if res.Operation == nil || (res.Operation.Status != "CREATED" && res.Operation.Status != "RUNNING") {
			src.ImportBulkId = "" // failed or expired: the next run starts it again
			return errors.New("shopify: the bulk operation did not complete")
		}
		if err := d.sleep(ctx, pollEvery); err != nil {
			return err
		}
	}
	if url == "" {
		return nil // nothing to read
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	get := bulkDownload
	if c := d.client(url); c != safeClient {
		get = c
	}
	resp, err := get.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("shopify: bulk result status %d", resp.StatusCode)
	}
	return eachRecord(resp.Body, func(i int, r bulkRecord) error {
		if i < src.ImportOffset {
			return nil
		}
		if err := apply(r); err != nil {
			return err
		}
		src.ImportOffset = i + 1
		if src.ImportOffset%progressEvery == 0 {
			return keep()
		}
		return nil
	})
}

// eachRecord reads JSONL in which a record's children follow it, each naming it
// in __parentId.
func eachRecord(r io.Reader, apply func(int, bulkRecord) error) error {
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 64<<10), 4<<20)
	var held bulkRecord
	n := 0
	flush := func() error {
		if held.root == nil {
			return nil
		}
		err := apply(n, held)
		n++
		held = bulkRecord{}
		return err
	}
	for lines.Scan() {
		line := append([]byte(nil), lines.Bytes()...)
		if strings.TrimSpace(string(line)) == "" {
			continue
		}
		var child struct {
			Parent string `json:"__parentId"`
		}
		if err := json.Unmarshal(line, &child); err != nil {
			return err
		}
		if child.Parent != "" {
			held.children = append(held.children, line)
			continue
		}
		if err := flush(); err != nil {
			return err
		}
		held.root = line
	}
	if err := lines.Err(); err != nil {
		return err
	}
	return flush()
}
