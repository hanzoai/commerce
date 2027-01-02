// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package db

// Backwards-compatible aliases retained while downstream modules migrate from
// legacy names to canonical Hanzo SQL names (SQLDB, SQLDBConfig, NewSQLDB,
// NewSQLDBOn, OpenSharedSQL, SharedSQLOption).
type (
	PostgresDB           = SQLDB
	PostgresDBConfig     = SQLDBConfig
	SharedPostgresOption = SharedSQLOption
)

var (
	NewPostgresDB      = NewSQLDB
	NewPostgresDBOn    = NewSQLDBOn
	OpenSharedPostgres = OpenSharedSQL
)
