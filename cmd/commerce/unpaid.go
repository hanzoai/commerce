// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	commerce "hanzo.ai/commerce"
	"hanzo.ai/commerce/db"
)

// runUnpaid prints, one JSON object per line on out, every live paid plan that
// reads free for want of payment, and the count on stderr.
//
// It reads the SQLite store under --data and nothing else, and changes nothing in
// it. An encrypted store takes COMMERCE_KMS_MASTER_KEY, as the service does.
//
//	commerce unpaid --data <a copy of the store>
func runUnpaid(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("unpaid", flag.ContinueOnError)
	dataDir := fs.String("data", "", "data directory of the store (use a copy); required")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := onlyStore(*dataDir); err != nil {
		return err
	}
	key, err := db.ResolveMasterKey()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rows, err := commerce.UnpaidPlans(ctx, *dataDir, key)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "commerce: unpaid: %d subscription(s) read free for want of payment\n", len(rows))
	return nil
}

// onlyStore refuses to run unless dataDir is the store named, and the only one the
// environment names: a list read from another store would pass for this one's.
func onlyStore(dataDir string) error {
	if dataDir == "" {
		return fmt.Errorf("--data <dir> is required")
	}
	if os.Getenv("SQL_URL") != "" {
		return fmt.Errorf("SQL_URL is set, so the service's store is that database and not --data; this command reads SQLite stores only")
	}
	if env := os.Getenv("COMMERCE_DIR"); env != "" {
		a, aerr := filepath.Abs(env)
		b, berr := filepath.Abs(dataDir)
		if aerr != nil || berr != nil || a != b {
			return fmt.Errorf("COMMERCE_DIR names %q, not --data %q; unset it or make them agree", env, dataDir)
		}
	}
	return nil
}

// quietStdout sends everything the process prints or logs to stderr and returns
// the real stdout, which is left for results.
func quietStdout() *os.File {
	out := os.Stdout
	os.Stdout = os.Stderr
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	return out
}
