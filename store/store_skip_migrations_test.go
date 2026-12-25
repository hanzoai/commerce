package store

import (
	"path/filepath"
	"sync/atomic"
	"testing"

	"hanzo.ai/base/core"
)

func TestStoreRunAppMigrationsAndSkipMigrations(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "commerce")

	// First boot creates system + commerce app collections (commerce_kv) via RunAppMigrations.
	s1, err := New(Config{DataDir: dataDir})
	if err != nil {
		t.Fatalf("first store.New: %v", err)
	}
	if err := s1.KV.Set("boot-key", []byte("boot-val"), 0); err != nil {
		t.Fatalf("KV.Set: %v", err)
	}
	if err := s1.Close(nil); err != nil {
		t.Fatalf("s1.Close: %v", err)
	}

	// Register a sentinel app migration without mutating the original AppMigrations backing slice.
	origApp := core.AppMigrations
	t.Cleanup(func() {
		core.AppMigrations = origApp
	})
	var appSentinelRan atomic.Int32
	var list core.MigrationsList
	for _, m := range origApp.Items() {
		list.Add(m)
	}
	list.Add(&core.Migration{
		File: "9999999999_sentinel_commerce_app",
		Up: func(txApp core.App) error {
			appSentinelRan.Add(1)
			return nil
		},
	})
	core.AppMigrations = list

	// Re-open with SkipMigrations: true — must NOT run app migrations, while KV reads still work.
	s2, err := New(Config{DataDir: dataDir, SkipMigrations: true})
	if err != nil {
		t.Fatalf("SkipMigrations store.New: %v", err)
	}
	defer func() { _ = s2.Close(nil) }()

	if appSentinelRan.Load() != 0 {
		t.Fatalf("expected commerce app migrations to be skipped, ran %d times", appSentinelRan.Load())
	}
	got, err := s2.KV.Get("boot-key")
	if err != nil || string(got) != "boot-val" {
		t.Fatalf("KV.Get after SkipMigrations boot = (%q, %v), want (%q, nil)", got, err, "boot-val")
	}
}

func TestStoreFromEnvSkipMigrations(t *testing.T) {
	t.Setenv("CLOUD_SKIP_BOOT_MIGRATE", "")
	if cfg := FromEnv(); cfg.SkipMigrations {
		t.Fatal("expected SkipMigrations=false when CLOUD_SKIP_BOOT_MIGRATE is unset")
	}

	t.Setenv("CLOUD_SKIP_BOOT_MIGRATE", "1")
	if cfg := FromEnv(); !cfg.SkipMigrations {
		t.Fatal("expected SkipMigrations=true when CLOUD_SKIP_BOOT_MIGRATE=1")
	}

	t.Setenv("CLOUD_SKIP_BOOT_MIGRATE", "true")
	if cfg := FromEnv(); !cfg.SkipMigrations {
		t.Fatal("expected SkipMigrations=true when CLOUD_SKIP_BOOT_MIGRATE=true")
	}
}
