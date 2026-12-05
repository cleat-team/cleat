cleat#4518 S3: the `kvstore` dedup table (three dialects), the `kvstore` writes (`put`, `delete`), the tenant quota, the per-tenant write rate and the dedup sweep

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `plugins/kvstore/migrations.go` (a new plugin migration Version 4, three dialects), `plugins/kvstore/queries.go` (the write, token, quota and sweep statements), `plugins/kvstore/host_functions.go` (the `put` and `delete` registrations and functions), `plugins/kvstore/background.go` (new: the dedup sweep), new tests in `plugins/kvstore/`, `engine/every_tenant_id_plugin_table_declares_its_scope_test.go`, `engine/every_registered_plugin_table_matches_the_live_schema_test.go`, `plugin/no_two_plugins_declare_the_same_table_test.go` (the guards the new table makes red, if they enumerate), `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt` (two lines), `scripts/skip-ledger.d/` fragments and one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat-4518 S2 (the tenant helper and the `kvstore` reads) has merged: if that is not on your base, stop and say so: the task was started too early.** **This slice writes through the helper S2 creates and edits the `host_functions.go` S2 creates: if that helper is not on your base, that is the same stop condition.**

**No CORE migration is taken by this task.** The dedup table is a PLUGIN migration (`plugin.Migration{Version: N}` inside `plugins/kvstore/migrations.go`), and each plugin's versions are its own; `migrations/postgres/`, `migrations/mysql/` and `migrations/mssql/` are NOT touched. **READ `plugins/kvstore/migrations.go` at your head and take the next free Version** (1–3 exist today; if S2 added one, take the one after it). This is the reason this task can run beside a core-migration task.

## The design and the owner's answers (binding)

