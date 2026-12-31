package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"

	commerce "hanzo.ai/commerce"
)

// runTrack marks once, for one org, which stock written before the fact was
// stored is counted. It prints what it could not decide and serves nothing.
//
//	commerce track-stock <org>
func runTrack(args []string) error {
	fs := flag.NewFlagSet("track-stock", flag.ContinueOnError)
	dataDir := fs.String("data", envStr("COMMERCE_DIR", "./commerce_data"), "data directory")
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return fmt.Errorf("usage: commerce track-stock <org> [--data <dir>]")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	ctx := context.Background()
	srv, err := commerce.Embed(ctx, commerce.EmbedConfig{DataDir: *dataDir, Logger: slog.Default()})
	if err != nil {
		return err
	}
	defer func() { _ = srv.Stop(ctx) }()

	out, err := commerce.TrackStock(ctx, args[0])
	fmt.Printf("counted %d: %s\nundecided %d (at zero, no limit until a count or a policy is set): %s\n",
		len(out.Counted), strings.Join(out.Counted, " "), len(out.Undecided), strings.Join(out.Undecided, " "))
	return err
}
