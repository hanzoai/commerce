// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"os"
	"regexp"
	"slices"
	"strings"

	"hanzo.ai/commerce/secrets"
)

// A server holds more than one Shopify app: a public one any merchant installs
// and a custom one for a single client, since Shopify fixes an app's
// distribution for good. Each is known by its client id and signs with its own
// secret, and a connected shop belongs to exactly one.
type App struct {
	ID string
	// Secrets are the current one and, while it is rotated, the previous.
	Secrets []string
}

var clientIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// apps are the apps held: CLIENT_ID with CLIENT_SECRET[_PREV], and each id
// listed in APPS with apps/<id>/CLIENT_SECRET[_PREV], all in KMS under
// orgs/hanzo/shopify. Config overrides the whole set.
func (cfg Config) apps(ctx context.Context) []App {
	if len(cfg.Apps) > 0 {
		return cfg.Apps
	}
	kms := func(path string) string {
		v, err := secrets.Read(ctx, "orgs/hanzo/shopify/"+path)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(v)
	}
	var out []App
	add := func(id string, held ...string) {
		if !clientIDRe.MatchString(id) || slices.ContainsFunc(out, func(a App) bool { return a.ID == id }) {
			return
		}
		a := App{ID: id}
		for _, s := range held {
			if s = strings.TrimSpace(s); s != "" && !slices.Contains(a.Secrets, s) {
				a.Secrets = append(a.Secrets, s)
			}
		}
		if len(a.Secrets) > 0 {
			out = append(out, a)
		}
	}
	first := secrets.String(ctx, "orgs/hanzo/shopify/CLIENT_ID")
	if first == "" {
		first = strings.TrimSpace(os.Getenv("SHOPIFY_CLIENT_ID"))
	}
	add(first, kms("CLIENT_SECRET"), kms("CLIENT_SECRET_PREV"), os.Getenv("SHOPIFY_CLIENT_SECRET"), os.Getenv("SHOPIFY_CLIENT_SECRET_PREV"))
	for _, id := range strings.FieldsFunc(kms("APPS"), func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		if clientIDRe.MatchString(id) {
			add(id, kms("apps/"+id+"/CLIENT_SECRET"), kms("apps/"+id+"/CLIENT_SECRET_PREV"))
		}
	}
	return out
}

// app is the app of id. An empty id is the only app, where there is only one.
func (cfg Config) app(ctx context.Context, id string) (App, bool) {
	all := cfg.apps(ctx)
	if id == "" && len(all) == 1 {
		return all[0], true
	}
	for _, a := range all {
		if a.ID == id {
			return a, true
		}
	}
	return App{}, false
}
