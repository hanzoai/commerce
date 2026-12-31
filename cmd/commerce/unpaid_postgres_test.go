// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package main

import (
	"bytes"
	"context"
	"database/sql"
	"net/url"
	"os"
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

// postgres writes a commerce store with one unpaid plan into a fresh database of
// the server COMMERCE_TEST_POSTGRES_DSN names, as the service does, and answers
// its URL as the owner and as a role that may only read it.
func postgres(t *testing.T) (owner, reader string, exec func(string)) {
	t.Helper()
	admin := os.Getenv("COMMERCE_TEST_POSTGRES_DSN")
	if admin == "" {
		t.Skip("COMMERCE_TEST_POSTGRES_DSN not set")
	}
	run := func(dsn, stmt string) {
		t.Helper()
		h, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		if _, err := h.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	run(admin, `DROP DATABASE IF EXISTS unpaid_test WITH (FORCE)`)
	run(admin, `CREATE DATABASE unpaid_test`)
	run(admin, `DROP ROLE IF EXISTS unpaid_reader`)
	run(admin, `CREATE ROLE unpaid_reader LOGIN`)
	u.Path = "/unpaid_test"
	owner = u.String()
	exec = func(stmt string) { run(owner, stmt) }

	store, err := db.NewPostgresDB(&db.PostgresDBConfig{DSN: owner, TenantID: "system", TenantType: "org"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	datastore.SetDefaultDB(store)
	query.SetDefaultDB(store)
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
	exec(`GRANT SELECT ON ALL TABLES IN SCHEMA public TO unpaid_reader`)
	u.User = url.User("unpaid_reader")
	return owner, u.String(), exec
}

// readOnly is dsn with the session defaulting to read-only.
func readOnly(dsn string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "default_transaction_read_only=on"
}

func TestUnpaidReadsAPostgresStore(t *testing.T) {
	clean(t)
	_, reader, _ := postgres(t)
	var out bytes.Buffer
	if err := runUnpaid([]string{"--sql", readOnly(reader)}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"userId":"acme/a"`) {
		t.Errorf("output %q", out.String())
	}
}

func TestUnpaidRefusesASessionThatCanWrite(t *testing.T) {
	clean(t)
	owner, reader, exec := postgres(t)
	for name, c := range map[string]struct{ dsn, want string }{
		"a writer":               {owner, "transaction_read_only is off"},
		"a superuser, read-only": {readOnly(owner), "superuser"},
		"a reader, not set":      {reader, "transaction_read_only is off"},
	} {
		err := runUnpaid([]string{"--sql", c.dsn}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// A role that only asks to be read-only, but holds the right to write, is refused.
	exec(`GRANT UPDATE ON _entities TO unpaid_reader`)
	err := runUnpaid([]string{"--sql", readOnly(reader)}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "can write 1 table") {
		t.Errorf("a role with a write right: %v", err)
	}
}

// Nothing is migrated: a database with no store is refused and left empty.
func TestUnpaidCreatesNothingInPostgres(t *testing.T) {
	clean(t)
	_, reader, exec := postgres(t)
	exec(`DROP TABLE _entities`)
	err := runUnpaid([]string{"--sql", readOnly(reader)}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "no commerce store") {
		t.Fatalf("err = %v", err)
	}
	exec(`DO $$ BEGIN IF to_regclass('_entities') IS NOT NULL THEN RAISE 'the store was created'; END IF; END $$`)
}

// A standby is in recovery: its owner is read-only there and may run the list.
func TestUnpaidReadsAStandby(t *testing.T) {
	clean(t)
	standby := os.Getenv("COMMERCE_TEST_POSTGRES_STANDBY_DSN")
	if standby == "" {
		t.Skip("COMMERCE_TEST_POSTGRES_STANDBY_DSN not set")
	}
	postgres(t)
	u, err := url.Parse(standby)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/unpaid_test"
	var out bytes.Buffer
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Second) {
		out.Reset()
		if err = runUnpaid([]string{"--sql", u.String()}, &out); err == nil && out.Len() > 0 || time.Now().After(deadline) {
			break
		}
	}
	if err != nil || !strings.Contains(out.String(), "acme/a") {
		t.Errorf("standby: %v %q", err, out.String())
	}
}
