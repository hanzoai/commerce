// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"hanzo.ai/outbound"

	"hanzo.ai/commerce/source/hub"
)

var safeClient = outbound.Client(outbound.Options{Timeout: 20 * time.Second, Limit: 2 << 20})

// Driver implements hub.OutboundDriver and Shopify Admin GraphQL 2026-10 operations.
type Driver struct {
	HTTPClient *http.Client
	// Config and Now serve the renewal of an expiring access token.
	Config Config
	Now    func() time.Time
	// Origin stands in for every store's address: the test double of
	// ./shopifytest on this machine. NewDriver reads SHOPIFY_ORIGIN and takes
	// it only when it is loopback, so it cannot send a token off the host.
	Origin string
	// Sleep waits out a throttle; nil is real time.
	Sleep func(time.Duration)
	renew sync.Mutex
}

func NewDriver(httpClient *http.Client) *Driver {
	return &Driver{HTTPClient: httpClient, Origin: loopbackOrigin(os.Getenv("SHOPIFY_ORIGIN"))}
}

func loopbackOrigin(raw string) string {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Scheme != "http" {
		return ""
	}
	if ip := net.ParseIP(u.Hostname()); ip == nil || !ip.IsLoopback() {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// base is where a shop's API is: the shop itself, from its permanent domain
// alone, or the stand-in this deployment names. Nothing a tenant sets chooses
// where a secret or a token is sent.
func (d *Driver) base(shop string) string {
	switch {
	case !hub.IsShopifyShop(shop):
		return "https://invalid.invalid" // never a registered store
	case d != nil && d.Origin != "":
		return d.Origin
	}
	return "https://" + shop
}

func (d *Driver) Provider() string { return hub.ProviderShopify }

// local reaches the stand-in, which the deployment configured; every other
// address may be a tenant's and goes through outbound.
var local = &http.Client{Timeout: 20 * time.Second}

func (d *Driver) client(target string) *http.Client {
	switch {
	case d != nil && d.HTTPClient != nil:
		return d.HTTPClient
	case d != nil && d.Origin != "" && strings.HasPrefix(target, d.Origin+"/"):
		return local
	}
	return safeClient
}

func (d *Driver) graphqlEndpoint(src *hub.StoreSource) string {
	return d.base(src.Shop) + "/admin/api/" + APIVersion + "/graphql.json"
}

func (d *Driver) oauthEndpoint(shop string) string {
	return d.base(shop) + "/admin/oauth/access_token"
}

// GraphQL executes a single Shopify Admin GraphQL query or mutation. A
// throttled call waits as long as the cost fields say and goes again.
func (d *Driver) GraphQL(ctx context.Context, src *hub.StoreSource, accessToken, query string, variables map[string]any, out any) error {
	if accessToken == "" {
		return errors.New("shopify: missing offline access token")
	}
	reqBody, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	for attempt := 1; ; attempt++ {
		wait, err := d.call(ctx, src, accessToken, reqBody, out)
		if wait == 0 || attempt >= maxThrottled {
			return err
		}
		if err := d.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

const maxThrottled = 20

var errThrottled = errors.New("shopify: throttled")

func (d *Driver) sleep(ctx context.Context, wait time.Duration) error {
	if d.Sleep != nil {
		d.Sleep(wait)
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}

// call sends one request. A non-zero wait means it was throttled.
func (d *Driver) call(ctx context.Context, src *hub.StoreSource, accessToken string, reqBody []byte, out any) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.graphqlEndpoint(src), bytes.NewReader(reqBody))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Shopify-Access-Token", accessToken)

	resp, err := d.client(req.URL.String()).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode == http.StatusTooManyRequests {
		after, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return time.Duration(max(after, 1)) * time.Second, errThrottled
	}
	if err != nil {
		return 0, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("shopify graphql status %d", resp.StatusCode)
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message    string `json:"message"`
			Extensions struct {
				Code string `json:"code"`
			} `json:"extensions"`
		} `json:"errors"`
		Extensions struct {
			Cost struct {
				Requested float64 `json:"requestedQueryCost"`
				Throttle  struct {
					Available float64 `json:"currentlyAvailable"`
					Restore   float64 `json:"restoreRate"`
				} `json:"throttleStatus"`
			} `json:"cost"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return 0, err
	}
	if len(env.Errors) > 0 {
		err := fmt.Errorf("shopify graphql: %s", env.Errors[0].Message)
		if env.Errors[0].Extensions.Code != "THROTTLED" {
			return 0, err
		}
		cost := env.Extensions.Cost
		wait := time.Second
		if cost.Throttle.Restore > 0 && cost.Requested > cost.Throttle.Available {
			wait = max(wait, time.Duration((cost.Requested-cost.Throttle.Available)/cost.Throttle.Restore*float64(time.Second)))
		}
		return wait, err
	}
	if out != nil && len(env.Data) > 0 {
		return 0, json.Unmarshal(env.Data, out)
	}
	return 0, nil
}

// ActivatePixel calls webPixelCreate or webPixelUpdate with the org's pk- ingest key.
func (d *Driver) ActivatePixel(ctx context.Context, src *hub.StoreSource, creds hub.SourceCredentials, pk string) (string, error) {
	if creds.AccessToken == "" {
		// In unconfigured/local mode without an offline token yet, record locally.
		return "gid://shopify/WebPixel/local", nil
	}
	settingsJSON, _ := json.Marshal(map[string]string{"key": pk})
	if src.PixelExternalId != "" {
		const mut = `mutation webPixelUpdate($id: ID!, $webPixel: WebPixelInput!) {
			webPixelUpdate(id: $id, webPixel: $webPixel) {
				webPixel { id }
				userErrors { field message }
			}
		}`
		var res struct {
			WebPixelUpdate struct {
				WebPixel   struct{ ID string }        `json:"webPixel"`
				UserErrors []struct{ Message string } `json:"userErrors"`
			} `json:"webPixelUpdate"`
		}
		err := d.GraphQL(ctx, src, creds.AccessToken, mut, map[string]any{
			"id":       src.PixelExternalId,
			"webPixel": map[string]any{"settings": string(settingsJSON)},
		}, &res)
		if err != nil {
			return "", err
		}
		if len(res.WebPixelUpdate.UserErrors) > 0 {
			return "", errors.New(res.WebPixelUpdate.UserErrors[0].Message)
		}
		return res.WebPixelUpdate.WebPixel.ID, nil
	}
	const mut = `mutation webPixelCreate($webPixel: WebPixelInput!) {
		webPixelCreate(webPixel: $webPixel) {
			webPixel { id }
			userErrors { field message }
		}
	}`
	var res struct {
		WebPixelCreate struct {
			WebPixel   struct{ ID string }        `json:"webPixel"`
			UserErrors []struct{ Message string } `json:"userErrors"`
		} `json:"webPixelCreate"`
	}
	err := d.GraphQL(ctx, src, creds.AccessToken, mut, map[string]any{
		"webPixel": map[string]any{"settings": string(settingsJSON)},
	}, &res)
	if err != nil {
		return "", err
	}
	if len(res.WebPixelCreate.UserErrors) > 0 {
		return "", errors.New(res.WebPixelCreate.UserErrors[0].Message)
	}
	return res.WebPixelCreate.WebPixel.ID, nil
}

// FetchCustomer queries a single customer and email consent from Shopify Admin GraphQL.
func (d *Driver) FetchCustomer(ctx context.Context, src *hub.StoreSource, creds hub.SourceCredentials, customerID string) (hub.CanonicalCustomer, error) {
	gid := customerID
	if !strings.HasPrefix(gid, "gid://") {
		gid = "gid://shopify/Customer/" + stripGID(customerID)
	}
	const q = `query getCustomer($id: ID!) {
		customer(id: $id) {
			id
			firstName
			lastName
			defaultEmailAddress {
				emailAddress
				marketingState
				marketingUpdatedAt
			}
		}
	}`
	var res struct {
		Customer *struct {
			ID                  string `json:"id"`
			FirstName           string `json:"firstName"`
			LastName            string `json:"lastName"`
			DefaultEmailAddress *struct {
				EmailAddress       string `json:"emailAddress"`
				MarketingState     string `json:"marketingState"`
				MarketingUpdatedAt string `json:"marketingUpdatedAt"`
			} `json:"defaultEmailAddress"`
		} `json:"customer"`
	}
	if err := d.GraphQL(ctx, src, creds.AccessToken, q, map[string]any{"id": gid}, &res); err != nil {
		return hub.CanonicalCustomer{}, err
	}
	if res.Customer == nil {
		return hub.CanonicalCustomer{}, errors.New("shopify: customer not found")
	}
	consent := "unknown"
	email := ""
	updatedAt := ""
	if res.Customer.DefaultEmailAddress != nil {
		email = strings.ToLower(strings.TrimSpace(res.Customer.DefaultEmailAddress.EmailAddress))
		switch strings.ToUpper(res.Customer.DefaultEmailAddress.MarketingState) {
		case "SUBSCRIBED":
			consent = "subscribed"
		case "UNSUBSCRIBED":
			consent = "unsubscribed"
		}
		updatedAt = res.Customer.DefaultEmailAddress.MarketingUpdatedAt
	}
	return hub.CanonicalCustomer{
		ExternalId:       stripGID(res.Customer.ID),
		Email:            email,
		FirstName:        res.Customer.FirstName,
		LastName:         res.Customer.LastName,
		MarketingConsent: consent,
		ConsentUpdatedAt: updatedAt,
	}, nil
}

func (d *Driver) pushConsent(ctx context.Context, src *hub.StoreSource, token string, cust hub.CanonicalCustomer) (hub.OutboundResult, error) {
	if cust.ExternalId == "" {
		return hub.OutboundResult{}, nil
	}
	state := "UNSUBSCRIBED"
	if cust.MarketingConsent == "subscribed" {
		state = "SUBSCRIBED"
	}
	const mut = `mutation customerEmailMarketingConsentUpdate($input: CustomerEmailMarketingConsentUpdateInput!) {
		customerEmailMarketingConsentUpdate(input: $input) {
			customer { id }
			userErrors { field message }
		}
	}`
	var res struct {
		CustomerEmailMarketingConsentUpdate struct {
			Customer   struct{ ID string }        `json:"customer"`
			UserErrors []struct{ Message string } `json:"userErrors"`
		} `json:"customerEmailMarketingConsentUpdate"`
	}
	err := d.GraphQL(ctx, src, token, mut, map[string]any{
		"input": map[string]any{
			"customerId": "gid://shopify/Customer/" + stripGID(cust.ExternalId),
			"emailMarketingConsent": map[string]any{
				"marketingState":      state,
				"marketingOptInLevel": "SINGLE_OPT_IN",
			},
		},
	}, &res)
	if err != nil {
		return hub.OutboundResult{}, err
	}
	if len(res.CustomerEmailMarketingConsentUpdate.UserErrors) > 0 {
		return hub.OutboundResult{}, errors.New(res.CustomerEmailMarketingConsentUpdate.UserErrors[0].Message)
	}
	return hub.OutboundResult{ExternalId: stripGID(res.CustomerEmailMarketingConsentUpdate.Customer.ID)}, nil
}

func (d *Driver) pushCampaign(ctx context.Context, src *hub.StoreSource, token string, act hub.CanonicalCampaignActivity) (hub.OutboundResult, error) {
	const mut = `mutation marketingActivityUpsertExternal($input: MarketingActivityUpsertExternalInput!) {
		marketingActivityUpsertExternal(input: $input) {
			marketingActivity { id }
			userErrors { field message }
		}
	}`
	var res struct {
		MarketingActivityUpsertExternal struct {
			MarketingActivity struct{ ID string }        `json:"marketingActivity"`
			UserErrors        []struct{ Message string } `json:"userErrors"`
		} `json:"marketingActivityUpsertExternal"`
	}
	err := d.GraphQL(ctx, src, token, mut, map[string]any{
		"input": map[string]any{
			"remoteId":             act.CampaignId,
			"title":                act.Title,
			"remoteUrl":            act.URL,
			"tactic":               "NEWSLETTER",
			"marketingChannelType": "EMAIL",
		},
	}, &res)
	if err != nil {
		return hub.OutboundResult{}, err
	}
	if act.CustomerId != "" {
		const flowMut = `mutation flowTriggerReceive($handle: String!, $payload: JSON!) {
			flowTriggerReceive(handle: $handle, payload: $payload) {
				userErrors { field message }
			}
		}`
		_ = d.GraphQL(ctx, src, token, flowMut, map[string]any{
			"handle": "hanzo-campaign-sent",
			"payload": map[string]any{
				"customer_id": stripGID(act.CustomerId),
				"Campaign":    act.Title,
			},
		}, nil)
	}
	return hub.OutboundResult{ExternalId: stripGID(res.MarketingActivityUpsertExternal.MarketingActivity.ID)}, nil
}
