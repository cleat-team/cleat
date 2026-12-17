package main

// coreTables is every table cleat's own migrations create, schema-qualified.
//
// It is the population `check-db` reports on, and it is NOT maintained by
// hand: TestCoreTablesMatchTheMigrations parses migrations/postgres/*.sql and
// fails if this slice and those files disagree in either direction. The list it
// replaced had drifted both ways at once -- four names that never existed, and
// ten real tables it omitted -- which is what a hand-kept copy of a schema does
// given enough time. cleat#1216.
//
// PLUGIN tables are deliberately absent. A plugin's tables exist only where
// that plugin is installed, so requiring them would report a correct database
// as incomplete -- the same false alarm this list is being fixed for, arriving
// from the opposite direction.
var coreTables = []string{
	"workflow_retention_sweeps",
	"admin.orgs",
	"admin.plugin_tables",
	"admin.plugin_dep_overrides",
	"admin.capability_admission_overrides",
	"admin.registered_capabilities",
	"admin.schedule_coverage_marks",
	"admin.schedule_coverage_state",
	"admin.registered_plugins",
	"admin.operator_api_keys",
	"admin.tenant_api_keys",
	"admin.tenant_roles",
	"admin.tenant_tombstones",
	"admin.tenant_egress_allow",
	"admin.tenant_service_grants",
	"admin.tenants",
	"admin.workers",
	"concurrency_keys",
	"event_history",
	"idempotency_keys",
	"library.bundle_members",
	"library.bundles",
	"library.members",
	"payload_encryption_ever_enabled",
	"plugin_defs",
	"deployment_secrets",
	"queues",
	"queue_holders",
	"queue_rate_tokens",
	"slack_workspace",
	"tenant_domains",
	"tenant_library_installs",
	"tenant_secrets",
	"tenant_settings",
	"tenant_policy_bounds",
	"change_feed_meta",
	"workflow_change_heads",
	"workflow_change_marks",
	"workflow_changes",
	"workflow_defs",
	"workflow_instances",
	"workflow_leases",
	"workflow_memory_samples",
	"workflow_memory_stats",
	"workflow_payloads",
	"workflow_state_sort",
	"workflow_promises",
	"workflow_routing",
	"workflow_schedules",
	"workflow_signals",
	"workflow_tags",
	"workflow_update_requests",
}

// postgresOnlyTables is the subset of coreTables that exists ONLY in
// migrations/postgres, by design rather than by omission.
//
// Two readers of coreTables need to agree on this, not just the test:
// TestQualifiedTableMatchesEachDialectsMigrations (dialect_tables_test.go)
// checks every coreTables entry against all three dialects' migrations, which
// is right for a table every dialect is supposed to have and wrong for one
// that genuinely does not exist on two of them -- that test's own doc comment
// already distinguishes "the mapping is wrong" from "this dialect is
// genuinely missing the table", and this set is how it tells the two apart
// instead of reporting the second as the first. runCheckDB (checkdb.go) loops
// over the same slice to report operator-facing "TABLES: N accessible, M
// missing" output, and without the same skip it reported a false MISSING on
// every healthy non-PostgreSQL deployment the moment this entry existed --
// found by running check-db against a real, freshly-migrated MySQL database
// (cleat-review2, #2924 round 7).
//
// payload_encryption_ever_enabled (cleat#2324, defined in migrations/postgres/001_schema.sql) is
// the first entry: encrypt-sensitive-payloads is a PostgreSQL-only feature --
// MySQL and SQL Server have no equivalent key-ring flag and no migration
// defining this table -- so a MySQL or SQL Server database lacking it is
// correct, not incomplete.
//
// workflow_leases/workflow_payloads (cleat#3245 Phase 3 step 1,
// migrations/postgres/016 (folded into migrations/postgres/001_schema.sql
// by #3358)) are PostgreSQL-only by the issue's own scoping
// decision -- MySQL and SQL Server have no equivalent migration and carry
// this state on workflow_instances itself, same reasoning as the entry
// above.
//
// The four change-feed tables (cleat#4553) were PostgreSQL-only in this build by a maintainer
// decision of 2026-12-01 ("build PostgreSQL first"). SQL Server now has them too
// (migrations/mssql/026_the_change_feed_tables_exist_and_are_off.sql; the producers half of
// cleat#4553), so they belong in notOnMySQLTables, not here: leaving them here would make
// cleatctl check-db treat a SQL Server deployment missing 026 as healthy. MySQL still has none.
var postgresOnlyTables = map[string]bool{
	"payload_encryption_ever_enabled": true,
	"workflow_leases":                 true,
	"workflow_payloads":               true,
}

// notOnMySQLTables is the subset of coreTables that PostgreSQL and SQL Server have and
// MySQL does not, by decision: workflow libraries are PostgreSQL and SQL Server only
// (cleat#3540, migrations/{postgres,mssql}/005_workflow_libraries.sql), and MySQL has no
// 005. The tenant tombstone is the same kind of table: dropping a tenant over the API is
// PostgreSQL and SQL Server only (cleat#3552, 007_a_dropped_tenant_leaves_a_tombstone.sql
// on both, and MySQL has none). The four change-feed tables (cleat#4553) joined them when
// SQL Server got migration 026. Fleet schedule coverage evidence shares the PostgreSQL
// and SQL Server footprint (cleat#5116). MySQL deployments can omit these tables.
var notOnMySQLTables = map[string]bool{
	"admin.schedule_coverage_marks": true,
	"admin.schedule_coverage_state": true,
	"admin.tenant_tombstones":       true,
	"change_feed_meta":              true,
	"library.bundle_members":        true,
	"library.bundles":               true,
	"library.members":               true,
	"tenant_library_installs":       true,
	"workflow_change_heads":         true,
	"workflow_change_marks":         true,
	"workflow_changes":              true,
}

// absentByDesign reports whether a core table is not expected on the named dialect
// ("postgres", "mysql" or "mssql").
func absentByDesign(dialectName, table string) bool {
	if dialectName != "postgres" && postgresOnlyTables[table] {
		return true
	}
	return dialectName == "mysql" && notOnMySQLTables[table]
}
