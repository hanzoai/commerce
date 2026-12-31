// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/datastore/query"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/util/nscontext"
)

// storeWithOneUnpaid writes a store as a service leaves it: one organization with
// one manual subscription nothing paid for, then closed.
func storeWithOneUnpaid(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	m := openWithOneUnpaid(t, dir)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// openWithOneUnpaid writes that store under dir and leaves it open.
func openWithOneUnpaid(t *testing.T, dir string) *db.Manager {
	t.Helper()
	cfg := db.DefaultConfig()
	cfg.DataDir, cfg.EnableVectorSearch = dir, false
	m, err := db.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	system, err := m.Org("system")
	if err != nil {
		t.Fatal(err)
	}
	datastore.SetDefaultDB(system)
	query.SetDefaultDB(system)

	o := organization.New(datastore.New(context.Background()))
	o.Name = "acme"
	o.MustCreate()
	s := subscription.New(datastore.New(nscontext.WithNamespace(context.Background(), "acme")))
	s.UserId, s.Status, s.ProviderType = "acme/a", subscription.Active, "internal"
	s.PlanId, s.Plan.Slug = "max", "max"
	s.PeriodStart = time.Now().UTC().Add(-time.Hour)
	s.PeriodEnd = s.PeriodStart.AddDate(0, 1, 0)
	if err := s.Create(); err != nil {
		t.Fatal(err)
	}
	return m
}

// contents is every file of dir by its digest.
func contents(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	out := map[string][32]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[path+"/"] = [32]byte{}
			return nil
		}
		b, err := os.ReadFile(path)
		out[path] = sha256.Sum256(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func clean(t *testing.T) {
	t.Helper()
	t.Setenv("SQL_URL", "")
	t.Setenv("COMMERCE_DIR", "")
}

func TestUnpaidReadsTheStoreAndChangesNothing(t *testing.T) {
	clean(t)
	dir := storeWithOneUnpaid(t)
	before := contents(t, dir)

	var out bytes.Buffer
	if err := runUnpaid([]string{"--data", dir}, &out); err != nil {
		t.Fatal(err)
	}
	var row struct{ Org, UserId, Why string }
	if err := json.Unmarshal(out.Bytes(), &row); err != nil {
		t.Fatalf("output is not one row: %v\n%s", err, out.String())
	}
	if row.Org != "acme" || row.UserId != "acme/a" || row.Why == "" {
		t.Errorf("row = %+v", row)
	}
	if after := contents(t, dir); !maps.Equal(before, after) {
		t.Errorf("the store changed: %d files before, %d after", len(before), len(after))
	}
}

// A copy of a running store holds its last writes in the write-ahead log, which
// is read with it.
func TestUnpaidReadsTheWriteAheadLog(t *testing.T) {
	clean(t)
	live := t.TempDir()
	m := openWithOneUnpaid(t, live)
	defer m.Close()
	dir := t.TempDir()
	store := filepath.Join("orgs", "system", "commerce.db")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, store)), 0o700); err != nil {
		t.Fatal(err)
	}
	copied := map[string][32]byte{}
	for _, name := range []string{store, store + "-wal"} {
		b, err := os.ReadFile(filepath.Join(live, name))
		if err != nil || len(b) == 0 {
			t.Fatalf("%s: %d bytes, %v", name, len(b), err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
		copied[name] = sha256.Sum256(b)
	}

	var out bytes.Buffer
	if err := runUnpaid([]string{"--data", dir}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "acme/a") {
		t.Errorf("output %q", out.String())
	}
	for name, sum := range copied {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || sha256.Sum256(b) != sum {
			t.Errorf("%s changed: %v", name, err)
		}
	}
}

func TestUnpaidRefusesAnyStoreButTheOneItWasGiven(t *testing.T) {
	dir := storeWithOneUnpaid(t)
	for name, c := range map[string]struct {
		args      []string
		env, want string
	}{
		"no --data":            {nil, "", "--data"},
		"mistyped":             {[]string{"--data", dir + "x"}, "", "no commerce store"},
		"empty":                {[]string{"--data", t.TempDir()}, "", "no commerce store"},
		"SQL_URL":              {[]string{"--data", dir}, "SQL_URL=postgres://elsewhere/db", "SQL_URL"},
		"another COMMERCE_DIR": {[]string{"--data", dir}, "COMMERCE_DIR=" + t.TempDir(), "COMMERCE_DIR"},
		"an argument":          {[]string{"--data", dir, "extra"}, "", "unexpected"},
	} {
		t.Run(name, func(t *testing.T) {
			clean(t)
			if k, v, ok := strings.Cut(c.env, "="); ok {
				t.Setenv(k, v)
			}
			var out bytes.Buffer
			err := runUnpaid(c.args, &out)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %q", err, c.want)
			}
			if out.Len() != 0 {
				t.Errorf("a refusal printed %q", out.String())
			}
		})
	}
	if _, err := os.Stat(dir + "x"); !os.IsNotExist(err) {
		t.Error("the mistyped directory was created")
	}
}

// A store this build would migrate is not one it can speak for.
func TestUnpaidRefusesAStoreOfAnotherVersion(t *testing.T) {
	for name, stmt := range map[string]string{
		"older": `DROP INDEX idx_entities_deleted`,
		"newer": `ALTER TABLE _entities ADD COLUMN added TEXT`,
	} {
		t.Run(name, func(t *testing.T) {
			clean(t)
			dir := storeWithOneUnpaid(t)
			h, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "orgs", "system", "commerce.db"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.Exec(stmt); err != nil {
				t.Fatal(err)
			}
			h.Close()
			before := contents(t, dir)
			err = runUnpaid([]string{"--data", dir}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "another version") {
				t.Errorf("err = %v, want another version refused", err)
			}
			if after := contents(t, dir); !maps.Equal(before, after) {
				t.Error("the refused store changed")
			}
		})
	}
}

// Stdout carries rows and nothing else, whatever the service logs.
func TestUnpaidPrintsOnlyRowsOnStdout(t *testing.T) {
	dir := storeWithOneUnpaid(t)
	bin := filepath.Join(t.TempDir(), "commerce")
	if b, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	cmd := exec.Command(bin, "unpaid", "--data", dir)
	cmd.Env = append(os.Environ(), "SQL_URL=", "COMMERCE_DIR=")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 1 || !json.Valid([]byte(lines[0])) {
		t.Errorf("stdout:\n%s", stdout.String())
	}
}
