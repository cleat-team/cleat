# Contract: cleat-4946-slice-3a-pool-record — the pool capability record

**Parent:** cleat-4946-slice-3-admission

The base is `origin/develop` at the time of your rebase (slice 3's planning read it at `49e2e0a5`, with slices 1 and 2 merged). The PR targets `develop`.

## Scope

One new table per dialect, the engine-side record (write + read), and the worker's registration write. No deploy gate and no claim check here: the table is inert until 3b reads it. What you deliver is what 3b queries (`CapabilitySource`, the table) and what 3c consumes (`servedCalls`, the Worker fields).

## Files

- `migrations/{postgres,mysql,mssql}/` — one new up-only migration per dialect
- `engine/capability_record.go` (new), `engine/worker_registry.go` (the registration write only)
- `migration/the_shared_schema_surface_is_a_declared_list_test.go` — one entry
- `cmd/cleat-worker/main.go` (the registration call site only), `cmd/cleat-worker/capabilities_route.go` (the `servedCalls` helper only), `cmd/cleat-worker/setup.go` (Worker struct fields only)
- tests under `engine/` and `cmd/cleat-worker/`
- **Not** `cmd/cleat-worker/server.go`, the pre-flight block in `setup.go`, the bound, `engine/store_lifecycle.go`, `engine/mysql_lifecycle.go`, `engine/mssql_lifecycle.go`, `engine/query_builder.go`, `engine/store_types.go` (3b's and 3c's), `cmd/cleat/`, `.github/workflows/`, `deploy/`, `CHANGELOG.md`, `docs/design/`, `tiers.yaml`

## Migrations — binding

- Next free at DAG start: PostgreSQL **028**, MySQL **026**, SQL Server **043**. Re-check at your rebase (`ls migrations/<dialect>/`); numbers collide only at the merge queue — if CI reports a collision, renumber, do not merge around it.
- Migrations are up-only (`migration.Runner` has no down path; `schema_migrations` records applied versions only). "Every migration needs its down-path/test as the surrounding migrations do" resolves to: the migration applies on all three dialects and is idempotent (a re-run stays green).
- Table `admin.registered_capabilities` (unprefixed `registered_capabilities` on MySQL):
  - `capability_id`, varchar ≤ 128, **binary collation** on MySQL/MSSQL — the same reason `registered_plugins.plugin_name` has one: the deploy check must agree with the worker's exact id, byte for byte;
  - `state` in (`served`,`disabled`), CHECK-constrained;
  - `disabled_by` **NOT NULL DEFAULT ''** — SQL Server and MySQL refuse NULL in a primary key, so "the whole tuple is the key" is implementable only with `''` for `served` rows;
  - `first_seen_at`, `last_seen_at`;
  - PK `(capability_id, state, disabled_by)`;
  - privileges mirror `registered_plugins`: SELECT/INSERT/UPDATE granted, **DELETE revoked** (`DENY DELETE` on MSSQL) — "never deleted" is a privilege, not a comment.
- Add `admin.registered_capabilities` to the declared shared-schema list with a comment giving its reason: which `call.*` ids any worker in the pool has ever served is a deployment-wide fact, and a per-pool copy would let two pools disagree about whether a deploy is admissible.

## Engine code — `engine/capability_record.go` (new)

- `type CapabilityRow struct { ID, State, DisabledBy string }` with json tags.
- `type CapabilityState struct { Served bool; Disabled bool; DisabledBy []string }` — the per-id read result. (Alternative shapes acceptable; the invariants below are binding.)
- `recordCapabilitiesOn(ctx context.Context, q DBTX, d Dialect, rows []CapabilityRow) error` — **one statement per row**: PostgreSQL `INSERT … ON CONFLICT DO NOTHING`; MySQL `INSERT … ON DUPLICATE KEY UPDATE capability_id = capability_id` — **not `INSERT IGNORE`**, which suppresses every error including truncation and NOT NULL violations, not only the duplicate-key one; SQL Server `MERGE … WHEN NOT MATCHED THEN INSERT`. Insert-if-absent: an existing row is not touched (no `last_seen_at` update).
- `CapabilitySource` interface with one read method, e.g. `ServedCapabilities(ctx, ids []string) (map[string]CapabilityState, error)` — this exact signature is what 3b consumes; keep it narrow. A missing id reads as absent, never as an error.
- The `CapabilityRecord{DB, Dialect}` implementation and the table-name helper (unprefixed on MySQL), reading from the same database the plugin registry reads, including the sharded "first shard's database" note.

## Worker code

- `engine/worker_registry.go`: call `recordCapabilitiesOn` beside `recordPluginsOn` (~line 146), **before** the worker's own INSERT — the order is load-bearing on MySQL exactly as the plugin write's comment at :139-145 explains. Extend that comment to name the capability write.
- `WorkerRegistration` gains `Capabilities []CapabilityRow`.
- `cmd/cleat-worker/capabilities_route.go`: new helper `servedCalls(store, factory, fetchEnabled bool) ([]engine.CapabilityRow, error)` built on `contract.BuildServed` (the registry and file ad already come from `loadedRegistry()`/`embeddedFileAd()`, both `sync.OnceValues`): `capabilities` ⇒ `served`; `disabled` ⇒ `disabled` with `by.name` as `disabled_by`; `unavailable` ⇒ **no row** (the row vocabulary is exactly served|disabled; "the tier does not claim it here" must read as `tier-lacks-capability` at the deploy check, which is what no-row already produces). The switch reader may stay constant-false — the only qualified registry row is a guarantee, not a call. State the unavailable decision in the PR body as a decision, not implicitly.
- `cmd/cleat-worker/main.go` registration (~line 2115): pass the rows on `WorkerRegistration`. `store` and `factory` are live by then and migrations have run (~:1940-2063), so no reordering is needed. The Worker is not built yet at that point — the helper takes the flag value, not the Worker.
- Worker struct (`setup.go`): carry the rows (`servedCapabilityRows []engine.CapabilityRow`) **and** `servedCallIDs` (the set of served `call.*` ids it implies — a `map[string]bool` or a sorted `[]string`; state which in your PR), computed once at startup, so the SIGHUP re-registration (`sighup_reload.go:145`, which rebuilds `WorkerRegistration`) carries them without recomputing. **Name both fields exactly as written here** — 3c consumes them.

## Tests — red-before each, on the parent commit

All three dialects via `engine/testutil` (`SetupFullSchema` applies the whole chain; `BootstrapScratchDB` fails on a configured-but-unreachable DSN rather than skipping, so a bad DSN is a failure, never a skip). Hygiene per the parent contract: never the dogfood box or any `ws1-*`/`ws-cleat-*`/`wt*`/`clew-*` container; ephemeral host ports (`-p 127.0.0.1::5432`, read the port back); a fresh database per run; unique names carrying your session suffix; remove every container you start with `docker rm -f -v`, on every exit path including a failed run, and say in the PR body what you created and that each is gone; `-p 1` when running more than one database-backed package in one invocation.

1. **Coexistence**: a `served` row and a `disabled` row for one id are both written and both read back.
2. **Insert-if-absent**: recording the same tuple twice changes no row, touches no timestamp, errors on nothing.
3. **A restarting worker cannot flip the outcome** (the upsert-on-id defect the design names): record `(id, served)`, then record `(id, disabled, <source>)`; the read still reports a `served` row.
4. The migration applies on all three dialects and is idempotent.
5. The registration write lands the rows beside the plugin rows, before the worker's own INSERT (assert the rows exist even when registration later fails on MySQL).

**Use a distinct `call.test_<suffix>` id per test** — the table's DELETE is revoked, so cleanup cannot remove its rows (the same reason `registered_plugins` is absent from the `Cleanup*TestData` lists) and a stale `served` row would make another test's `tier-lacks-capability` case pass for the wrong reason. Do **not** add the table to the cleanup lists (`TestCleanupTableListsAgree` requires identical membership and order across all three, and the revoked privilege refuses it anyway).

## PR rules (binding, from CLAUDE.md)

- `Refs #4946`, `Refs #4930` on their own lines.
- Red-before on the parent commit for each new test: name the test, show it red without your change, green with it, and say why that test and not an unrelated one. Mutate what you wrote (e.g. upsert on `capability_id` alone, or drop the `state` predicate) and name which test catches it and why.
- `no-changelog: <reason>` on a line of its own in the body — nothing here is operator-visible; admission is 3b's fragment.
- No new skip without a `scripts/skip-ledger.d/` line (none expected).
- Commits end with the trailers, contiguous and last. Public wording per CLAUDE.md rule 4. Time: a child of a 180-minute parent — plan to fit.

## Coupling

- **3b TIGHT** — it queries this table and consumes `CapabilitySource`/`CapabilityRow`/`CapabilityState`; serialised by its parent edge.
- **3c TIGHT** — it consumes `servedCalls`, `servedCallIDs` and `servedCapabilityRows` and edits the Worker struct beside you; serialised by its parent edge.
