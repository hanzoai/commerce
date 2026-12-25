// Package store — hanzo/base seam entry point.
//
// Construction:
//
//	s, err := store.New(store.Config{DataDir: "/var/lib/commerce"})
//
// Postgres override (multi-instance deployments):
//
//	s, err := store.New(store.Config{
//	    DataDir: "/var/lib/commerce",   // still used for base's aux
//	    DataDSN: "postgres://...",      // takes precedence for the main db
//	})
//
// The Store is the single construction point for collection-backed
// repositories. New() runs Bootstrap (DB connections, settings load, system
// migrations) and then RunAppMigrations (commerce-defined collections).
// Callers hold the resulting *Store for the process lifetime.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"

	"hanzo.ai/base/core"
	"hanzo.ai/base/tools/filesystem"

	// Register base's system migrations (collection tables, superusers,
	// etc.). These run during Bootstrap() — if they are not imported the
	// BaseApp starts with no `_collections` table and every subsequent
	// query fails. The main base package imports this transitively via
	// its own `base.go`, but we invoke core.NewBaseApp directly so we
	// must import explicitly.
	_ "hanzo.ai/base/migrations"

	// Register commerce-owned base migrations. The init() in each file under
	// commerce/store/migrations appends to core.AppMigrations. Importing here
	// ensures they run before the store is handed to the handlers.
	_ "hanzo.ai/commerce/store/migrations"
)

// Host is what a host that keeps no state on its own disk hands the Base in place
// of the files it would open: the two databases' pools and the filesystem uploaded
// files live in. Each field, when set, replaces its file: Data and Aux are asked
// for twice each (one pool for readers, one for the writer) and every call returns
// a pool of its own, running pgx in describe-exec mode; Files is asked for a
// filesystem per use, which the caller closes. The zero Host is the files under
// DataDir.
type Host struct {
	Data  func() (*sql.DB, error)
	Aux   func() (*sql.DB, error)
	Files func() (*filesystem.System, error)
}

// Config controls how the store connects to its backing database. Zero value
// is valid and selects the file-path SQLite default under DataDir.
type Config struct {
	// DataDir is the base filesystem path for SQLite DB files. If empty,
	// defaults to ./commerce_data (matches commerced's default).
	DataDir string

	// DataDSN is an optional PostgreSQL DSN ("postgres://user:pass@host/db").
	// When set, overrides the main data DB; aux still lives under DataDir.
	DataDSN string

	// AuxDSN is an optional PostgreSQL DSN for the auxiliary DB. When empty,
	// aux falls back to DataDir/auxiliary.db.
	AuxDSN string

	// Host, when set, places the databases and the files with the embedding host
	// and takes precedence over DataDSN and AuxDSN.
	Host Host

	// QueryTimeout is applied to all store-issued queries. Defaults to 30s
	// when zero; never unlimited — a hung query is a DoS vector.
	QueryTimeout time.Duration

	// SkipMigrations skips Base system and commerce app migrations during New()
	// when the caller knows the backing database schema is already populated
	// (e.g. CLOUD_SKIP_BOOT_MIGRATE=1). ReloadCachedCollections and
	// ReloadSettings still run during Bootstrap().
	SkipMigrations bool
}

func skipBootMigrateEnv() bool {
	v := strings.TrimSpace(os.Getenv("CLOUD_SKIP_BOOT_MIGRATE"))
	return v == "1" || strings.EqualFold(v, "true")
}

// setSkipMigrations wires cfg.SkipMigrations into core.BaseAppConfig when the
// linked hanzo.ai/base version defines SkipMigrations, keeping commerce
// compilable both standalone against older base releases and after bumping base.
func setSkipMigrations(appCfg *core.BaseAppConfig, skip bool) {
	if !skip {
		return
	}
	v := reflect.ValueOf(appCfg).Elem()
	if f := v.FieldByName("SkipMigrations"); f.IsValid() && f.CanSet() && f.Kind() == reflect.Bool {
		f.SetBool(true)
	}
}

// FromEnv builds a Config from conventional environment variables.
// Precedence matches hanzo/base: DSN set → Postgres; otherwise SQLite.
//
//	COMMERCE_DATA_DIR       data dir (default "./commerce_data")
//	COMMERCE_BASE_URL       main data DSN (Postgres) — takes precedence
//	COMMERCE_BASE_AUX       aux DSN (Postgres)
//	CLOUD_SKIP_BOOT_MIGRATE "1"/"true" skips boot-time migrations
func FromEnv() Config {
	cfg := Config{
		DataDir:        os.Getenv("COMMERCE_DATA_DIR"),
		DataDSN:        os.Getenv("COMMERCE_BASE_URL"),
		AuxDSN:         os.Getenv("COMMERCE_BASE_AUX"),
		SkipMigrations: skipBootMigrateEnv(),
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "./commerce_data"
	}
	return cfg
}

// Store is the seam between commerce's HTTP layer and hanzo/base. Add a new
// collection by (a) writing a migration under store/migrations, (b) adding a
// typed repo, (c) wiring it onto this struct.
type Store struct {
	App core.App
	KV  *KVStore
}

// New bootstraps a base app from cfg and returns a store ready to serve.
// The caller owns lifecycle: Close() releases DB handles and stops the
// base cron ticker.
func New(cfg Config) (*Store, error) {
	if cfg.DataDir == "" {
		cfg.DataDir = "./commerce_data"
	}
	if cfg.QueryTimeout == 0 {
		cfg.QueryTimeout = 30 * time.Second
	}

	appCfg := core.BaseAppConfig{
		DataDir:      cfg.DataDir,
		QueryTimeout: cfg.QueryTimeout,
		DataDSN:      cfg.DataDSN,
		AuxDSN:       cfg.AuxDSN,
		DataDB:       cfg.Host.Data,
		AuxDB:        cfg.Host.Aux,
		Files:        cfg.Host.Files,
	}
	// A host's pools draw on a connection budget the host holds for the whole process;
	// Base's own defaults (120 and 20 open) are sized for a server of its own.
	if cfg.Host.Data != nil {
		appCfg.DataMaxOpenConns, appCfg.DataMaxIdleConns = 4, 1
	}
	if cfg.Host.Aux != nil {
		appCfg.AuxMaxOpenConns, appCfg.AuxMaxIdleConns = 2, 1
	}
	setSkipMigrations(&appCfg, cfg.SkipMigrations)
	app := core.NewBaseApp(appCfg)

	if err := app.Bootstrap(); err != nil {
		return nil, fmt.Errorf("store: bootstrap: %w", err)
	}

	// Bootstrap() already ran SystemMigrations (unless SkipMigrations was set).
	// Run only commerce-owned AppMigrations registered via commerce/store/migrations.
	if !cfg.SkipMigrations {
		if err := app.RunAppMigrations(); err != nil {
			return nil, fmt.Errorf("store: migrate up: %w", err)
		}
	}

	return &Store{
		App: app,
		KV:  NewKVStore(app),
	}, nil
}

// Close releases DB handles. Safe to call once per Store.
func (s *Store) Close(_ context.Context) error {
	if s == nil || s.App == nil {
		return errors.New("store: nil app")
	}
	return s.App.ResetBootstrapState()
}
