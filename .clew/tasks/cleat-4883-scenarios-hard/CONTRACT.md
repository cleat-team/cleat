# Contract: cleat-4883-scenarios-hard

**Parent:** cleat-4883-contract-suite

Add scenarios 5, 6 and 7 of #4883 — the three that need extensions beyond a single worker — finish
`README.md`, add the MySQL ledger fragment, and carry `Closes #4883`. Creates only NEW files in
`tests/contractsuite/` plus the final `README.md` edit.

## Fixtures

- `testdata/contractcrash` — entry `Run`: recorder call `A`; `SetQueryState("phase","sleeping")`;
  `DurableSleepMs(10000)`; recorder call `B`; return.
- `testdata/contractv1` and `testdata/contractv2` — entry `Wait`:
  `SetQueryState("phase","waiting")`; `AwaitSignals([]string{"go"}, <timeout>)`; return
  `{"version":1}` / `{"version":2}`. v2 is deployed with `--version 2` via the harness client's
  `deploy` version parameter.

## Harness extension — new file `worker_lifecycle_test.go` (NOT `harness_test.go`)

Nothing here edits the harness child's files. The second worker start reuses `startWorker`; the
kill uses `workerProc.kill()`; anything beyond that lives in this child's own files.

Tenant provisioning — new file `tenant_provision_test.go`: helpers wrapping the worker's offline
commands — `--create-org <name>` (parse `Org ID:`), `--create-tenant <name> --org <uuid>` (parse
`Tenant ID:`), then the harness `mintKey`. No SQL anywhere — that is the entire point of these
flags (cleat#1114: a harness INSERTing tenants puts raw SQL underneath the isolation assertions).

## Scenarios (one top-level test each, `t.Run(dialect)` over the harness dialect table)

- `a_a_worker_killed_mid_run_completes_exactly_once_elsewhere_test.go` /
  `TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere` (scenario 5): worker A with
  `workerOpts{residentMaxRuns: 0}` and the recorder; deploy `contractcrash`; start; wait for query
  `phase`=`sleeping` (durable before the kill); `workerProc.kill()` (SIGKILL); start worker B on
  the same database; the run reaches terminal `done`; recorder counts `A`=1 and `B`=1 — exactly
  once. This tests the parked reclaim path; the held-reclaim fast path goes in the not-covered
  list.
- `a_a_redeploy_of_a_new_version_while_a_run_is_in_flight_test.go` /
  `TestARedeployOfANewVersionWhileARunIsInFlight` (scenario 6): start `contractv1`; wait for
  query `phase`=`waiting`; deploy `contractv2` as version 2; signal `go`; the in-flight run
  finishes with `def_version` 1 and result `{"version":1}`; a new start runs version 2 and returns
  `{"version":2}`.
- `a_a_read_of_another_tenants_run_is_refused_test.go` / `TestAReadOfAnotherTenantsRunIsRefused`
  (scenario 7): provision two tenants via the CLI helpers; deploy a definition and start a run
  under tenant A; tenant B's GET of A's run is 404; B's start of A's definition is 404; B's list
  (GET `/api/workflows`) does not contain A's run. The MySQL subtest calls `skipDialect` with the
  named reason (MySQL is single-tenant by decision, `auth/tenant_store.go`) — never a bare skip.

## Ledger + README

- `scripts/skip-ledger.d/contract-suite-tenant-isolation-mysql.tsv`:
  `multi-db/contract	1	^TestAReadOfAnotherTenantsRunIsRefused/mysql$	<why>` (the format and
  naming rules are `scripts/skip-ledger.d/README.md`'s). `scripts/check-skip-budget.sh
  multi-db/contract <report>` must pass with this fragment.
- `README.md` final version: the ten scenarios and what each asserts; the dialect table; the MySQL
  shared per-tenant-database limitation (sequential execution, per-run definition names, no
  `t.Parallel` anywhere in the suite); the held-reclaim path not covered; the generated-client
  deviation; the capability-tag/conformance-report link deferred to #4946; every UNMEASURED item;
  what would settle each.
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
`scripts/skip-ledger.d/contract-suite-tenant-isolation-mysql.tsv`;
`docs/design/implementation-boundary.md` (the one survey-answer line only).

Off limits: every file the harness and other children own, the CI job, `skip-baseline.txt`,
`engine/`, `cmd/`, `cleat/`, `CHANGELOG.md`, `deploy/`.

## Coupling

- `cleat-4883-harness`: consumed edge — everything in the harness contract, including
  `workerProc.kill()`, `workerOpts.residentMaxRuns`, the recorder counters and `skipDialect`.
  MEDIUM.
- `cleat-4883-scenarios-lifecycle`, `cleat-4883-scenarios-protocol`: MEDIUM — disjoint files in
  one package; no shared file or type with either. `README.md` is this child's alone, which is why
  neither sibling lists it.

## Acceptance

- All ten scenarios green in the `Contract Suite` job: 5 and 6 on all three dialects; 7 on
  PostgreSQL and SQL Server with a ledgered skip on MySQL — or the blocker stated per scenario as
  UNMEASURED.
- `scripts/check-skip-budget.sh multi-db/contract <report>` green with the new fragment.
- Mutation proof: (a) scenario 5 — mutate the fixture to call the recorder `A` twice (a repeated
  durable call) → red with `A`=2, then restore by content; (b) scenario 7 — invert the 404
  expectation by pointing B's GET at B's own run → red for the status reason. Restores verified by
  content.
- PR body: `Closes #4883`, `Refs #4930`, `Refs #4877` on their own lines; the scenario table (what
  each asserts, which dialect runs it, the ledger line); the no-engine proof with its command and
  `0`; the not-covered list; `Deviations:` (or "none"); `Not done:`.
