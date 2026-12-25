package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"hanzo.ai/namespace"
)

// probeDriver records whether BeginTx / Exec / Query was called on a *sql.DB so
// SkipMigrate tests run cleanly without an external PostgreSQL server.
var (
	probeDriverOnce sync.Once
	probeMu         sync.Mutex
	probeCounters   = map[string]*probeCounter{}
)

type probeCounter struct {
	begins  atomic.Int32
	execs   atomic.Int32
	queries atomic.Int32
}

type probeDriver struct{}

func (probeDriver) Open(name string) (driver.Conn, error) {
	probeMu.Lock()
	c := probeCounters[name]
	probeMu.Unlock()
	if c == nil {
		c = &probeCounter{}
	}
	return &probeConn{c: c}, nil
}

type probeConn struct{ c *probeCounter }

func (p *probeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("probe: unexpected prepare")
}
func (p *probeConn) Close() error { return nil }
func (p *probeConn) Begin() (driver.Tx, error) {
	p.c.begins.Add(1)
	return nil, errors.New("probe: migration tx started")
}
func (p *probeConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	p.c.begins.Add(1)
	return nil, errors.New("probe: migration tx started")
}
func (p *probeConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	p.c.execs.Add(1)
	return driver.RowsAffected(0), nil
}
func (p *probeConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	p.c.queries.Add(1)
	return nil, errors.New("probe: unexpected query")
}

func openProbeDB(t *testing.T, name string) (*sql.DB, *probeCounter) {
	t.Helper()
	probeDriverOnce.Do(func() {
		sql.Register("commerce_skip_migrate_probe", probeDriver{})
	})
	c := &probeCounter{}
	probeMu.Lock()
	probeCounters[name] = c
	probeMu.Unlock()
	t.Cleanup(func() {
		probeMu.Lock()
		delete(probeCounters, name)
		probeMu.Unlock()
	})
	h, err := sql.Open("commerce_skip_migrate_probe", name)
	if err != nil {
		t.Fatalf("sql.Open probe: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h, c
}

func TestSkipMigrateSkipsAdvisoryMigrationTx(t *testing.T) {
	ns := namespace.MustOrg("acme")

	t.Run("default runs migrate tx", func(t *testing.T) {
		t.Setenv("CLOUD_SKIP_BOOT_MIGRATE", "")
		h, c := openProbeDB(t, t.Name())
		_, err := OpenSharedPostgres(h, ns, "s_acme")
		if err == nil || !strings.Contains(err.Error(), "migration tx started") {
			t.Fatalf("expected migrate tx to run, got err=%v", err)
		}
		if c.begins.Load() != 1 {
			t.Fatalf("begins = %d, want 1", c.begins.Load())
		}
	})

	t.Run("PostgresDBConfig.SkipMigrate skips migrate tx", func(t *testing.T) {
		h, c := openProbeDB(t, t.Name())
		pdb, err := NewPostgresDBOn(h, &PostgresDBConfig{
			TenantID:     "acme",
			TenantType:   tenantOrg,
			TenantColumn: seamTenantColumn,
			Schema:       "s_acme",
			SharedPool:   true,
			SkipMigrate:  true,
		})
		if err != nil {
			t.Fatalf("NewPostgresDBOn with SkipMigrate=true: %v", err)
		}
		defer func() { _ = pdb.Close() }()
		if c.begins.Load() != 0 || c.execs.Load() != 0 || c.queries.Load() != 0 {
			t.Fatalf("expected 0 DB calls with SkipMigrate=true, got begins=%d execs=%d queries=%d",
				c.begins.Load(), c.execs.Load(), c.queries.Load())
		}
		if !strings.Contains(pdb.sqlGet, `"s_acme"."_entities"`) {
			t.Fatalf("expected schema-qualified sqlGet, got %q", pdb.sqlGet)
		}
	})

	t.Run("OpenSharedPostgres WithSkipMigrate(true) skips migrate tx", func(t *testing.T) {
		t.Setenv("CLOUD_SKIP_BOOT_MIGRATE", "")
		h, c := openProbeDB(t, t.Name())
		closer, err := OpenSharedPostgres(h, ns, "s_acme", WithSkipMigrate(true))
		if err != nil {
			t.Fatalf("OpenSharedPostgres(WithSkipMigrate(true)): %v", err)
		}
		defer func() { _ = closer.Close() }()
		if c.begins.Load() != 0 {
			t.Fatalf("begins = %d, want 0", c.begins.Load())
		}
	})

	t.Run("CLOUD_SKIP_BOOT_MIGRATE=1 skips migrate tx by default", func(t *testing.T) {
		t.Setenv("CLOUD_SKIP_BOOT_MIGRATE", "1")
		h, c := openProbeDB(t, t.Name())
		closer, err := OpenSharedPostgres(h, ns, "s_acme")
		if err != nil {
			t.Fatalf("OpenSharedPostgres with CLOUD_SKIP_BOOT_MIGRATE=1: %v", err)
		}
		defer func() { _ = closer.Close() }()
		if c.begins.Load() != 0 {
			t.Fatalf("begins = %d, want 0", c.begins.Load())
		}
	})

	t.Run("WithSkipMigrate(false) overrides CLOUD_SKIP_BOOT_MIGRATE=1", func(t *testing.T) {
		t.Setenv("CLOUD_SKIP_BOOT_MIGRATE", "1")
		h, c := openProbeDB(t, t.Name())
		_, err := OpenSharedPostgres(h, ns, "s_acme", WithSkipMigrate(false))
		if err == nil || !strings.Contains(err.Error(), "migration tx started") {
			t.Fatalf("expected explicit WithSkipMigrate(false) to run migrate tx, got err=%v", err)
		}
		if c.begins.Load() != 1 {
			t.Fatalf("begins = %d, want 1", c.begins.Load())
		}
	})

	t.Run("SkipMigrate still fails closed on invalid schema", func(t *testing.T) {
		h, c := openProbeDB(t, t.Name())
		if _, err := OpenSharedPostgres(h, ns, `bad; DROP TABLE _entities;--`, WithSkipMigrate(true)); !errors.Is(err, ErrInvalidSchema) {
			t.Fatalf("expected ErrInvalidSchema, got %v", err)
		}
		if c.begins.Load() != 0 {
			t.Fatalf("begins = %d, want 0", c.begins.Load())
		}
	})
}
