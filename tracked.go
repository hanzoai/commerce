package commerce

import (
	"context"
	"fmt"
	"os"

	"hanzo.ai/commerce/api/store"
	"hanzo.ai/commerce/source/hub"
)

// TrackStock runs store.TrackStock for one org. It opens the data store under
// dataDir (or SQL_URL) and starts nothing else; apply false changes nothing.
func TrackStock(ctx context.Context, dataDir, org string, apply bool) (store.Tracking, error) {
	cfg := DefaultConfig()
	if dataDir != "" {
		cfg.DataDir = dataDir
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return store.Tracking{}, fmt.Errorf("track-stock: %w", err)
	}
	app := NewWithConfig(cfg)
	if err := app.openStore(); err != nil {
		return store.Tracking{}, err
	}
	defer func() { _ = app.DB.Close() }()

	db, err := hub.OrgDB(ctx, org)
	if err != nil {
		return store.Tracking{}, err
	}
	return store.TrackStock(db, apply)
}
