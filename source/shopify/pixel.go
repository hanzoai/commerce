// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/source/hub"
)

// The web pixel, and what else commerce installs in a shop (webhook
// subscriptions). Two rules: what is recorded here is never more "off" than
// Shopify has confirmed, and nothing drops a shop's token while the token is
// still needed to remove what it installed.

// pixelAt is the id and settings of the app's web pixel on the shop, "" when
// Shopify says it has none.
func (d *Driver) pixelAt(ctx context.Context, src *hub.StoreSource, token string) (string, string, error) {
	var res struct {
		WebPixel *struct {
			ID       string
			Settings any
		} `json:"webPixel"`
	}
	err := d.GraphQL(ctx, src, token, `query webPixel { webPixel { id settings } }`, nil, &res)
	switch {
	case errors.Is(err, errResourceNotFound):
		return "", "", nil
	case err != nil:
		return "", "", err
	case res.WebPixel == nil || res.WebPixel.ID == "":
		return "", "", errors.New("shopify: no answer about the web pixel")
	}
	// Settings is a JSON value: an object, or its text.
	settings, _ := json.Marshal(res.WebPixel.Settings)
	return res.WebPixel.ID, string(settings), nil
}

// ActivatePixel installs the app's web pixel with pk, or gives the installed
// one pk, and answers the id Shopify gave it.
func (d *Driver) ActivatePixel(ctx context.Context, src *hub.StoreSource, token, pk string) (string, error) {
	have, _, err := d.pixelAt(ctx, src, token)
	if err != nil {
		return "", err
	}
	// The pixel writes to this deployment's event stream and no other.
	settings, err := json.Marshal(map[string]string{"key": pk, "endpoint": hub.PublicURL() + "/v1/event"})
	if err != nil {
		return "", err
	}
	name, mutation := "webPixelCreate", `mutation webPixelCreate($webPixel: WebPixelInput!) {
		webPixelCreate(webPixel: $webPixel) { webPixel { id } userErrors { field message } } }`
	vars := map[string]any{"webPixel": map[string]any{"settings": string(settings)}}
	if have != "" {
		name, mutation = "webPixelUpdate", `mutation webPixelUpdate($id: ID!, $webPixel: WebPixelInput!) {
			webPixelUpdate(id: $id, webPixel: $webPixel) { webPixel { id } userErrors { field message } } }`
		vars["id"] = have
	}
	var res map[string]struct {
		WebPixel   *struct{ ID string }       `json:"webPixel"`
		UserErrors []struct{ Message string } `json:"userErrors"`
	}
	if err := d.GraphQL(ctx, src, token, mutation, vars, &res); err != nil {
		return "", err
	}
	got := res[name]
	if len(got.UserErrors) > 0 {
		return "", errors.New("shopify: " + got.UserErrors[0].Message)
	}
	if got.WebPixel == nil || got.WebPixel.ID == "" {
		return "", errors.New("shopify: no web pixel in the answer")
	}
	return got.WebPixel.ID, nil
}

// RemovePixel deletes the app's web pixel, and returns nil only once Shopify
// has said it is gone or that there is none.
func (d *Driver) RemovePixel(ctx context.Context, src *hub.StoreSource, token string) error {
	id, _, err := d.pixelAt(ctx, src, token)
	if err != nil || id == "" {
		return err
	}
	var res struct {
		WebPixelDelete struct {
			Deleted    string                           `json:"deletedWebPixelId"`
			UserErrors []struct{ Code, Message string } `json:"userErrors"`
		} `json:"webPixelDelete"`
	}
	const mut = `mutation webPixelDelete($id: ID!) { webPixelDelete(id: $id) { deletedWebPixelId userErrors { code field message } } }`
	if err := d.GraphQL(ctx, src, token, mut, map[string]any{"id": id}, &res); err != nil {
		return err
	}
	out := res.WebPixelDelete
	for _, e := range out.UserErrors {
		if e.Code != "NOT_FOUND" {
			return errors.New("shopify: " + e.Message)
		}
	}
	if out.Deleted == "" && len(out.UserErrors) == 0 {
		return errors.New("shopify: the web pixel was not deleted")
	}
	return nil
}

