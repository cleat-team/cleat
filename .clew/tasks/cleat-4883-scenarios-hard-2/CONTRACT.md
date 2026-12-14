# Contract: cleat-4883-scenarios-hard

**Parent:** cleat-4883-contract-suite

Add scenarios 5, 6 and 7 of #4883 — the three that need extensions beyond a single worker — finish
`README.md`, add the MySQL ledger fragment, and carry `Closes #4883`. Creates only NEW files in
`tests/contractsuite/` plus the final `README.md` edit.

## Package rules (from the harness contract; they bind this child)

- **No `t.Parallel` anywhere in the package, ever** — scenario 5's exactly-once count, scenario
  7's two-tenant state and scenario 6's redeploy depend on ordering; the other two children
  repeat this rule and none of the four may break it.
- **One scratch database per dialect per process**, shared by every child's tests; on MySQL the
  whole suite shares the default tenant's one database, so use per-run definition names and run
  sequentially.
- **Every package-level identifier this child introduces — helpers, types, vars — carries the
  prefix `hard`** (the mandated test names are excluded; each is a unique sentence name).
- Only `skipDialect` may call `t.Skip`; the dialect identifiers are pinned to `postgres`, `mysql`,
  `mssql`.

## Fixtures

- `testdata/contractcrash` — entry `Run`: recorder call `A`; `SetQueryState("phase","sleeping")`;
  `DurableSleepMs(10000)`; recorder call `B`; return.
- `testdata/contractv1` and `testdata/contractv2` — entry `Wait`:
  `SetQueryState("phase","waiting")`; `AwaitSignals([]string{"go"}, 90*time.Second)` (pinned —
  the same value `contractsignal` uses); return `{"version":1}` / `{"version":2}`.

**Scenario 6's build/deploy recipe, pinned exactly.** `cleat build` stamps version 1 by default
(`cmd/cleat/main.go:151`) into the wasm's metadata, and the deploy handler refuses a requested
version that differs from the stamp — 400, "rebuild it with --version 2"
(`cmd/cleat-worker/server.go:3614-3619`). So: contractv1 is built with
`buildGuest(t, "testdata/contractv1", 1)` and contractv2 is built with
`buildGuest(t, "testdata/contractv2", 2)` — **stamped 2 at build time**, which is why the harness
contract's `buildGuest` carries the version parameter. Then BOTH versions deploy under **one**
definition name (v1 first, then v2), with the version request matching the stamp: `deploy(t, <one
name>, v2wasm, "2")`. The deploy is a **new** version-2 row — `engine/workflow_def_replacement.go`
refuses only a **same-version** byte replacement, so a version-2 deploy beside an open v1 run is
allowed — which is the scenario's premise. (Leaving `version` out would also work — the stamp
supplies 2 — but the contract pins the matching-request form; do not substitute without editing
this contract's claim in the PR.)

## Harness extension — new file `worker_lifecycle_test.go` (NOT `harness_test.go`)

Nothing here edits the harness child's files. The second worker start reuses `startWorker` —
which serves the **same** per-dialect database on every call (the harness contract's stated
identity), so worker B serves worker A's runs; the kill uses `workerProc.kill()`; anything beyond
that lives in this child's files.

Tenant provisioning — new file `tenant_provision_test.go`: hard-prefixed helpers wrapping the
worker's offline commands against `ownerDSN(t, d)` — `--create-org <name>` (parse `Org ID:`,
`cmd/cleat-worker/main.go:795`), `--create-tenant <name> --org <uuid>` (parse `Tenant ID:`,
`main.go:918`), then the harness `mintKey(t, d, tenantUUID)`. No SQL anywhere — that is the
entire point of these flags (cleat#1114: a harness INSERTing tenants puts raw SQL underneath the
isolation assertions).

## Scenarios (one top-level test each, `t.Run(dialect)` over the harness dialect table)

