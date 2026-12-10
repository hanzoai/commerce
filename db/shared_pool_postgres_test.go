package db

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hanzo.ai/commerce/util/nscontext"
	"hanzo.ai/namespace"
	"hanzo.ai/orm/pgtest"
)

func openTestPostgresDSN(t *testing.T) string {
	t.Helper()
	if dsn := os.Getenv("COMMERCE_TEST_POSTGRES_DSN"); dsn != "" {
		return throwaway(t, dsn)
	}
	srv, why := pgtest.Start()
	if srv == nil {
		t.Skipf("PostgreSQL not available: %s", why)
	}
	t.Cleanup(srv.Stop)
	dbName := fmt.Sprintf("commerce_shared_%d", time.Now().UnixNano())
	if err := srv.Exec("postgres", `CREATE DATABASE `+dbName); err != nil {
		t.Fatalf("create test db: %v", err)
	}
	return srv.DSN(pgtest.Super, dbName)
}

func TestSharedPoolSchemaValidationRejectsSQLInjection(t *testing.T) {
	dummyDB := &sql.DB{}

	// SharedPool without Schema must fail closed.
	if _, err := NewPostgresDBOn(dummyDB, &PostgresDBConfig{
		TenantID:   "acme",
		TenantType: tenantOrg,
		SharedPool: true,
	}); !errors.Is(err, ErrInvalidSchema) {
		t.Fatalf("expected ErrInvalidSchema for empty schema in SharedPool mode, got %v", err)
	}

	malicious := []string{
		"",
		"1bad_leading_digit",
		strings.Repeat("a", maxPGIdentLen+1),
		`s_a; DROP TABLE _entities;--`,
		`s_a" OR "1"="1`,
		`s_a' OR '1'='1`,
		`s_a, public`,
		`s_a.other`,
		`s_a space`,
		"s_a\x00null",
		"s_a\nSELECT 1",
		"pg_catalog",
		"PG_TEMP_1",
		"pg_toast",
		"information_schema",
		"../etc/passwd",
		`s_a"; SET search_path = public;--`,
	}
	for _, bad := range malicious {
		if _, err := NewPostgresDBOn(dummyDB, &PostgresDBConfig{
			TenantID:   "acme",
			TenantType: tenantOrg,
			Schema:     bad,
			SharedPool: true,
		}); !errors.Is(err, ErrInvalidSchema) {
			t.Errorf("NewPostgresDBOn(schema=%q) = %v, want ErrInvalidSchema", bad, err)
		}
		if _, err := OpenSharedPostgres(dummyDB, namespace.MustOrg("acme"), bad); !errors.Is(err, ErrInvalidSchema) {
			t.Errorf("OpenSharedPostgres(schema=%q) = %v, want ErrInvalidSchema", bad, err)
		}
	}
}

