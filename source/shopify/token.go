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

	"hanzo.ai/commerce/log"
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

func (d *Driver) grant(ctx context.Context, shop string, params map[string]string) (hub.SourceCredentials, error) {
	payload, _ := json.Marshal(params)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.oauthEndpoint(shop), bytes.NewReader(payload))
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
func (d *Driver) ExchangeOfflineToken(ctx context.Context, shop, clientID, clientSecret, sessionJWT string) (hub.SourceCredentials, error) {
	return d.grant(ctx, shop, map[string]string{
		"client_id":            clientID,
		"client_secret":        clientSecret,
		"grant_type":           "urn:ietf:params:oauth:grant-type:token-exchange",
		"subject_token":        sessionJWT,
		"subject_token_type":   "urn:ietf:params:oauth:token-type:id_token",
		"requested_token_type": "urn:shopify:params:oauth:token-type:offline-access-token",
		"expiring":             "1",
	})
}

// usable reports an access token good for at least a minute.
func (d *Driver) usable(c hub.SourceCredentials) bool {
	return c.AccessToken != "" && (c.ExpiresAt.IsZero() || d.now().Add(time.Minute).Before(c.ExpiresAt))
}

// fresh returns creds with a usable access token, renewing and sealing it when
// it is not.
func (d *Driver) fresh(ctx context.Context, src *hub.StoreSource, creds hub.SourceCredentials) (hub.SourceCredentials, error) {
	if d.usable(creds) {
		return creds, nil
	}
	return d.renewed(ctx, src, creds, "")
}

// renewed returns a token other than rejected, spending the refresh token once
// unless another caller already has.
func (d *Driver) renewed(ctx context.Context, src *hub.StoreSource, creds hub.SourceCredentials, rejected string) (hub.SourceCredentials, error) {
	switch {
	case creds.RefreshToken != "":
	case creds.AccessToken != "":
		// A token spent and nothing to renew it from: the app must be reopened.
		return creds, hub.ErrReconnect
	default:
		return creds, errNoToken
	}
	d.renew.Lock()
	defer d.renew.Unlock()
	held, err := hub.GetSource(ctx, src.OrgId, src.SourceId)
	if err != nil {
		return creds, err
	}
	if creds, err = hub.OpenCredentials(ctx, held.OrgId, held.SourceId, held.SealedCredential); err != nil {
		return creds, err
	}
	if d.usable(creds) && creds.AccessToken != rejected {
		src.SealedCredential = held.SealedCredential
		return creds, nil
	}
	// The token is renewed by the app that was granted it.
	app, ok := d.Config.app(ctx, held.App)
	if !ok {
		return creds, errNoToken
	}
	next, err := d.grant(ctx, held.Shop, map[string]string{
		"client_id":     app.ID,
		"client_secret": app.Secrets[0],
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

// spend runs call with src's token. A token Shopify refuses is renewed once; if
// it is refused still, the shop has to reconnect: the token is marked spent, so
// opening the app takes a new one, and nothing else of the record changes. A
// refusal is not proof the app is gone: only Shopify's app/uninstalled is.
func (d *Driver) spend(ctx context.Context, src *hub.StoreSource, creds hub.SourceCredentials, call func(token string) error) error {
	err := call(creds.AccessToken)
	if !errors.Is(err, errUnauthorized) {
		return err
	}
	next, renewErr := d.renewed(ctx, src, creds, creds.AccessToken)
	if renewErr == nil {
		if err = call(next.AccessToken); !errors.Is(err, errUnauthorized) {
			return err
		}
		// Refused though just granted: there is nothing left to renew from, so
		// the next open of the app exchanges its session token afresh.
		creds = next
		creds.RefreshToken = ""
	}
	if held, getErr := hub.GetSource(ctx, src.OrgId, src.SourceId); getErr == nil {
		creds.ExpiresAt = time.Unix(1, 0)
		if err := hub.StoreToken(ctx, held, creds); err != nil {
			log.Warn("shopify: marking the token of %s: %v", src.Shop, err, ctx)
		} else {
			src.SealedCredential = held.SealedCredential
		}
	}
	return hub.ErrReconnect
}

// credentials opens src's sealed credentials with a live access token.
func (s *Service) credentials(ctx context.Context, src *hub.StoreSource) (hub.SourceCredentials, error) {
	creds, err := hub.OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
	if err != nil {
		return creds, err
	}
	return s.Driver.fresh(ctx, src, creds)
}