**`docs/design/workflow-callable-storage.md` (merged, cleat#4762; READ section 5 IN FULL — 5.2 through 5.8 — plus rows 7, 7a, 7b, 7c, 8, 8a, 11, 13, 14, 14a and 17, and section 11's S3 row).** **The owner answered the table on 2026-12-04:** row 5 the encoded cap is **32 KiB** (it bounds a `put` REQUEST too, measured after marshalling); 5c keys at most **255 UTF-8 bytes**, refused before any statement; 8a dedup rows kept **30 days**, swept by the plugin's own background job; 11 **100,000 keys and 256 MiB per tenant**, checked on `put` (and on `append` in S4); 13 **50 writes/s per tenant** on the storage functions; 14 no separate audit row in v1; 14a stored values are NOT sealed in v1 (say the contrast in the changelog/doc sentence you write).

## What exists today (READ at your head; say in the PR what differs)

- `plugins/kvstore/`: `plugin.go` (Name `kvstore`, Version `0.1.0`), `migrations.go` (Version 1 creates `kv_store (tenant_id, key, value JSONB, version INTEGER, created_at, updated_at, PRIMARY KEY (tenant_id, key))` across three dialects — the three blocks are the type/collation precedent for your new table; Version 3 adds a MySQL `JSON_VALID` check), `queries.go` (the store and its HTTP-facing statements), `routes.go` (the HTTP API), and, once S2 has merged, `host_functions.go` (the private tenant helper and `get`/`list`).
- **The dedup model to copy:** `plugins/auditlog/host_functions.go` — `recordEventStepID` (about :322-333) derives a namespaced hash of `(tenant, WorkflowID, RunID, Step)` and dedups on it INSIDE its append transaction; the step is `guestStepAt(step)` so an operator audit row inserted before a re-executed write does not shift it (cleat#4535). READ it before writing yours; your token uses its OWN namespace string and includes the function name, so `put` and `delete` on one step never share a token and no token can collide with an audit row id.
- **The transaction seam:** `plugin.PluginDB.Begin` (`plugin/plugin.go:142`), used by `eventstore`'s append and by `auditlog`. **One transaction for the token insert, the write and the token update** is the property the whole slice rests on (design 5.4).
- **The background-job seam:** `plugin.HasBackground` (`plugin/plugin.go:693`) is started by `cmd/cleat-worker/main.go:2018`; `plugins/eventstore/background.go` is the model — an interval as a `var` (so a test can drive a real tick), `Run(ctx context.Context) error`, a sweep with `AcrossAllTenants`, and a clean return on `ctx.Done()`. **No `cmd/cleat-worker` change is needed**; implementing `Run` is the whole wiring. If you find that is not true at your head, that is a finding — stop at plan review.
- **The duplicate-key classifiers to copy:** private per-plugin switches exist at `plugins/ratelimiter/middleware.go:298` and `plugins/tenantquota/middleware.go:280`; the engine's are not importable by a plugin (`engine/mysql_store.go:24`, `engine/mssql_errors.go:101`). Your private copy must match PostgreSQL `23505`, MySQL `1062`, SQL Server `2627` **and `2601`** (design 5.4). A classifier that nothing calls answers "does this handle X?" with yes; the concurrent-duplicate test must reach it.
- The census S1 added: `cmd/cleat-worker/a_python_plugin_wrapper_names_a_plugin_and_function_the_worker_registers_test.go` plus `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt` (a shrink-only list, one `plugin/function` per line).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4518` on a line of its own, whose body says "Closes nothing."** (The umbrella issue closes when the series' docs slice lands.) **Estimate the total in the plan.** This slice is large: over 170 minutes, stop at plan review and say what you would cut in the order given at the end.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to build, in this order (commit and PUSH after each item):**
1. **The dedup table as plugin migration Version N (design 5.4, row 8a).** `(tenant_id, token)` PRIMARY KEY, `result` JSON NULL, `created_at` — three dialects in the same file, the three blocks mirroring Version 1's type and collation choices. It carries `tenant_id`, so read and satisfy `engine/every_tenant_id_plugin_table_declares_its_scope_test.go`, `engine/every_registered_plugin_table_matches_the_live_schema_test.go` and `plugin/no_two_plugins_declare_the_same_table_test.go` (any of them that enumerates goes in the same commit). The table is not user-visible and adds no HTTP route.
2. **The token.** A private function in the plugin: a namespaced hash of `(tenant, function name, WorkflowID, RunID, guestStepAt(Step))`. **Empty `RunID` means NO dedup** (row 7a): the write proceeds unguarded, the behaviour is documented in the function's doc comment, and a test pins it (a harness building `CallContext` itself leaves it empty; refusing would fail every writing harness test).
3. **`put`.** `RegisterTyped` `FuncOptions{Name: "put"}` and **NOT `Idempotent`** (design 5.2 — a re-run bumps the version twice; a replay must never re-issue a write). Input: key, value, and an optional `expected_version` for the conditional form. Refuse a key over 255 UTF-8 bytes and a REQUEST whose encoded size exceeds 32 KiB, both BEFORE any statement (rows 5, 5c). Then, in ONE transaction: insert the token first with a NULL result; perform the write; update the token row with the result (`{"version": N}`); commit. **A non-writing outcome (a `conflict`) rolls the whole transaction back, token included** (row 7c) — and with the token first a duplicate cannot reach a false conflict (design 5.4's worked example). A duplicate-key error on the token insert is classified per dialect including `2601`, the transaction is rolled back, and the STORED result is read in a fresh statement and returned unchanged.
4. **`delete`.** The same shape: token first, delete, token updated with `{"deleted": true}`; `deleted: false` for a missing key, which writes nothing and stores NO token (row 7c), so a re-run after a crash may legitimately answer `deleted: true`. A duplicate returns the stored result.
5. **The quota (row 11), checked on `put` before the write.** At most **100,000 keys and 256 MiB** per tenant, counted per tenant over the live `kv_store` rows. State in the plan WHICH byte measure you count (the value's encoded bytes only, or value plus key) and why it is the one a reader expects; derive the count in one statement per dialect, not by reading every row into Go. Over quota is an ERROR, writes nothing and stores no token. **`delete` never grows the quota and is not checked.** The HTTP `PUT /kv/{key}` path is unchanged and NOT quota-checked — say so in "Not done".
6. **The write rate (row 13), 50 writes/s per tenant.** Choose the mechanism in the plan and state its honest scope: an in-process limiter is PER WORKER and a cluster-wide bound needs shared state — say which you built and mark the other UNMEASURED, with row 13's own sentence (“no limit in v1 is acceptable only with that residual written down”) quoted if you cut it. A refused write is an ERROR and writes nothing; the test must show the write after the limit in one second is refused and the ones inside it are not.
7. **The sweep (row 8a).** `plugins/kvstore/background.go` implements `Run(ctx)` in eventstore's shape (interval a `var`, a real tick in the test), deleting dedup rows older than **30 days**. Test: a 31-day-old row is gone and a 29-day-old row is kept; two sweeps racing on one tenant are safe (one deletes, neither errors). The sweep must not delete a token whose write is in flight — if your design cannot show that with a test, say so as UNMEASURED and say what would.
8. **The crash and concurrency tests (design 5.8, items 1–5 for `kvstore` only), each falsified by a named mutant run with `-run` naming only that test and a short `-timeout`:**
   (i) a re-execution after the transaction committed returns the stored result — one version bump, no false conflict (mutant: skip the token lookup);
   (ii) a fault INSIDE the transaction between the token insert and the write leaves nothing committed and the re-run writes once (mutant: split the transaction — this test goes red while (i) stays green);
   (iii) empty `RunID`: no dedup (mutant: dedup on empty `RunID`, two harness calls collapse into one);
   (iv) concurrent duplicate: N executions of one step racing on one write — for an unconditional `put`, a conditional `put` and a `delete` — **several rounds** (design 5.8's measured argument: six rounds of eight caught a comparable race ten times in ten), expecting one write and N identical results; mutants: return the duplicate-key error as a plain failure; remove `2601` from the classifier; move the token insert AFTER the write (the conditional `put` and the `delete` then answer a false conflict / false `deleted: false`);
   (v) an operator audit row recorded before the re-executed write still hits the stored token (mutant: use the recorded step instead of `guestStepAt`).
   **How a fault is placed between a plugin function's commit and the history record is UNMEASURED** (design section 12): say what you did and what remains unmeasured rather than claiming the crash window is closed.
9. **Dialects and isolation (rows 9, 10).** PostgreSQL locally (ONE container, ephemeral port, `docker rm -f -v`, the PR says what you created and that it is gone); MySQL and SQL Server through the PR's CI (DSN-gated). **One cross-tenant known-positive per dialect FOR A WRITE:** tenant B's `put` and `delete` neither change nor delete tenant A's row, and B's token is not read as A's. **Before pushing any dialect-gated test run it once per dialect with ONLY that dialect's DSN set, read the skip names, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit**; run `scripts/check-skips.sh` and the pinned lint before the first push.
10. **THE CENSUS COUPLING.** Registering `put` and `delete` makes two registered pairs with no Python wrapper: **add `kvstore/put` and `kvstore/delete` to `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt` in the same commit** (S5 deletes these lines when the wrappers land) and quote the census test going green. A pair you register and forget to baseline is a red tree.
11. **A changelog fragment** (user-visible: writes, quota, rate, retention) and the doc sentence on 14a (stored values are plaintext while history seals). The PR body says which dialects you ran and that the other two are UNMEASURED by you until CI is green.

**What this slice does NOT add:** `eventstore` (S4), SDK wrappers (S5), the docs slice (S6), any core migration, the HTTP routes and their behaviour, a `kvstore` TTL (row 12), sealing (row 14a). Say so under "Not done".

**Time, and what may be cut.** The implementation phase has a hard limit of 180 minutes; if at ~170 minutes the plan is not through item 8, stop at plan review and cut in THIS order: (6) the write rate — row 13 licenses "no limit in v1" only with the residual written down, so it goes first and goes in "Not done" with that sentence; then (7)'s concurrent-sweep test; then (5) the quota (UNMEASURED, named); then (8) items (ii) and (v). **Never cut:** the token-first order and the one-transaction atomicity, the duplicate classifier including `2601`, the empty-`RunID` pin, the cross-tenant write known-positive, or the census baseline lines — each is the reason the slice exists.

## Acceptance

- What the task below asks for is built, or the PR says which part is not, and why.
- Tests that fail without the change and pass with it. Show that they fail: revert the fix, or disable
  the new arm, and name the test that went red and why (a red for an unrelated reason proves nothing).
- The Go modules you touched build, vet and test; for `dashboard/`, its tests and build pass.
- The PR body says what you ran, with each command and its summary line, and labels each claim
  measured, derived or read from the code.
- **Nothing here is promoted or deployed.** Live checks are operator steps after a promotion; list them.

CONTRACT.md is binding and wins where this file and it disagree.

- **Changelog:** a change users or operators can see adds one fragment, `changelog.d/<task id>.md`, as `changelog.d/README.md` says. Never edit `CHANGELOG.md`: it changes only at a release.

## Every task

- **No task changes the settings of `cleat-team/clew`**, **and no task touches
  `cleat-team/clew-public-feedback`** at all.
- **The session's PAT can't push `.github/workflows/`.**
- **clew-service stores no sensitive content.** Don't add a stored field that holds content.
- **No node waits on a deploy or an agent release.** Live checks are operator steps after promotion,
  listed in the PR.
- Fetch git refs without `--depth` (#547).
- **This machine is shared.**
  - Never run `go clean -cache` or `-modcache` or any prune.
  - Never delete outside your worktree and your own temp directories.
  - Never stop or remove containers or VMs you didn't create.
  - **Never connect to `ws-cleat-*` containers** (cleat's own test databases).
  - **Don't run `deploy/staging.sh`.** If the change needs a staging proof, say what it is under
    "Operator steps" in the PR.
  - **Before heavy work** (a full build, a test run, starting containers), check that
    `/Users/Shared/localssd/rcownie/DISK-LOW` does not exist. An hourly job writes it below 30 GB free.
    If it exists, don't start the work: stop, and say in your result that the machine is low on disk.
  - Containers you start for tests publish to ephemeral host ports (`-p 127.0.0.1::5432`, or
    testcontainers' random ports), never a fixed one, and you remove them when you finish.
  - **Start at most one database container at a time, PostgreSQL only** (the disk and the Docker VM are shared).
  - **Remove every container you create with `docker rm -f -v`** (the `-v` removes its anonymous volumes,
    which otherwise stay behind and fill the disk), also after a failed run, and say in your PR body what you
    created (names, images) and that each is gone.
