# Contract: cleat-4946-slice-3c-claim-backstop — the claim-time release and its bound

**Parent:** cleat-4946-slice-3-admission

The base is `origin/develop` at your rebase, containing 3a (the pool record, `servedCalls`, the Worker's `servedCallIDs`/`servedCapabilityRows`) and 3b (`requiredCallIDsFor`, `engine/RequiredCallIDs`, `engine/capability_admission.go`). The PR targets `develop`.

## Scope

The claim-time backstop and its bound (design §9.9 item 3): the capability counter as its own column, the pre-flight check, the release, the bound, the per-module required-set cache, and the extended AST guard. This is the half that makes 3b's admission pass advisory rather than a claim — say so in the changelog.

## Files

- `migrations/{postgres,mysql,mssql}/` — one new migration per dialect (the counter column)
- `engine/capability_check_release_counter.go` (new) and its `mysql_`-prefixed file; `engine/store_types.go`; `engine/store_lifecycle.go`; `engine/mysql_lifecycle.go`; `engine/mssql_lifecycle.go`; `engine/query_builder.go` (`scanWorkflowInstanceExtra`)
- `engine/db_methods_test.go`, `engine/mysql_store_mock_test.go`, `engine/mssql_store_mock_test.go` (positional mock claim rows — one more value each); `engine/mysql_tenant_predicate_test.go`, `engine/mssql_tenant_predicate_test.go` — **new allowlist entries, not moved digests** (see the counter section)
- `cmd/cleat-worker/capability_check_bound.go` (new), `cmd/cleat-worker/setup.go` (the pre-flight block + the `wasmBlob` cache field + `releaseForAnotherWorker`'s second branch), `cmd/cleat-worker/config.go` (the `--unservable-release-backoff` help text only), `cmd/cleat-worker/a_worker_that_cannot_serve_a_run_releases_it_test.go` (the extended guard)
- tests under `engine/` and `cmd/cleat-worker/`, including the two counter-guard mirrors named below
- **Not** `cmd/cleat-worker/server.go` / the admission gate (3b's), the registration write (3a's), `cmd/cleat/`, `.github/workflows/`, `deploy/`, `CHANGELOG.md`, `docs/design/`, `tiers.yaml`. (`docs/how-to/deploy-workflows.md` is 3b's; touch it only if the bound needs a sentence, and say so.)

## Migrations — binding

- Next free per dialect at your rebase (3a and 3b each took one before you — re-check; on a collision at the merge queue, renumber, do not merge around it).
- `capability_check_releases BIGINT NOT NULL DEFAULT 0` on **`workflow_leases`** on PostgreSQL and **`workflow_instances`** on MySQL and SQL Server — the same placement the plugin counter has (PG 027 / MySQL 025 / MSSQL 042), because the fence lives in a different table per dialect. Named DEFAULT constraint on MSSQL, guarded procedure on MySQL — copy the plugin-check migrations' shapes exactly (they are the immediately preceding numbered migrations).

## The counter — the highest-risk part of the whole slice

- `engine/store_types.go`: `CapabilityCheckReleases *int64` with tag `json:"-"`, beside `PluginCheckReleases` (~:630). It **must** be `json:"-"` and **must stay out of the read projections** (`GetWorkflowByID`, `ListWorkflows`) — the existing guards (`list_workflows_returns_every_field_test.go:147-151` skips `json:"-"` fields, and the plugin-counter placement test) assert the shape; extend their reasoning, not their shape.
- Projections — **append the new column last at every site**: `engine/store_lifecycle.go:349` (`ClaimWorkflows`) and `:678` (`ClaimStickyWorkflows`); `engine/mysql_lifecycle.go:244` and `:569`; `engine/mssql_lifecycle.go:381/402/409` and `:798/837/860` (DECLARE + OUTPUT + SELECT, twice).
- Scans: `engine/store_lifecycle.go:2429-2460` (`scanClaimedWorkflows`) and inline `:686-717`; `engine/query_builder.go:349-379` (`scanWorkflowInstanceExtra`); `engine/mssql_lifecycle.go:432-466` and `:868-902`. All positional — order is load-bearing, and a projection/scan mismatch by one position swaps the two counters **with no error**.
- `engine/capability_check_release_counter.go`: `MaxConsecutiveCapabilityCheckReleases int64 = 60` with the `(1-f)^N` caveat re-stated in the comment (the plugin bound's number is derived for its backoff, not copied silently); `ErrCapabilityCheckCounterUnsupported`; the `CapabilityCheckReleaser` interface (`ReleaseForCapabilityCheck`, `ClearCapabilityCheckReleases`); four store implementations **including `ShardedStore`**. **Each dialect's UPDATE is its own complete SQL literal in its own function** — the tenant-predicate guards are source-text scans keyed on the enclosing function (`plugin_check_release_counter.go:46-50`), and the MySQL one cannot see SQL built by concatenation. MySQL's implementation goes in a `mysql_`-prefixed file for the same reason.
- **Tenant-predicate allowlists are NEW entries, not moved digests.** Both allowlists are keyed `<file>:<enclosing func>#<digest>` (`engine/mssql_tenant_predicate_test.go:220-229` shows the two `plugin_check_release_counter.go` entries), so the capability counter's two statements per dialect need **two new entries each, with a reason** — the precedent's (`scopedByCaller`). A moved digest entry would not exist to fail.
- **`--unservable-release-backoff`'s help text** (`cmd/cleat-worker/config.go:511-522`) says the release loop is "for a bounded number of consecutive `plugin_check` releases"; after this slice it also governs bounded `capability_check` releases, which use the same backoff through `releaseForAnotherWorker`. Update that one sentence and name `config.go` in the PR's file list.

## Worker code

- `cmd/cleat-worker/capability_check_bound.go` (new), the twin of `plugin_check_bound.go`: `opCapabilityCheck = "capability_check"`; `capabilityCheckExhausted(*int64) bool` (nil never fails); the exhausted message (`capability_check_releases_exhausted: …`, `error_op = "capability_check"`, `ErrPermanent`, no new `error_code`); `failRunForCapabilityCheckExhausted` (failed **without defers**, log at ERROR, notify, metrics — the `pluginCheckExhausted` shape); `releaseCountingCapabilityCheck`; `noteUncountedCapabilityCheckRelease`; `clearCapabilityCheckReleases`.
- `setup.go` `releaseForAnotherWorker` (~:9825): a second `if op == opCapabilityCheck` branch calling `releaseCountingCapabilityCheck`.
- `setup.go` pre-flight (~:4623-4668): the third check, placed **after** the plugin-counter reset (~:4663-4668) so that reset stays unconditional with respect to it:
  - derive the run's required `call.*` ids from `wasmBytes` (in scope at ~:4509) through **3b's `requiredCallIDsFor`**, cached per blob (below); a non-empty `unmeasuredReason` ⇒ **skip the check entirely** (design §9.10 — the claim path re-derives the same unknown set, so the same reason applies; this covers a component, a truncated file, and the ABI-newer reason alike);
  - a miss against **`w.servedCallIDs`** (3a's field — this worker's own served set, not the pool record, not the registry) ⇒ bound reached ? `failRunForCapabilityCheckExhausted` : `releaseForAnotherWorker(wf, reason, "capability_check")`;
  - pass or nothing required ⇒ clear the counter, skipping the write when the count already read 0 (the plugin reset's shape).
  - A component run is exempt until slice 5: admitted and run as today. It falls out of the unmeasured skip, but assert it explicitly in a test.
- Per-module cache: a `caps` field on `wasmBlob` (`setup.go` ~:56), filled once per distinct bytes through a method so eviction rides the bytes' eviction — **not** a second map with its own lifecycle. **Synchronization is not optional: `wasmBlob` is shared by content across entries** (`setup.go:75-86` — "N tenants … are N entries over ONE blob") and the claim path runs on many goroutines at once, so the field is read and written **under `wasmLRUCache.mu`** — the same mutex the neighbouring `get`/`internLocked` take, and the reason a blob is shared at all — or behind a `sync.Once` on the blob if that reads better; state which. **No check-then-set on the field outside that mutex.** The claim site reaches the cached value by the same `tenant/defName:version` key `loadWASM` builds (`setup.go:9194`, with `w.cacheTenantFor(wf.TenantID)` at `:4509`), so it cannot read a blob the cache interned under a different key. Run the affected `cmd/cleat-worker` tests with `-race` at least once and say so in the PR body. Justification for the cache at all: MEASURED 2026-12-12, `wasm.StrictImportList` over four real fixtures (2 KB–19 MB), 108–790 ns per parse — cost is not the reason; "compute once per loaded module" is the design's words. Report your own end-to-end measurement through `requiredCallIDsFor` in the PR body (the exploration's figure is UNMEASURED for the metadata-bearing path) and the cache decision it supports.
- **Extend `TestNeitherPreflightCheckTerminatesTheRun`** (`a_worker_that_cannot_serve_a_run_releases_it_test.go:204-383`): widen the guard's op vocabulary to recognise `capability_check`, require its uses to be `releaseForAnotherWorker` in `setup.go` or the bounded terminal write, and require `failRunForCapabilityCheckExhausted` to be called exactly once, gated by `capabilityCheckExhausted` — the same assertions the plugin_check case makes. Without this the new release-and-fail path is outside the only guard that asserts a pre-flight release does not terminate a run (the "condition that never decides anything" shape). Say so explicitly in the PR body.

## Tests — red-before each

Store tests per dialect via `engine/testutil`; the bound tests are unit tests over the bound file. Hygiene as in 3a's and 3b's contracts (no dogfood box, no `ws*`/`wt*`/`clew-*` containers, ephemeral ports, fresh database per run, unique ids, `-p 1`, remove everything you start on every exit path).

1. A miss releases the run: `capability_check_releases` incremented in the same UPDATE as the release, the fence honoured, `ErrFenceLost` on a stale generation.
2. The bound: N consecutive capability releases, then a claim fails the run with the named error, `failed`, not dead-lettered, no defers run.
3. A passing claim clears a non-zero count and writes nothing when the count already read 0.
4. A release for any other reason (version_check, plugin_check, limits) neither adds to the count nor resets it.
5. A component run is admitted and runs — no check, no release.
6. An unparseable import section is admitted (unknown required set ⇒ skip).
7. **The two counters are independent** — the known-positive for the column-swap hazard: set `plugin_check_releases = 3` and `capability_check_releases = 7` on one row, claim through each dialect's claim path, and assert each field carries its own value. Both are int64 and adjacent; a test that sets only one of them cannot catch a positional swap. Red-before: append the new column to one projection but not its scan (or swap a scan order) and this test must go red.
8. The parse runs once per distinct module bytes (a counter or a spy over `requiredCallIDsFor`), and the measured end-to-end cost is in the PR body.
9. **The `ShardedStore` mirror** of `engine/a_sharded_store_routes_the_plugin_check_release_counter_to_the_owning_shard_test.go`: `ReleaseForCapabilityCheck`/`ClearCapabilityCheckReleases` route to the owning shard. A wrong-shard release would silently not count and the bound would never fire — the "mechanism exists and is wired to nothing" failure (CLAUDE.md §5), and `ShardedStore` is one of the four named implementations, so leaving it untested ships it unguarded.
10. **The fenced-and-cleared mirror** of `engine/the_plugin_check_release_counter_is_stored_fenced_and_cleared_test.go` for the capability counter, including the subtest **parity** that pins the copied release SQL — the four copied literals the contract mandates — to release a row identically to `ReleaseWorkflow`. Test 1 covers the fence and the same-UPDATE increment; it does not pin the literals against the precedent, and this is the drift guard for the copy.

## Red-before — binding

Red-before per test, with the mutation named per guard. For the AST guard: remove the `capability_check` recognition and name the test that goes red. For tests 9 and 10: route a release to the wrong shard, and mutate one of the four copied literals, respectively. **Where a new test cannot compile against the parent commit — any test naming a new symbol (`CapabilityCheckReleases`, `ReleaseForCapabilityCheck`, `capability_check_releases`, the bound file's functions) — the named mutation *is* the red-before**: apply the mutation, watch the named test go red for the named reason, restore, verify the restore by content. A compile failure (`[build failed]`) is not a falsification and must not be reported as one (CLAUDE.md *Ground rules*).

## PR rules (binding)

- `Refs #4946`, `Refs #4930` on their own lines.
- One changelog fragment (`changelog.d/4946-capability-claim-backstop.md`): the bound is operator-visible — a run now ends `failed` with `capability_check_releases_exhausted` after ~60 consecutive capability releases, and a met deploy check is now advisory (the claim check decides). TASK's "one fragment" resolves to one per merged PR; each of the three children is its own PR.
- Red-before per test, per the section above.
- No new skip without a skip-ledger line (none expected). Commits end with the trailers, contiguous and last. Public wording. Time: a child of a 180-minute parent — plan to fit.

## Coupling

- **3a TIGHT** — `servedCallIDs`, `servedCapabilityRows`, the Worker struct; serialised by its parent edge.
- **3b TIGHT** — `requiredCallIDsFor`; serialised by its parent edge.
