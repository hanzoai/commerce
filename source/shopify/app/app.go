// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package app is the Hanzo app as Shopify is told of it: shopify.app.toml and
// its extensions, one project for the Shopify CLI. The files are embedded so
// the server's tests and the test double use the very ones that are deployed.
package app

import "embed"

// Files is the project.
//
//go:embed shopify.app.toml extensions
var Files embed.FS