func TestSharedPoolHighConcurrencyMultiTenantIsolationAndAbortSafety(t *testing.T) {
	dsn := openTestPostgresDSN(t)

	// Open ONE bounded shared *sql.DB pool (NO connection-level search_path!).
	shared, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	const (
		maxOpen    = 4
		maxIdle    = 2
		numTenants = 24
	)
	shared.SetMaxOpenConns(maxOpen)
	shared.SetMaxIdleConns(maxIdle)
	shared.SetConnMaxIdleTime(30 * time.Second)
	shared.SetConnMaxLifetime(5 * time.Minute)
	defer func() { _ = shared.Close() }()

	// Pre-create all tenant schemas (as the host seam does).
	schemas := make([]string, numTenants)
	for i := range numTenants {
		s := fmt.Sprintf("s_comm_%02d", i)
		schemas[i] = s
		if _, err := shared.Exec(`CREATE SCHEMA "` + s + `"`); err != nil {
			t.Fatalf("create schema %s: %v", s, err)
		}
	}

	var peakOpen atomic.Int32
	var wg sync.WaitGroup
	errCh := make(chan error, numTenants*8)

	for i := range numTenants {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			org := fmt.Sprintf("org-%02d", idx)
			schema := schemas[idx]
			ns := namespace.MustOrg(org)

			closer, err := OpenSharedPostgres(shared, ns, schema)
			if err != nil {
				errCh <- fmt.Errorf("open %s: %w", org, err)
				return
			}
			store := closer.(*PostgresDB)
			// Closing tenant store must NOT close the shared pool.
			defer func() { _ = store.Close() }()

			ctx := nscontext.WithNamespace(context.Background(), org)

			for iter := range 5 {
				if cur := int32(shared.Stats().OpenConnections); cur > peakOpen.Load() {
					peakOpen.Store(cur)
				}

				// Same entity ID across all 24 tenants — schema isolation must keep them distinct!
				key := store.NewKey("Widget", fmt.Sprintf("w-%d", iter), 0, nil)
				want := &seamThing{Name: org, Count: idx*100 + iter, Active: iter%2 == 0}
				if _, err := store.Put(ctx, key, want); err != nil {
					errCh <- fmt.Errorf("%s put %d: %w", org, iter, err)
					return
				}

				// Trigger aborted transaction (error + rollback) to verify zero state leak.
				_ = store.RunInTransaction(ctx, func(tx Transaction) error {
					if _, err := tx.Put(store.NewKey("Widget", "aborted", 0, nil), &seamThing{Name: "aborted"}); err != nil {
						return err
					}
					return errors.New("simulated tx abort")
				}, nil)

				// Trigger canceled context mid-operation.
				if iter == 2 {
					cctx, cancel := context.WithCancel(ctx)
					cancel()
					_ = store.Get(cctx, key, &seamThing{})
				}

				// Verify sequence isolation per schema.
				seqVal, err := store.NextSequence(ctx, "counter")
				if err != nil {
					errCh <- fmt.Errorf("%s seq %d: %w", org, iter, err)
					return
				}
				if seqVal != uint64(iter) {
					errCh <- fmt.Errorf("CROSS-TENANT SEQUENCE LEAK in %s: got %d, want %d", org, seqVal, iter)
					return
				}

				// Verify Swapper and Add work with schema qualification.
				if _, err := store.Add(ctx, "sum", 10); err != nil {
					errCh <- fmt.Errorf("%s add %d: %w", org, iter, err)
					return
				}

				// Read back and verify strict tenant isolation.
				var got seamThing
				if err := store.Get(ctx, key, &got); err != nil {
					errCh <- fmt.Errorf("%s get %d: %w", org, iter, err)
					return
				}
				if got.Name != org || got.Count != idx*100+iter {
					errCh <- fmt.Errorf("CROSS-TENANT DATA LEAK in %s: got %+v, want %+v", org, got, want)
					return
				}
			}

			// Verify aborted tx row was never committed.
			if err := store.Get(ctx, store.NewKey("Widget", "aborted", 0, nil), &seamThing{}); !errors.Is(err, ErrNoSuchEntity) {
				errCh <- fmt.Errorf("%s saw aborted row: %v", org, err)
				return
			}

			// Verify Query + Count + Keys see ONLY this tenant's 5 rows.
			cnt, err := store.Query("Widget").Count(ctx)
			if err != nil || cnt != 5 {
				errCh <- fmt.Errorf("%s count = %d (err=%v), want 5", org, cnt, err)
				return
			}
			var list []*seamThing
			if _, err := store.Query("Widget").Order("Count").GetAll(ctx, &list); err != nil || len(list) != 5 {
				errCh <- fmt.Errorf("%s getall = %d (err=%v), want 5", org, len(list), err)
				return
			}
			for _, item := range list {
				if item.Name != org {
					errCh <- fmt.Errorf("CROSS-TENANT QUERY LEAK in %s: got %q", org, item.Name)
					return
				}
			}

			// Verify credential guard trigger is active in this tenant's schema.
			badCtx := nscontext.WithNamespace(context.Background(), "hk-feb5b4b27e2c0")
			if _, err := store.Put(badCtx, store.NewKey("Widget", "secret-key", 0, nil), &seamThing{Name: "bad"}); err == nil {
				errCh <- fmt.Errorf("%s credential guard allowed bearer-shaped tenant", org)
				return
			}
		}(i)
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatal(err)
	}

	// Verify the shared pool stayed strictly bounded and is STILL OPEN after all 24 stores closed!
	st := shared.Stats()
	if st.MaxOpenConnections != maxOpen {
		t.Fatalf("MaxOpenConnections = %d, want %d", st.MaxOpenConnections, maxOpen)
	}
	if st.OpenConnections > maxOpen || int(peakOpen.Load()) > maxOpen {
		t.Fatalf("shared pool exceeded MaxOpenConns %d (current=%d peak=%d)", maxOpen, st.OpenConnections, peakOpen.Load())
	}
	if st.Idle > maxIdle {
		t.Fatalf("shared pool Idle=%d exceeded MaxIdleConns=%d", st.Idle, maxIdle)
	}
	if err := shared.Ping(); err != nil {
		t.Fatalf("shared pool was closed when tenant stores closed: %v", err)
	}

	// Verify connection-level search_path never leaked onto pooled connections.
	var outsideSchema string
	if err := shared.QueryRow(`SELECT current_schema()`).Scan(&outsideSchema); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(outsideSchema, "s_comm_") {
		t.Fatalf("search_path leaked onto shared pool connection: %q", outsideSchema)
	}

	t.Logf("24 commerce tenants sharing 1 bounded *sql.DB: MaxOpen=%d PeakOpen=%d Idle=%d",
		st.MaxOpenConnections, peakOpen.Load(), st.Idle)
}

func TestSharedPoolSeamWithManagerEvictionKeepsHostPoolAlive(t *testing.T) {
	dsn := openTestPostgresDSN(t)

	shared, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	shared.SetMaxOpenConns(4)
	shared.SetMaxIdleConns(2)
	defer func() { _ = shared.Close() }()

	// Host seam backed by ONE shared *sql.DB pool.
	sharedSeam := func(ns namespace.Namespace, _ func(*sql.DB, bool) (io.Closer, error)) (io.Closer, error) {
		schema := "s_" + hex.EncodeToString([]byte(ns.String()))
		if _, err := shared.Exec(`CREATE SCHEMA IF NOT EXISTS "` + schema + `"`); err != nil {
			return nil, err
		}
		return OpenSharedPostgres(shared, ns, schema)
	}

	cfg := DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.EnableVectorSearch = false
	cfg.Seam = sharedSeam
	cfg.MaxOpenTenants = 4 // force eviction across 12 orgs!
	m, err := NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}

	for i := range 12 {
		org := fmt.Sprintf("evict-org-%02d", i)
		d, err := m.Org(org)
		if err != nil {
			t.Fatalf("Org(%s): %v", org, err)
		}
		exercise(t, d, org)
	}

	// Closing Manager evicts & closes all tenant handles, but MUST NOT close the host's shared pool.
	if err := m.Close(); err != nil {
		t.Fatalf("Manager.Close: %v", err)
	}
	if err := shared.Ping(); err != nil {
		t.Fatalf("Manager.Close closed the host's shared *sql.DB pool: %v", err)
	}
	st := shared.Stats()
	if st.OpenConnections > 4 || st.Idle > 2 {
		t.Fatalf("shared pool stats out of bounds: %+v", st)
	}
}
