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
	"net/http"
	"time"

	"hanzo.ai/commerce/source/hub"
)

// Admin access tokens are offline and expiring, which Shopify requires of apps
// created from 1 December 2026: an access token lasts about an hour and its
// refresh token renews both.

var errNoToken = errors.New("shopify: this store holds no usable access token")

func (d *Driver) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Driver) grant(ctx context.Context, shop, overrideBase string, params map[string]string) (hub.SourceCredentials, error) {
	payload, _ := json.Marshal(params)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.oauthEndpoint(shop, overrideBase), bytes.NewReader(payload))
	if err != nil {
		return hub.SourceCredentials{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := d.client(req.URL.String()).Do(req)
	if err != nil {
		return hub.SourceCredentials{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return hub.SourceCredentials{}, fmt.Errorf("shopify token grant status %d", resp.StatusCode)
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
		return hub.SourceCredentials{}, errors.New("shopify token grant returned empty token")
	}
	creds := hub.SourceCredentials{AccessToken: out.AccessToken, RefreshToken: out.RefreshToken}
	if out.ExpiresIn > 0 {
		creds.ExpiresAt = d.now().Add(time.Duration(out.ExpiresIn) * time.Second).UTC()
	}
	return creds, nil
}

// ExchangeOfflineToken exchanges an App Bridge session JWT for an expiring
// offline access token.
func (d *Driver) ExchangeOfflineToken(ctx context.Context, shop, overrideBase, clientID, clientSecret, sessionJWT string) (hub.SourceCredentials, error) {
	return d.grant(ctx, shop, overrideBase, map[string]string{
		"client_id":            clientID,
		"client_secret":        clientSecret,
		"grant_type":           "urn:ietf:params:oauth:grant-type:token-exchange",
		"subject_token":        sessionJWT,
		"subject_token_type":   "urn:ietf:params:oauth:token-type:id_token",
		"requested_token_type": "urn:shopify:params:oauth:token-type:offline-access-token",
		"expiring":             "1",
	})
}

// fresh returns creds with an access token good for at least a minute, renewing
// and sealing it when it is not.
func (d *Driver) fresh(ctx context.Context, src *hub.StoreSource, creds hub.SourceCredentials) (hub.SourceCredentials, error) {
	good := func(c hub.SourceCredentials) bool {
		return c.AccessToken != "" && (c.ExpiresAt.IsZero() || d.now().Add(time.Minute).Before(c.ExpiresAt))
	}
	if good(creds) {
		return creds, nil
	}
	if creds.RefreshToken == "" {
		return creds, errNoToken
	}
	d.renew.Lock()
	defer d.renew.Unlock()
	// Another caller may have renewed it while this one waited.
	held, err := hub.GetSource(ctx, src.OrgId, src.SourceId)
	if err != nil {
		return creds, err
	}
	if creds, err = hub.OpenCredentials(ctx, held.OrgId, held.SourceId, held.SealedCredential); err != nil {
		return creds, err
	}
	if good(creds) {
		src.SealedCredential = held.SealedCredential
		return creds, nil
	}
	secretList := d.Config.clientSecrets(ctx)
	if len(secretList) == 0 {
		return creds, errNoToken
	}
	next, err := d.grant(ctx, held.Shop, held.EndpointURL, map[string]string{
		"client_id":     d.Config.clientID(ctx),
		"client_secret": secretList[0],
		"grant_type":    "refresh_token",
		"refresh_token": creds.RefreshToken,
	})
	if err != nil {
		return creds, err
	}
	next.WebhookSecret = creds.WebhookSecret
	if err := hub.StoreToken(ctx, held, next); err != nil {
		return creds, err
	}
	src.SealedCredential = held.SealedCredential
	return next, nil
}

// credentials opens src's sealed credentials with a live access token.
func (s *Service) credentials(ctx context.Context, src *hub.StoreSource) (hub.SourceCredentials, error) {
	creds, err := hub.OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
	if err != nil {
		return creds, err
	}
	return s.Driver.fresh(ctx, src, creds)
}
