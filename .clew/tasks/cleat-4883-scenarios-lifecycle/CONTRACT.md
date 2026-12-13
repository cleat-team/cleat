# Contract: cleat-4883-scenarios-lifecycle

**Parent:** cleat-4883-contract-suite

Add scenarios 2, 3 and 4 of #4883 to the package `cleat-4883-harness` creates. This child creates
only NEW files in `tests/contractsuite/` and edits no file any sibling owns.

## Package rules (from the harness contract; they bind this child)

- **No `t.Parallel` anywhere in the package, ever** — the suite is sequential by construction;
  scenarios 5-7 (another child's) depend on ordering.
- **One scratch database per dialect per process**, shared by every child's tests; on MySQL the
  whole suite shares the default tenant's one database, so use per-run definition names
  (a distinctive definition name per test) and run sequentially.
- **Every package-level identifier this child introduces — helpers, types, vars — carries the
  prefix `lifecycle`** (the mandated test names are excluded; each is a unique sentence name).
  Example: a query poll helper is `lifecycleWaitForPhase`, never `waitForPhase`. Two children
  defining the same package-level identifier stop the package compiling in the second child's
  CI run.
- Only `skipDialect` may call `t.Skip`; the dialect identifiers are pinned to `postgres`, `mysql`,
  `mssql`.

## Fixtures

- `testdata/contractsignal` — entry `Wait`: `SetQueryState("phase","waiting")`;
  `AwaitSignals([]string{"go"}, 90*time.Second)`; returns the signal name, payload and
  timed-out flag.
- `testdata/contracttimer` — entry `Sleep`: `before := NowMs()`; `DurableSleepMs(2000)`;
  `after := NowMs()`; returns `{"before_ms":…,"after_ms":…}`.
- `testdata/contractparent` + `testdata/contractchild` — parent entry `Parent` calls
  `ChildWorkflow`/`AwaitChild` and returns the child's result; child entry `Echo` returns its
  input. (Copy the call shape from an existing parent/child fixture in the tree, e.g. the
  engine suite's or `tests/crash`'s — do not import `engine`.)

**Who names the child — pinned.** `contractparent`'s `Parent` entry takes the child definition
name from its input (`{"child_name": …}`) and calls `ChildWorkflow` with THAT name; the fixture
never hardcodes one. The test deploys BOTH fixtures under per-run distinctive names (per the
package rule above) and passes the deployed child name in the parent's start input. Nothing else
pins which side owns the name, and an unpinned pair fails silently — the child is simply never
found.

## Scenarios (one top-level test each, `t.Run(dialect)` over the harness dialect table)

- `a_a_signal_wakes_a_suspended_workflow_test.go` / `TestASignalWakesASuspendedWorkflow`
  (scenario 2): start `contractsignal`; wait for query `phase`=`waiting` (no wall-clock sleep);
  `POST …/signal {"signal_name":"go","payload":"ping"}`; run reaches `done`; the result echoes the
  payload. Status and body asserted over HTTP only.
- `a_a_durable_timer_fires_test.go` / `TestADurableTimerFires` (scenario 3): run `contracttimer`
  to `done`; the two readings in the result differ by ≥ 2000 (virtual time per
  `docs/determinism.md` — no test-side wall clock).
- `a_a_child_workflow_completes_test.go` / `TestAChildWorkflowCompletes` (scenario 4): the parent
  run reaches `done`; its `result` carries the child's returned value (the child name reached it
  through the parent's input, per the pin above).

All three deploy under a distinctive definition name per test and use the harness client
constructed with the default-tenant key (`newClient(baseURL, mintKey(t, d, defaultTenantUUID))` —
the tenant is resolved from the bearer key, so key selection is tenant selection).

## Files

`tests/contractsuite/{a_a_signal_wakes_a_suspended_workflow_test.go,
a_a_durable_timer_fires_test.go, a_a_child_workflow_completes_test.go, testdata/contractsignal/,
testdata/contracttimer/, testdata/contractparent/, testdata/contractchild/}`

Off limits: every file the harness child owns (`harness_test.go`, `client_test.go`,
`recorder_test.go`, `no_engine_test.go`, build helpers), `README.md` (owned by
`cleat-4883-scenarios-hard`), the CI job, `skip-baseline.txt`, `skip-ledger.d/`, other children's
test and fixture files, `engine/`, `cmd/`, `cleat/`, `CHANGELOG.md`.

## Coupling

- `cleat-4883-harness`: consumed edge — dialect table, `scratchDB` (one database per dialect per
  process), `ownerDSN`, `startWorker`/`workerOpts`/`workerProc`, `mintKey`, `buildGuest(t, dir,
  version)`, `newClient`/`client`/`runWire`/`startOpts`, `skipDialect`, `defaultTenantUUID`.
  MEDIUM (one package, disjoint files, must keep the package compiling). If a helper is missing
  or its signature differs from the harness contract, that is a bug against the harness contract:
  report it in the PR; do not edit the harness files.
- `cleat-4883-scenarios-protocol`, `cleat-4883-scenarios-hard`: MEDIUM — disjoint files in one
  package; no shared file or type with either; each keeps the package compiling. The package rules
  above are what makes side-by-side safe: no `t.Parallel`, prefixed identifiers.

## Acceptance

- Green locally with only PostgreSQL configured (other dialects skip through `skipDialect` — no
  new skip site, so no baseline or ledger edit); green in the all-three `Contract Suite` job, or
  the blocker stated per scenario as UNMEASURED.
- Mutation proof: (a) scenario 3 — raise the asserted delta from 2000 to a value above what the
  fixture sleeps → red naming the delta; (b) scenario 2 — change the expected payload string → red
  for the value reason; (c) scenario 4 — change the child's returned value expectation → red for
  the value reason. Restores verified by content.
- PR: `Refs #4883`; `Closes nothing.` (the checker's accepted phrasing); `no-changelog:` line
  (test-only additions to an existing suite).
