// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package ui exposes THE Commerce admin export as an embedded filesystem.
//
// There is one Commerce admin: app/admin (@hanzo/commerce-dashboard, native Go
// `spa build -base-path /admin` static SPA on @hanzo/ui + @hanzo/gui — the same
// component set the cloud console renders). scripts/sync-admin-ui.sh copies
// app/admin/dist into ui/dist, which is baked into the commerced binary at
// compile time — no external static-assets directory, no sidecar, no separate deploy.
//
// dist/ is BUILD OUTPUT, not tracked content: gitignored but for .gitkeep, and
// produced by Dockerfile's admin-build stage before `go build`.
//
// Mounted at /admin/* (commerce.go), and the export is BUILT for that path:
// `spa build -base-path /admin` emits chunk URLs under /admin/assets/* and the
// client router resolves routes under the same prefix. An export built for "/"
// cannot be served from a sub-path at all — its root-absolute /assets/* escapes
// the mount and its router 404s on its own pathname.
package ui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// FS returns the embedded built-UI filesystem rooted at dist/.
// Empty when scripts/sync-admin-ui.sh has not been run.
func FS() fs.FS {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return distFS
	}
	return sub
}