// removeWebhooks deletes the shop's subscriptions of this app.
func (d *Driver) removeWebhooks(ctx context.Context, src *hub.StoreSource, token string) error {
	for {
		var res struct {
			Subscriptions struct {
				Nodes []struct{ ID string }
			} `json:"webhookSubscriptions"`
		}
		if err := d.GraphQL(ctx, src, token, `query subscriptionIds { webhookSubscriptions(first: 100) { nodes { id } } }`, nil, &res); err != nil {
			return err
		}
		if len(res.Subscriptions.Nodes) == 0 {
			return nil
		}
		for _, n := range res.Subscriptions.Nodes {
			var del struct {
				Delete struct {
					UserErrors []struct{ Message string } `json:"userErrors"`
				} `json:"webhookSubscriptionDelete"`
			}
			const mut = `mutation webhookSubscriptionDelete($id: ID!) { webhookSubscriptionDelete(id: $id) { userErrors { field message } } }`
			if err := d.GraphQL(ctx, src, token, mut, map[string]any{"id": n.ID}, &del); err != nil {
				return err
			}
			if errs := del.Delete.UserErrors; len(errs) > 0 {
				return errors.New("shopify: " + errs[0].Message)
			}
		}
	}
}

// uninstall takes out of the shop everything commerce put in it, before the
// shop's token is dropped, and ends the pixel's key or marks it to be ended. An
// uninstalled app has had its installations removed by Shopify.
func (s *Service) uninstall(ctx context.Context, src *hub.StoreSource, uninstalled bool) error {
	if !uninstalled && src.SealedCredential != "" {
		if err := s.removeInstalled(ctx, src); err != nil {
			return err
		}
	}
	_, err := hub.EndPixelKey(ctx, src.OrgId, src.Shop, src.PixelKey != "")
	return err
}

func (s *Service) removeInstalled(ctx context.Context, src *hub.StoreSource) error {
	recorded := src.PixelKey != "" || src.PixelExternalId != ""
	creds, err := hub.OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
	if err != nil {
		return err
	}
	if creds.AccessToken == "" {
		if recorded {
			return errNoToken
		}
		return nil // nothing is installed without a token
	}
	if creds, err = s.Driver.fresh(ctx, src, creds); err != nil {
		return err
	}
	err = s.Driver.spend(ctx, src, creds, func(token string) error {
		err := s.Driver.RemovePixel(ctx, src, token)
		// A token never granted the pixel's scope cannot have installed one.
		if errors.Is(err, errAccessDenied) && !recorded {
			err = nil
		}
		if err != nil {
			return err
		}
		return s.Driver.removeWebhooks(ctx, src, token)
	})
	if err != nil {
		return fmt.Errorf("shopify: removing what is installed in %s: %w", src.Shop, err)
	}
	return nil
}

// pixelRequest is the session's shop and its connected source; on false the
// answer is written.
func (s *Service) pixelRequest(c *zip.Ctx) (*SessionClaims, *hub.StoreSource, error, bool) {
	claims, _, err := s.verifyAppSession(c)
	if err != nil {
		return nil, nil, refuseSession(c, err), false
	}
	src, err := hub.LookupByShop(c.Context(), hub.ProviderShopify, claims.Shop)
	if err != nil || src.OrgId == "" || src.Status != hub.StatusActive {
		return nil, nil, c.JSON(http.StatusConflict, map[string]any{"message": "Connect this store to a Hanzo account first."}), false
	}
	if may, err := s.may(c.Context(), claims, src); err != nil || !may {
		return nil, nil, forbidden(c), false
	}
	return claims, src, nil, true
}

