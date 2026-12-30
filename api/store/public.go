package store

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/util/permission"
)

// publicCaller reports whether the request is a shopper's: a publishable key, or
// nothing but the storefront's host. The store's admin and its own tokens are not.
func publicCaller(c *zip.Ctx) bool {
	perms := middleware.GetPermissions(c)
	return perms.Has(permission.Published) && !perms.Has(permission.Admin)
}

func hidden(l store.Listing) bool { return l.Hidden != nil && *l.Hidden }

func visibleListings(c *zip.Ctx, all store.Listings) store.Listings {
	if !publicCaller(c) {
		return all
	}
	out := store.Listings{}
	for key, l := range all {
		if !hidden(l) {
			out[key] = l
		}
	}
	return out
}

// publicMetadata is what a shopper may read of a record's metadata. A record's
// metadata is the merchant's own notes unless a key is declared public: the two
// the storefront reads ("area", "source_url"), and those the record itself lists
// under "public".
func publicMetadata(all map[string]any) map[string]any {
	keys := []string{"area", "source_url"}
	if extra, ok := all["public"].([]any); ok {
		for _, k := range extra {
			if s, ok := k.(string); ok {
				keys = append(keys, s)
			}
		}
	}
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := all[k]; ok {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
