cleat#4879 S2: the worker's two plugin-database flags, and pool selection in both startup paths

**Scope, first line: `cmd/cleat-worker`'s configuration and startup. The flags, their validation, and which pool the plugin handle receives.**

## Why this task exists

`docs/design/plugin-database-handle.md` §3 (merged) decided the operator supplies a second PostgreSQL database for plugins with **two worker flags only** (`--plugin-db`, `--plugin-migrate-db`), never environment fallbacks; non-PostgreSQL drivers are refused; the target must be a distinct database on the same cluster as the engine/admin database, verified by `pg_control_system().system_identifier` and the catalog OID; an unusable pool is a startup error, never a silent fallback. S1 (the raw field removal) is merged; the migrations/tenant-drop/verification slices are S3+.

## For this task

1. Add the two flags; validate per §3: `postgres://` URL with a database name, refused on MySQL/SQL Server drivers, migration credentials refused without a runtime URL, `--max-plugin-connections` must be positive when a DSN is set.
2. Select the pool in **both** startup paths (sharded and unsharded): with an empty flag, today's behaviour exactly; with a value, the plugin handle and pool come from that database.
3. Implement the identity check §3 specifies, probing each configured target with its own credentials: same cluster identifier, different database OID; a failed probe is a startup error naming the flag (never the DSN).
4. Tests: each validation refusal; a valid configuration routes the plugin pool (assert the handle's connection actually lands there — a marker table or `current_database()`), in the sharded path too; an empty flag leaves behaviour unchanged.
5. Do not touch migrations, tenant drop or the verification workflow — those are S3–S6 and the design gates the feature on all of them.

## Acceptance

- `go build`, `go vet`, `go test ./cmd/cleat-worker/` plus the tree-scanning guards green; each new test's red-before.
- One changelog fragment (operator-visible flags), and the docs line the flags need where `--max-plugin-connections` is documented.
- `Refs #4879`, `Refs #4930`. State in the PR that the feature stays unreleasable until S3–S6 (the design's gate).

CONTRACT.md is binding and wins where this file and it disagree.
