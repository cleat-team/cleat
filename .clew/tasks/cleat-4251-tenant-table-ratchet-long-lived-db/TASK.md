cleat#4251: the tenant-owned-table ratchet is red only on a long-lived database — the test rebuilds that database as its reproduction and tells an operator what to do

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/a_dropped_tenants_rows_all_go_with_it_test.go` (the guard test and its diagnostics; the universe SQL at :76-87 only if the fix needs it), their tests, and one `changelog.d/` fragment only if the repo's rules count a test-diagnostic change (say which). It must not run beside another task or pull request changing that file or the plugin registry: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4251: `TestEveryTenantOwnedTableIsEmptiedByDropTenant` (`engine/a_dropped_tenants_rows_all_go_with_it_test.go:313`) builds the set of tenant-owned tables from `public`/`admin` columns named `tenant_id` (:76-87), excluding only tables that have an `admin.plugin_tables` row where `tenant_scoped`, and **fatals when a tenant-owned table is unseeded** ("a new tenant-owned table, and it needs a decision", :358-378). On a fresh `CREATE DATABASE` it passes. **On a long-lived database it fails**: `public.kafka_config` exists with the v2 shape (`event_type`/`idx_kafka_config_enabled`, `plugins/kafkaconnect/migrations.go:65-69`) because an older build applied kafkaconnect v1/v2, **v3 never ran** (the registry's v3 at `:115-116` is the version that marks `kafka_config` `TenantScoped`), so `admin.plugin_tables` has no row for it, the exclusion misses it, and the ratchet fails on a table the test then calls "new". The root is a half-migrated plugin, not a new table.

**Read at your head, and quote what you find:** the test and its universe SQL; `admin.drop_tenant`'s plugin loop (`migrations/postgres/001_schema.sql:2163-2190`, registry table :191); `plugins/kafkaconnect/migrations.go` v1/v2/v3; `engine/drop_tenant_test.go:59`'s `apply032DropTenantMigration`; `engine/every_registered_plugin_table_matches_the_live_schema_test.go`.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4251` on a line of its own, whose body says "Closes nothing."**

1. **The reproduction first, so it is red on arrival:** build the long-lived state — a PostgreSQL database where `public.kafka_config` has `tenant_id` and the v1+v2 columns and **no `admin.plugin_tables` row** (the issue's simplest form: create the table, leave the registry empty; or apply v1/v2 and not v3) — and show the test **red** with its current message before any fix. Paste the commands and the failing output.
2. **The fix — recognise the state, do not wave it through:** the diagnostic distinguishes (a) a genuinely new tenant-owned table (still a fatal, as today) from (b) a plugin table whose migration has not run: recognise it by a registered plugin's `Migrations()` `TenantScoped` entry for that table, and in that case name the repair in the message — recreate the database, or run the plugin's migrations — rather than calling it "new". It must not silently seed or exclude the table: the ratchet still fails, with the right words and the right fix named. Say what it does if the plugin is not registered at all.
3. **Tests:** the reproduction above turns from "red, calling kafka_config new" to "red, naming the unrun kafkaconnect v3 and the repair" — or, if you choose a different verdict for the half-migrated state, the words you chose and why; the genuinely-new-table case keeps its fatal message (quote it). A mutant: the recognition removed → the half-migrated case reads as new again, red.
4. **Changelog:** `none` if a test diagnostic only; say which.

**Not for this task:** a schema migration; the plugin's migrations; `drop_tenant`'s SQL; a test-harness rewrite; other dialects.

## Acceptance

- The reproduction is shown red before the fix and the after state is measured; a genuinely new table still fatals; a half-migrated plugin table names its repair; the mutant is red; nothing was seeded or excluded silently.
- `gofmt`, `go vet`, the test and its neighbours.
- Nothing is promoted or deployed.

CONTRACT.md is binding where this file and it disagree.