// handlePixel switches the pixel on, with a key the host issues for this shop.
func (s *Service) handlePixel(c *zip.Ctx) error {
	claims, src, answered, ok := s.pixelRequest(c)
	if !ok {
		return answered
	}
	ctx := c.Context()
	// Installing the pixel writes to the store.
	if !hub.CanPublish(src) {
		return c.JSON(http.StatusForbidden, map[string]any{"message": "This store is connected read-only (" + src.SyncMode + "), so Hanzo does not install the pixel on it."})
	}
	if !hub.Allows(src, hub.OpPixel) {
		return c.JSON(http.StatusForbidden, map[string]any{"message": "Marketing writes are off for this store, so Hanzo does not install the pixel on it."})
	}
	keys := hub.Keys()
	if keys == nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]any{"message": "This server cannot issue a pixel key, so the pixel cannot be switched on."})
	}
	failed := func(status int, message string, err error) error {
		log.Warn("shopify: switching on the pixel of %s: %v", claims.Shop, err, ctx)
		return c.JSON(status, map[string]any{"message": message})
	}
	creds, err := s.credentials(ctx, src)
	if err == nil && creds.AccessToken == "" {
		err = errNoToken
	}
	if err != nil {
		return failed(http.StatusBadGateway, "Hanzo cannot reach this store. Open the app again, then try once more.", err)
	}
	// A key left to be revoked is revoked before another is used.
	due, err := hub.PixelKeyDue(ctx, src.OrgId, src.Shop)
	if err == nil && due {
		due, err = hub.EndPixelKey(ctx, src.OrgId, src.Shop, true)
	}
	if err != nil || due {
		return failed(http.StatusServiceUnavailable, "The last pixel key is not yet revoked, so the pixel cannot be switched on. Try again later.", err)
	}
	pk, err := keys.Issue(ctx, src.OrgId, src.Shop)
	if err != nil || !pkKeyRe.MatchString(pk) {
		return failed(http.StatusBadGateway, "Hanzo could not issue a pixel key.", err)
	}
	// Recorded before it is installed: what is not recorded was never installed.
	was := src.PixelKey
	if err := hub.Update(ctx, src.OrgId, src.SourceId, func(now *hub.StoreSource) { now.PixelKey = pk }); err != nil {
		return failed(http.StatusInternalServerError, "Could not record the pixel.", err)
	}
	var id string
	err = s.Driver.spend(ctx, src, creds, func(token string) (err error) {
		if id, err = s.Driver.ActivatePixel(ctx, src, token, pk); err != nil {
			// The answer may be what was lost: ask what the shop has now.
			have, settings, askErr := s.Driver.pixelAt(ctx, src, token)
			switch {
			case askErr != nil:
				return err // unknown, so it stays recorded as on
			case have == "" && was == "":
				// Not there: the key is ended and forgotten together.
				if _, endErr := hub.EndPixelKey(ctx, src.OrgId, src.Shop, true); endErr == nil {
					_ = hub.Update(ctx, src.OrgId, src.SourceId, func(now *hub.StoreSource) { now.PixelKey = "" })
				}
			case have != "" && strings.Contains(settings, pk):
				id, err = have, nil // installed as asked: adopt it
			}
		}
		return err
	})
	if errors.Is(err, hub.ErrReconnect) {
		return failed(http.StatusBadGateway, "Shopify no longer accepts Hanzo's token. Open the app again to reconnect.", err)
	}
	if err != nil {
		return failed(http.StatusBadGateway, "Shopify did not confirm the pixel.", err)
	}
	if err := hub.Update(ctx, src.OrgId, src.SourceId, func(now *hub.StoreSource) { now.PixelExternalId = id }); err != nil {
		return failed(http.StatusInternalServerError, "Could not record the pixel.", err)
	}
	src.PixelKey, src.PixelExternalId = pk, id
	return c.JSON(http.StatusOK, s.sessionStatusJSON(ctx, claims.Shop, claims.Audience, src))
}

// handlePixelOff switches the pixel off and answers off once Shopify has removed
// it; its key is ended or marked to be. It needs no write switch.
func (s *Service) handlePixelOff(c *zip.Ctx) error {
	claims, src, answered, ok := s.pixelRequest(c)
	if !ok {
		return answered
	}
	ctx := c.Context()
	failed := func(status int, message string, err error) error {
		log.Warn("shopify: switching off the pixel of %s: %v", claims.Shop, err, ctx)
		return c.JSON(status, map[string]any{"message": message})
	}
	const stillOn = "Shopify did not remove the pixel. It is still on."
	creds, err := s.credentials(ctx, src)
	if err == nil && creds.AccessToken == "" {
		err = errNoToken
	}
	if errors.Is(err, hub.ErrReconnect) {
		return failed(http.StatusBadGateway, "Shopify no longer accepts Hanzo's token. Open the app again to reconnect. The pixel is still on.", err)
	}
	if err != nil {
		return failed(http.StatusBadGateway, stillOn, err)
	}
	err = s.Driver.spend(ctx, src, creds, func(token string) error { return s.Driver.RemovePixel(ctx, src, token) })
	if errors.Is(err, hub.ErrReconnect) {
		return failed(http.StatusBadGateway, "Shopify no longer accepts Hanzo's token. Open the app again to reconnect. The pixel is still on.", err)
	}
	if err != nil {
		return failed(http.StatusBadGateway, stillOn, err)
	}
	// Off does not wait for the key: one not revoked now is kept and retried.
	if _, err := hub.EndPixelKey(ctx, src.OrgId, src.Shop, src.PixelKey != ""); err != nil {
		return failed(http.StatusInternalServerError, "The pixel is off, but Hanzo could not record it. Try again.", err)
	}
	if err := hub.Update(ctx, src.OrgId, src.SourceId, func(now *hub.StoreSource) { now.PixelKey, now.PixelExternalId = "", "" }); err != nil {
		return failed(http.StatusInternalServerError, "The pixel is off, but Hanzo could not record it. Try again.", err)
	}
	src.PixelKey, src.PixelExternalId = "", ""
	return c.JSON(http.StatusOK, s.sessionStatusJSON(ctx, claims.Shop, claims.Audience, src))
}
