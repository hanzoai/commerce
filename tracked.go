package commerce

import (
	"context"
	"fmt"
	"os"

	"hanzo.ai/commerce/api/store"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/source/hub"
)

// TrackStock runs store.TrackStock for one org, starting nothing else. With apply
// false it changes nothing: the org's store under dataDir is opened read-only
// (db.OpenReadOnly), and one that is not there is an error. With apply true it
// opens the data store as the service does and writes the marks.
func TrackStock(ctx context.Context, dataDir, org string, apply bool) (store.Tracking, error) {
	cfg := DefaultConfig()
	if dataDir != "" {
		cfg.DataDir = dataDir
	}
	if !apply {
		key, err := db.ResolveMasterKey()
		if err != nil {
			return store.Tracking{}, err
		}
		own, err := db.OpenReadOnly(cfg.DataDir, org, key)
		if err != nil {
			return store.Tracking{}, err
		}
		defer own.Close()
		datastore.SetOrgDBResolver(func(string) (db.DB, error) { return own, nil })
		defer datastore.SetOrgDBResolver(nil)
		return trackStock(ctx, org, false)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return store.Tracking{}, fmt.Errorf("track-stock: %w", err)
	}
	app := NewWithConfig(cfg)
	if err := app.openStore(); err != nil {
		return store.Tracking{}, err
	}
	defer func() { _ = app.DB.Close() }()
	return trackStock(ctx, org, true)
}

// trackStock is store.TrackStock over the org's store as the process resolves it.
func trackStock(ctx context.Context, org string, apply bool) (store.Tracking, error) {
	d, err := hub.OrgDB(ctx, org)
	if err != nil {
		return store.Tracking{}, err
	}
	return store.TrackStock(d, apply)
}
