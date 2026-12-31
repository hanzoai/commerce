package commerce

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	billingPkg "hanzo.ai/commerce/api/billing"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/datastore/query"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/nscontext"
)

// UnpaidPlans lists the live paid plans that read free for want of payment, in
// every organization of the store. The store is the one the service serves from:
// PostgreSQL at sqlURL (a replica or a copy), with each organization's own SQLite
// store under dataDir when one is named; or, with no sqlURL, the SQLite stores
// under dataDir. Run it from `commerce unpaid` before shipping a build that
// requires a paid invoice.
//
// It boots nothing: the stores are opened read-only (db.OpenReadOnly,
// db.OpenPostgresReadOnly), so nothing is served, watched, created or migrated. It points the process's datastore at
// them, so it is for a process that does nothing else.
func UnpaidPlans(ctx context.Context, dataDir, sqlURL string, masterKey []byte) ([]billingPkg.Unpaid, error) {
	var system db.DB
	var err error
	if sqlURL != "" {
		system, err = db.OpenPostgresReadOnly(sqlURL)
	} else {
		system, err = db.OpenReadOnly(dataDir, "system", masterKey)
	}
	if err != nil {
		return nil, err
	}
	defer system.Close()
	datastore.SetDefaultDB(system)
	query.SetDefaultDB(system)

	own := map[string]db.DB{}
	defer func() {
		for _, store := range own {
			store.Close()
		}
	}()
	datastore.SetOrgDBResolver(func(org string) (db.DB, error) { return own[org], nil })
	defer datastore.SetOrgDBResolver(nil)

	names, err := orgNames(ctx, dataDir)
	if err != nil {
		return nil, err
	}
	return billingPkg.UnpaidPlans(ctx, names, func(ctx context.Context, name string) ([]*datastore.Datastore, error) {
		ctx = nscontext.WithNamespace(ctx, name)
		dbs := []*datastore.Datastore{datastore.New(ctx)}
		if dataDir == "" {
			return dbs, nil
		}
		path, err := db.StorePath(dataDir, name)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return dbs, nil
		} else if err != nil {
			return nil, err
		}
		store, err := db.OpenReadOnly(dataDir, name, masterKey)
		if err != nil {
			return nil, err
		}
		own[name] = store
		return append(dbs, datastore.NewNamespaced(ctx)), nil
	})
}

// orgNames is every organization the store knows: each one recorded, and each
// with a store of its own. None at all means this is not a commerce store.
func orgNames(ctx context.Context, dataDir string) ([]string, error) {
	orgs := make([]*organization.Organization, 0)
	if _, err := organization.Query(datastore.New(ctx)).GetAll(&orgs); err != nil {
		return nil, fmt.Errorf("list organizations: %w", err)
	}
	if len(orgs) == 0 {
		return nil, fmt.Errorf("no organizations found in the store")
	}
	names := make([]string, 0, len(orgs))
	for _, o := range orgs {
		names = append(names, o.Name)
	}
	if dataDir == "" {
		return names, nil
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "orgs"))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		// "system" is the shared store, and no tenant's own store takes a
		// reserved name (datastore.NewNamespaced).
		if e.IsDir() && !slices.Contains([]string{"system", "admin", "default"}, e.Name()) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}