- `a_a_worker_killed_mid_run_completes_exactly_once_elsewhere_test.go` /
  `TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere` (scenario 5): worker A with
  `workerOpts{residentMaxRuns: 0}` and the recorder; deploy `contractcrash`; start; wait for query
  `phase`=`sleeping` (durable before the kill); `workerProc.kill()` (SIGKILL); start worker B on
  the same database (a second `startWorker(t, d, …)` call — the same serve DSN, per the harness
  contract's database identity); the run reaches terminal `done`; recorder counts `A`=1 and `B`=1
  — exactly once. This tests the parked reclaim path; the held-reclaim fast path goes in the
  not-covered list.

  **The wait is real, and it is pinned so nobody "fixes" it or budgets around it blind.** With
  residency off the run is reclaimed at the derived window — about **47s** at the default
  `--heartbeat` (`cmd/cleat-worker/config.go:87-88`), the 30s tolerated-stall margin dominating —
  plus the remainder of the 10s durable sleep, so expect roughly **50-60s wall per dialect** for
  this test. `--reclaim-timeout` cannot shorten it: the flag is REFUSED below the derived floor
  for the current `--heartbeat` (`config.go:88`), so do not set it hoping to speed the test up.
  Include this wait when re-deriving the CI `-timeout`.
- `a_a_redeploy_of_a_new_version_while_a_run_is_in_flight_test.go` /
  `TestARedeployOfANewVersionWhileARunIsInFlight` (scenario 6): start `contractv1` (built stamped
  1, deployed under one definition name); wait for query `phase`=`waiting`; deploy `contractv2`
  (built stamped 2) as version 2 under the SAME name; signal `go`; the in-flight run finishes with
  `def_version` 1 and result `{"version":1}`; a new start runs version 2 and returns
  `{"version":2}`.
- `a_a_read_of_another_tenants_run_is_refused_test.go` / `TestAReadOfAnotherTenantsRunIsRefused`
  (scenario 7): provision two tenants via the CLI helpers; **two clients** —
  `newClient(baseURL, mintKey(t, d, tenantA))` and `newClient(baseURL, mintKey(t, d, tenantB))`.
  The tenant is resolved from the bearer key (`cmd/cleat-worker/server.go:1111-1135`), so key
  selection is tenant selection; `startOpts` carries no tenant field and needs none. Deploy a
  definition and start a run under tenant A's client; tenant B's GET of A's run is 404; B's start
  of A's definition is 404; B's list (GET `/api/workflows`) does not contain A's run. The MySQL
  subtest calls `skipDialect` with the named reason (MySQL is single-tenant by decision,
  `auth/tenant_store.go`) — never a bare skip.

## Ledger + README

- `scripts/skip-ledger.d/test-a-read-of-another-tenants-run-is-refused.tsv` — hyphenated at the
  camel-case word boundaries, the form all 576 files in the directory and the README's own worked
  example (`test-a-promise-is-settled-by-any-holder-of-its-id.tsv`) use; the README's sentence
  ("lowercased, non-alphanumerics as hyphens") reads either way, and the hyphenated convention is
  what makes two streams declaring the same test collide on one filename. Line:
  `multi-db/contract\t1\t^TestAReadOfAnotherTenantsRunIsRefused/mysql$\t<why>`.
  `scripts/check-skip-budget.sh multi-db/contract <report>` must pass with this fragment. **This
  is a NEW file of this child's own; it coexists with the harness's `multi-db-contract.tsv`
  zero-skip `__UNATTRIBUTED__` line** (specific lines claim skips first, and the
  `__UNATTRIBUTED__` line counts only what no specific line claimed) — **do NOT edit or delete
  the harness's fragment; if the two are ever inconsistent, that is a bug to report, not a file
  to overwrite.**
- `README.md` final version: the ten scenarios and what each asserts; the dialect table; the MySQL
  shared per-tenant-database limitation (sequential execution, per-run definition names, no
  `t.Parallel` anywhere in the suite); **the start arm is the document's documented exception** —
  a literal `/api/workflows/<name>/start` exists only for a definition whose stored entry point
  schemas are non-empty, and the HTTP deploy route (`POST /api/definitions`) stores none, so no
  definition this suite deploys ever has one; the suite's route guard asserts the static surface
  and the absence, not the literal; the held-reclaim path not covered; the
  generated-client deviation; the capability-tag/conformance-report link deferred to #4946; every
  UNMEASURED item; what would settle each.
- `docs/design/implementation-boundary.md` §1a.4: update the one survey-answer line ("does a
  suite of that shape exist?") so the claim stops being UNMEASURED once the suite exists. One
  sentence; if the document's wording resists a one-line edit, say so in the PR's Not done
  instead of rewriting the section.

## Files

`tests/contractsuite/{worker_lifecycle_test.go, tenant_provision_test.go,
a_a_worker_killed_mid_run_completes_exactly_once_elsewhere_test.go,
a_a_redeploy_of_a_new_version_while_a_run_is_in_flight_test.go,
a_a_read_of_another_tenants_run_is_refused_test.go, testdata/contractcrash/,
testdata/contractv1/, testdata/contractv2/, README.md}`;
`scripts/skip-ledger.d/test-a-read-of-another-tenants-run-is-refused.tsv`;
`docs/design/implementation-boundary.md` (the one survey-answer line only).

Off limits: every file the harness and other children own (including the harness's
`scripts/skip-ledger.d/multi-db-contract.tsv` — create your own fragment file, never edit
theirs), the CI job, `skip-baseline.txt`, `engine/`, `cmd/`, `cleat/`, `CHANGELOG.md`, `deploy/`.

## Coupling

- `cleat-4883-harness`: consumed edge — everything in the harness contract, including
  `workerProc.kill()`, `workerOpts.residentMaxRuns`, the recorder counters, `newClient`/`mintKey`,
  `ownerDSN`, `buildGuest(t, dir, version)`, the stated database identity behind `startWorker`,
  and `skipDialect`. MEDIUM.
- `cleat-4883-scenarios-lifecycle`, `cleat-4883-scenarios-protocol`: MEDIUM — disjoint files in
  one package; no shared file or type with either. `README.md` is created as a skeleton by the
  harness and finalised by this child alone (a consumed edge — the harness is complete before this
  child runs), so neither parallel sibling edits it; neither sibling's Files lists it.

## Acceptance

- All ten scenarios green in the `Contract Suite` job: 5 and 6 on all three dialects; 7 on
  PostgreSQL and SQL Server with a ledgered skip on MySQL — or the blocker stated per scenario as
  UNMEASURED.
- `scripts/check-skip-budget.sh multi-db/contract <report>` green with BOTH fragments in place
  (the harness's zero-skip `__UNATTRIBUTED__` line and this child's count-1 scenario-7 line).
- Mutation proof: (a) scenario 5 — mutate the fixture to call the recorder `A` twice (a repeated
  durable call) → red with `A`=2, then restore by content; (b) scenario 7 — invert the 404
  expectation by pointing B's GET at B's own run → red for the status reason. Restores verified
  by content.
- PR body: `Closes #4883`, `Refs #4930`, `Refs #4877` on their own lines; the scenario table (what
  each asserts, which dialect runs it, the ledger line); the no-engine proof with its command and
  `0`; the not-covered list; `Deviations:` (or "none"); `Not done:`. **`Closes #4883` rides here,
  and the body says why an early close is acceptable:** the suite package, its CI job and its
  README exist at this PR's merge, and the lifecycle and protocol children are additive test
  files landing in their own PRs (each saying `Refs #4883`); the body names those two PRs as the
  remaining legs so the issue's history shows the suite landing in three PRs.
