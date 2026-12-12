# Contract: cleat-4946-slice-3a-pool-record — the pool capability record

**Parent:** cleat-4946-slice-3-admission

The base is `origin/develop` at the time of your rebase (slice 3's planning read it at `49e2e0a5`, with slices 1 and 2 merged). The PR targets `develop`.

## Scope

One new table per dialect, the engine-side record (write + read), and the worker's registration write. No deploy gate and no claim check here: the table is inert until 3b reads it. What you deliver is what 3b queries (`CapabilitySource`, the table) and what 3c consumes (`servedCalls`, the Worker fields).

## Files

- `migrations/{postgres,mysql,mssql}/` — one new up-only migration per dialect
- `engine/capability_record.go` (new), `engine/worker_registry.go` (the registration write only)
- `migration/the_shared_schema_surface_is_a_declared_list_test.go` — one entry
- `cmd/cleat-worker/main.go` (**two** sites: the registration call at ~:2115, where the rows are computed and passed to `WorkerRegistration`, and the `&Worker{}` literal at ~:2641, where they are assigned into the Worker so the SIGHUP re-registration carries them without recomputing — see Worker code), `cmd/cleat-worker/capabilities_route.go` (the `servedCalls` helper only), `cmd/cleat-worker/setup.go` (Worker struct fields only), `cmd/cleat-worker/sighup_reload.go` (the `WorkerRegistration` construction only — it must gain the new field; see Worker code)
- `engine/testutil/schema.go` — the `PostgresRLSTestRole` grant block only (`:810-819`): one explicit grant for the new table beside the two existing `admin.*` grants. `admin` has no blanket table grant (only `public` does, `:744`), so without it any RLS-backed test that reads the record fails with `permission denied for table …` — add it while the harness is open, so the failure is never debugged as a code defect.
- `scripts/skip-ledger.d/` — one fragment per new per-dialect test (see Skip ledger, below; every test you add that runs over `registeredBackends` needs one)
- tests under `engine/` and `cmd/cleat-worker/`
- **Not** `cmd/cleat-worker/server.go`, the pre-flight block in `setup.go`, the bound, `engine/store_lifecycle.go`, `engine/mysql_lifecycle.go`, `engine/mssql_lifecycle.go`, `engine/query_builder.go`, `engine/store_types.go` (3c's), `cmd/cleat/`, `.github/workflows/`, `deploy/`, `CHANGELOG.md`, `docs/design/`, `tiers.yaml`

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
- `recordCapabilitiesOn(ctx context.Context, q querier, d Dialect, rows []CapabilityRow) error` — **`querier` is the same unexported parameter type `recordPluginsOn` takes** (`engine/plugin_registry.go:68`; the interface is declared at `engine/tenant_secrets.go:457`). There is no `DBTX` in `engine` — do not invent one. The three dialect statements are **copied from `recordPluginsOn`'s three statements** (same file), with the table and columns changed: PostgreSQL `INSERT … ON CONFLICT DO NOTHING`; MySQL `INSERT … ON DUPLICATE KEY UPDATE capability_id = capability_id` — **not `INSERT IGNORE`**, which suppresses every error including truncation and NOT NULL violations, not only the duplicate-key one; SQL Server `MERGE … WITH (HOLDLOCK) … WHEN NOT MATCHED THEN INSERT` — **`WITH (HOLDLOCK)` is load-bearing**: without it two workers registering the same new id at the same moment both see NOT MATCHED and one dies on the primary key, a startup failure that reads like a flake. Insert-if-absent: an existing row is not touched (no `last_seen_at` update).
- `CapabilitySource` interface with one read method, e.g. `ServedCapabilities(ctx, ids []string) (map[string]CapabilityState, error)` — this exact signature is what 3b consumes; keep it narrow. A missing id reads as absent, never as an error.
- The `CapabilityRecord{DB, Dialect}` implementation and the table-name helper (unprefixed on MySQL), reading from the same database the plugin registry reads, including the sharded "first shard's database" note.

## Worker code

- `engine/worker_registry.go`: call `recordCapabilitiesOn` beside `recordPluginsOn` (~line 146), **before** the worker's own INSERT — the order is load-bearing on MySQL exactly as the plugin write's comment at :139-145 explains. Extend that comment to name the capability write.
- `WorkerRegistration` gains `Capabilities []CapabilityRow`. **Three construction sites exist, and all three are in scope for this decision:**
  - `cmd/cleat-worker/main.go:2115` — pass the rows (see below).
  - `cmd/cleat-worker/sighup_reload.go:142` — the SIGHUP re-registration rebuilds `WorkerRegistration`; it **must** be edited to carry the new field (`Capabilities: w.servedCapabilityRows` or equivalent — the rows live on the Worker, computed once at startup, so no recomputation).
  - `cmd/cleat-worker/worker_membership.go:338` (`registerInWorkerRegistry`, called from the membership tick at `:223`) — this one is **benign and may be left unpopulated**: rows are insert-if-absent and never deleted, so a re-registration without them loses nothing. Name it in the PR body and say which you did, so the omission is a decision rather than a gap; populate it if the Worker's rows are trivially in scope.
- `cmd/cleat-worker/capabilities_route.go`: new helper `servedCalls(store, factory, fetchEnabled bool) ([]engine.CapabilityRow, error)` built on `contract.BuildServed` (the registry and file ad already come from `loadedRegistry()`/`embeddedFileAd()`, both `sync.OnceValues`). **Filter to `call.*`**: iterate only entries whose id begins with `call.` — the tier file carries `guarantee.*` rows (`contract/capabilities.yaml:352`, `:357`, and one more), a guarantee is never a call a workflow can require, and unfiltered the helper writes guarantee rows into a table that is never deleted — worse, under the constant-false switch reader it records `guarantee.change-feed.cursor-expiry` as `disabled` even on a PostgreSQL worker where the feed is on. The mapping over those ids: `capabilities` ⇒ `served`; `disabled` ⇒ `disabled` with `by.name` as `disabled_by`; `unavailable` ⇒ **no row** (the row vocabulary is exactly served|disabled; "the tier does not claim it here" must read as `tier-lacks-capability` at the deploy check, which is what no-row already produces). The switch reader may stay constant-false — the only qualified registry row is a guarantee, not a call. State the unavailable decision in the PR body as a decision, not implicitly. With the filter, the Worker's `servedCallIDs` is exactly the set of these rows' ids (they are all `call.*` already).
- `cmd/cleat-worker/main.go` registration (~line 2115): compute the rows through `servedCalls` and pass them on `WorkerRegistration`. `store` and `factory` are live by then and migrations have run (~:1940-2063), so no reordering is needed. **The Worker is not built yet at that point** — the `&Worker{}` literal is ~500 lines later at `main.go:2641` — so the helper takes the flag value, not the Worker, and the computed rows are carried to the literal: assign them to a local and set the Worker's `servedCapabilityRows`/`servedCallIDs` from it in the literal at `:2641`. That is the second `main.go` site this contract names in Files.
- Worker struct (`setup.go`): carry the rows (`servedCapabilityRows []engine.CapabilityRow`) **and** `servedCallIDs` (the set of served `call.*` ids it implies — a `map[string]bool` or a sorted `[]string`; state which in your PR), computed once at startup, so the SIGHUP re-registration carries them without recomputing. **Name both fields exactly as written here** — 3c consumes them.

## Tests — red-before each

All three dialects via `engine/testutil` (`SetupFullSchema`, `engine/testutil/schema.go:77`, applies the whole chain) and via engine's own bootstrap helper (`BootstrapScratchDB` lives in **engine's test files** — `engine/schema_bootstrap_test.go` — not in `engine/testutil`; it fails on a configured-but-unreachable DSN rather than skipping, so a bad DSN is a failure, never a skip). Hygiene per the parent contract: never the dogfood box or any `ws1-*`/`ws-cleat-*`/`wt*`/`clew-*` container; ephemeral host ports (`-p 127.0.0.1::5432`, read the port back); a fresh database per run; unique names carrying your session suffix; remove every container you start with `docker rm -f -v`, on every exit path including a failed run, and say in the PR body what you created and that each is gone; `-p 1` when running more than one database-backed package in one invocation.

1. **Coexistence**: a `served` row and a `disabled` row for one id are both written and both read back.
2. **Insert-if-absent**: recording the same tuple twice changes no row, touches no timestamp, errors on nothing.
3. **A restarting worker cannot flip the outcome** (the upsert-on-id defect the design names): record `(id, served)`, then record `(id, disabled, <source>)`; the read still reports a `served` row.
4. The migration applies on all three dialects and is idempotent.
5. The registration write lands the rows beside the plugin rows, before the worker's own INSERT (assert the rows exist even when registration later fails on MySQL).

**Use a distinct `call.test_<suffix>` id per test** — the table's DELETE is revoked, so cleanup cannot remove its rows (the same reason `registered_plugins` is absent from the `Cleanup*TestData` lists) and a stale `served` row would make another test's `tier-lacks-capability` case pass for the wrong reason. Do **not** add the table to the cleanup lists (`TestCleanupTableListsAgree` requires identical membership and order across all three, and the revoked privilege refuses it anyway).

**Blast radius of the write itself (state it in the PR body):** your registration write populates `admin.registered_capabilities` in every test that starts a worker, including the existing e2e worker tests. A test that asserts an exact set of admin-schema rows may now see your table populated; where one does, fix the assertion's scope (name the tables it counts), never the write.

## Skip ledger — binding (not "none expected")

Every test in the list above runs over `registeredBackends` (`engine/store_backends_test.go:30`), and each backend's `Setup` calls `testutil.TestDB`, which **skips** an unconfigured dialect. In CI's `test-go/engine` job (PostgreSQL-only DSN) and in each `multi-db/*` job, every one of these per-dialect tests adds two skips its job's budget does not cover. `scripts/check-skip-budget.sh` is a ceiling whose budget is the SUM of its ledger lines, so an undeclared skip fails the job. The precedent is exactly your shape: `scripts/skip-ledger.d/test-the-plugin-check-release-counter-is-stored-fenced-and-cleared.tsv` carries three lines (`test-go/engine` 2, `multi-db/mysql` 2, `multi-db/mssql` 2) for the per-dialect test 3c is told to mirror.

**One fragment per new per-dialect test**, in its own file in `scripts/skip-ledger.d/` (the format and naming are in that directory's README), one line per job the test skips in, with the subtest regex and the same shape of "why" sentence as the precedent. Derive the job set from the ledger's own keys (`test-go/engine`, `multi-db/mysql`, `multi-db/mssql` are the three the precedent uses — read `scripts/check-skip-budget.sh` and `scripts/skip-ledger.d/README.md` rather than guessing; other keys exist and none of them runs `engine/`). Prove the counts by NAME, not by number: run the test with only `CLEAT_TEST_POSTGRES` set, then only `CLEAT_TEST_MYSQL`, then only `CLEAT_TEST_MSSQL`, and read the skip names — a count of a growing set is the census shape that drifts (CLAUDE.md *Is this result real?*).

## Red-before — binding

Red-before per test, showing it red without your change and green with it, and saying why that test and not an unrelated one. **Where a new test cannot compile against the parent commit — any test that names a new symbol (`registered_capabilities`, `CapabilityRow`, `recordCapabilitiesOn`, `CapabilitySource`, the Worker fields) — the named mutation *is* the red-before**: apply the mutation to the tree, watch the named test go red for the named reason, restore, and verify the restore by content. A compile failure (`[build failed]`) is not a falsification and must not be reported as one (CLAUDE.md *Ground rules*). Mutate what you wrote (e.g. upsert on `capability_id` alone, or drop the `state` predicate) and name which test catches it and why.

## PR rules (binding, from CLAUDE.md)

- `Refs #4946`, `Refs #4930` on their own lines.
- `no-changelog: <reason>` on a line of its own in the body — nothing here is operator-visible; admission is 3b's fragment.
- **Skip-ledger fragments as the section above requires** — one per new per-dialect test; say in the PR body that the skip names were read, not counted, and that no remaining skip is dialect-gated beyond what the fragments declare.
- Commits end with the trailers, contiguous and last. Public wording per CLAUDE.md rule 4. Time: a child of a 180-minute parent — plan to fit.

## Coupling

- **3b TIGHT** — it queries this table and consumes `CapabilitySource`/`CapabilityRow`/`CapabilityState`; serialised by its parent edge.
- **3c TIGHT** — it consumes `servedCalls`, `servedCallIDs` and `servedCapabilityRows` and edits the Worker struct beside you; serialised by its parent edge.
