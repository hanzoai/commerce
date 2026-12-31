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
	"hanzo.ai/commerce/models/idempotencykey"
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
		err := fmt.Errorf("shopify token grant status %d", resp.StatusCode)
		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
			err = fmt.Errorf("%w: %w", errRefused, err)
		}
		return hub.SourceCredentials{}, err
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

// errRefused is a grant Shopify will not make; errRenewing one another server is
// still making.
var (
	errRefused  = errors.New("shopify: the token grant was refused")
	errRenewing = errors.New("shopify: the token is being renewed elsewhere; try again")
)

// renewWait is how long a caller waits for another to finish renewing.
const renewWait = 15 * time.Second

// lease holds the renewal of src's token, over every server: a refresh token is
// spent by one caller, and the rest use what it stored.
func (d *Driver) lease(ctx context.Context, src *hub.StoreSource) (*idempotencykey.Lease, error) {
	db, err := hub.OrgDB(ctx, src.OrgId)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, renewWait)
	defer cancel()
	for {
		lease, taken, err := idempotencykey.Hold(db, "shopify-token", src.SourceId)
		if taken {
			return lease, nil
		}
		select {
		case <-ctx.Done():
			if err == nil {
				err = errRenewing
			}
			return nil, err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// stored reads the source and credential as they are now.
func stored(ctx context.Context, src *hub.StoreSource) (*hub.StoreSource, hub.SourceCredentials, error) {
	held, err := hub.GetSource(ctx, src.OrgId, src.SourceId)
	if err != nil {
		return nil, hub.SourceCredentials{}, err
	}
	creds, err := hub.OpenCredentials(ctx, held.OrgId, held.SourceId, held.SealedCredential)
	return held, creds, err
}

// renewed returns a token other than rejected, spending the refresh token once
// unless another caller already has. src then holds the credential returned.
func (d *Driver) renewed(ctx context.Context, src *hub.StoreSource, creds hub.SourceCredentials, rejected string) (hub.SourceCredentials, error) {
	switch {
	case creds.RefreshToken != "":
	case creds.AccessToken != "":
		// A token spent and nothing to renew it from: the app must be reopened.
		return creds, hub.ErrReconnect
	default:
		return creds, errNoToken
	}
	lease, err := d.lease(ctx, src)
	if err != nil {
		return creds, err
	}
	defer lease.Release()
	held, now, err := stored(ctx, src)
	if err != nil {
		return creds, err
	}
	src.SealedCredential, creds = held.SealedCredential, now
	if d.usable(creds) && creds.AccessToken != rejected {
		return creds, nil
	}
	if creds.RefreshToken == "" {
		return creds, hub.ErrReconnect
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
		// Stored by someone else meanwhile, by opening the app: theirs is newer.
		if latest, theirs, readErr := stored(ctx, src); errors.Is(err, hub.ErrSourceChanged) && readErr == nil &&
			latest.Status == hub.StatusActive && d.usable(theirs) && theirs.AccessToken != rejected {
			src.SealedCredential = latest.SealedCredential
			return theirs, nil
		}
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
	switch {
	case renewErr == nil:
		if err = call(next.AccessToken); !errors.Is(err, errUnauthorized) {
			return err
		}
		creds = next
		// Refused though just granted: there is nothing left to renew from, so
		// the next open of the app exchanges its session token afresh.
		creds.RefreshToken = ""
	case errors.Is(renewErr, hub.ErrReconnect), errors.Is(renewErr, errRefused):
		creds = next
	default:
		return renewErr // nothing is known against the token that is stored
	}
	// Marked only if the refused credential is still the stored one: a newer one
	// is never overwritten, and is used instead.
	creds.ExpiresAt = time.Unix(1, 0)
	markErr := hub.StoreToken(ctx, src, creds)
	if errors.Is(markErr, hub.ErrSourceChanged) {
		latest, theirs, readErr := stored(ctx, src)
		if readErr == nil && latest.Status == hub.StatusActive && d.usable(theirs) && theirs.AccessToken != creds.AccessToken {
			src.SealedCredential = latest.SealedCredential
			if err = call(theirs.AccessToken); !errors.Is(err, errUnauthorized) {
				return err
			}
		}
	} else if markErr != nil {
		log.Warn("shopify: marking the token of %s: %v", src.Shop, markErr, ctx)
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
