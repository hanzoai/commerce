package commerce

import (
	"context"

	"hanzo.ai/commerce/api/store"
	"hanzo.ai/commerce/source/hub"
)

// TrackStock runs store.TrackStock for one org, once, on a booted app.
func TrackStock(ctx context.Context, org string) (store.Tracking, error) {
	db, err := hub.OrgDB(ctx, org)
	if err != nil {
		return store.Tracking{}, err
	}
	return store.TrackStock(db)
}
