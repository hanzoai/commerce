package store

import (
	"net/http"
	"strings"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/billing/paywall"
	"github.com/hanzoai/commerce/datastore"
	storemodel "github.com/hanzoai/commerce/models/store"
)

// accessState is GET /store/access: whether the org may use the commerce
// admin, and why. It is paywall.Decide's answer, the same one paywall.Require
// gates every merchant route on, so the admin never shows a page the API
// refuses or hides one it serves.
type accessState struct {
	Allowed bool   `json:"allowed"`
	Status  string `json:"status"`
}

func resolveStore(c *zip.Ctx, db *datastore.Datastore) (*storemodel.Store, error) {
	id := strings.TrimSpace(c.Header("X-Store-Id"))
	if id == "" {
		id = strings.TrimSpace(c.Param("storeid"))
	}
	if id != "" {
		s := storemodel.New(db)
		if err := s.GetById(id); err != nil {
			return nil, err
		}
		return s, nil
	}

	stores := make([]storemodel.Store, 0, 1)
	if _, err := storemodel.Query(db).Limit(1).GetAll(&stores); err != nil {
		return nil, err
	}
	if len(stores) == 0 {
		return nil, nil
	}
	s := storemodel.New(db)
	if err := s.GetById(stores[0].Id()); err != nil {
		return nil, err
	}
	return s, nil
}

func getAccess(c *zip.Ctx) error {
	allowed, status, err := paywall.Decide(c)
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, accessState{Status: "unavailable"})
	}
	return c.JSON(http.StatusOK, accessState{Allowed: allowed, Status: status})
}
