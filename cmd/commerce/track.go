package main

import (
	"context"
	"flag"
	"fmt"
	"strings"

	commerce "hanzo.ai/commerce"
)

// runTrack says, for one org, which stock written before the fact was stored is
// counted, and with --apply records it. It opens the store and serves nothing.
//
//	commerce track-stock <org> [--apply] [--data <dir>]
func runTrack(args []string) error {
	fs := flag.NewFlagSet("track-stock", flag.ContinueOnError)
	dataDir := fs.String("data", envStr("COMMERCE_DIR", "./commerce_data"), "data directory")
	apply := fs.Bool("apply", false, "write the marks; without it nothing is changed")
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return fmt.Errorf("usage: commerce track-stock <org> [--apply] [--data <dir>]")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("track-stock: unexpected %q", fs.Arg(0))
	}

	out, err := commerce.TrackStock(context.Background(), *dataDir, args[0], *apply)
	verb := "would count (nothing changed; --apply writes)"
	if *apply {
		verb = "counted"
	}
	fmt.Printf("%s %d: %s\nundecided %d (at zero, no limit until a count or a policy is set): %s\n",
		verb, len(out.Counted), strings.Join(out.Counted, " "), len(out.Undecided), strings.Join(out.Undecided, " "))
	return err
}
