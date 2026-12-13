# Contract: cleat-4883-scenarios-protocol

**Parent:** cleat-4883-contract-suite

Add scenarios 8, 9 and 10 of #4883 to the package `cleat-4883-harness` creates, plus the
route-document guard that links the suite to #4877. This child creates only NEW files in
`tests/contractsuite/` and edits no file any sibling owns.

## Package rules (from the harness contract; they bind this child)

- **No `t.Parallel` anywhere in the package, ever** — the suite is sequential by construction;
  scenarios 5-7 (another child's) depend on ordering.
- **One scratch database per dialect per process**, shared by every child's tests; on MySQL the
  whole suite shares the default tenant's one database, so use per-run definition names and run
  sequentially.
- **Every package-level identifier this child introduces — helpers, types, vars — carries the
  prefix `protocol`** (the mandated test names are excluded; each is a unique sentence name).
  Example: a query poll helper is `protocolWaitForPhase`, never `waitForPhase`. Lifecycle's
  scenario 2 and this child's scenario 10 both wait for `phase`=`waiting`; each child owns its
  own prefixed poll helper and neither may name it bare.
- Only `skipDialect` may call `t.Skip`; the dialect identifiers are pinned to `postgres`, `mysql`,
  `mssql`.

## Fixtures

- `testdata/contractfail` — entry `Fail`: call the recorder service operation `Fail` and return
  its error.
- `testdata/contractcancel` — entry `Wait`: `SetQueryState("phase","waiting")`; then loop
  `PollCancellation()` with a 1s `DurableSleepMs`; return `{"cancelled":true}` when cancellation is
  observed. (One fixture serves BOTH halves of scenario 10 below; a run that honours a
  cooperative cancellation request and returns normally is an ordinary success — the worker
  finalizes it `done`, `cmd/cleat-worker/setup.go:5286` — which is exactly what the cooperative
  half asserts.)

## Scenarios (one top-level test each, `t.Run(dialect)` over the harness dialect table)

- `a_an_idempotent_restart_returns_the_same_run_test.go` /
  `TestAnIdempotentRestartReturnsTheSameRun` (scenario 8): two starts with the same
  `Idempotency-Key` and the same input → same run id, second reply `idempotent_replay:true`; then
  the same key with a different input → 409 and the body names
  `idempotency_key_input_mismatch`. Observable status/body fields only.
- `a_a_step_error_surfaces_in_the_runs_result_test.go` /
  `TestAStepErrorSurfacesInTheRunsResult` (scenario 9): `setOp("Fail", 400, "<distinctive text>")`
  — the recorder's 400 is a permanent error, so no retry backoff; run `contractfail`;
  `waitForTerminal`; status `failed`, `error` non-empty and containing the recorder's text.
- `a_a_cancelled_run_reports_cancelled_test.go` / `TestACancelledRunReportsCancelled`
  (scenario 10): **one test, two runs of `contractcancel` — the two documented cancel forms, each
  asserted as the API actually behaves.**

  *Cooperative half.* Start run 1; wait for query `phase`=`waiting` (the protocol-prefixed poll
  helper); `cancel(t, runID, reason)` → 200 (the body carries only `{"reason":…}`;
  `CancelRequest.Preemptive` defaults false, `cmd/cleat-worker/wire_workflows.go:252-256`, so the
  handler takes `RequestCancellation`, which only sets the flag — `engine/store_signals.go:817`);
  `get` then shows `cancellation_requested` true while the run has not settled (a cooperative
  cancel on an open run "stores the request", `docs/reference/workflow-lifecycle.md:90-98`); the
  run reaches terminal **`done`** carrying the fixture's result `{"cancelled":true}` — a run that
  honours the request is an ordinary success and finalizes `done`
  (`cmd/cleat-worker/setup.go:5284-5307`, `finalStatus := "done"` at `:5286`), NOT `cancelled`:
  the only writer of status `cancelled` is the pre-emptive `CancelWorkflow`
  (`engine/db.go:2068-2085`), whose own doc distinguishes it from "the 'done' a cooperatively
  cancelled run used to report" (cleat#1153). Then a **second** cancel against the settled run is
  refused with 409 and the body names `state_conflict` (`server.go:2081-2083`,
  `engine/store_admin.go:101` — `done` is closed for good).

  *Pre-emptive half.* Start run 2 of the same fixture; wait for `phase`=`waiting`;
  `cancelPreemptive(t, runID, reason)` (the pinned harness method — body
  `{"reason":…,"preemptive":true}`) → 200; the run reaches terminal **`cancelled`**
  (`CancelWorkflow` = `preemptivelySettle(…, statusCancelled)`, `engine/db.go:2068-2085`); a
  second cancel against it — either form — is refused 409 `state_conflict` and the run stays
  `cancelled`.

  Chosen as the tenth scenario because the issue's list is a lifecycle list with no stop path,
  cancel is the one reachable contract-level verb it omits, and both of its documented forms now
  have executable oracles; the pre-emptive half pairs with the operator surface
  (`SettleReplyWire`).
- `a_the_suites_routes_are_documented_test.go` / `TestTheSuitesRoutesAreDocumented` (route
  guard): `openapi(t)` returns 200 (fail if not — never skip), and the document's `paths` carry,
  with the right method, **the static surface the suite drives**: POST `/api/definitions`; GET
  `/api/workflows`; GET `/api/workflows/{id}`; GET `…/{id}/query`; POST `…/{id}/signal`; POST
  `…/{id}/cancel`; GET `/api/openapi.json`. The `/{id}` family is static — `staticOperations()`
  drops only `dynamicFamily` operations (`cmd/cleat-worker/openapi_components.go:279-290`).

  **The start arm is the DOCUMENTED EXCEPTION, asserted as an absence: the document contains NO
  `…/start` path at all.** A literal `/api/workflows/<name>/start` is emitted only for definitions
  whose stored `entry_point_schemas` is non-empty (`buildOpenAPIDocument` skips the rest,
  `cmd/cleat-worker/openapi.go:128`), and the HTTP deploy route this suite uses cannot store one:
  `createDefRequest` has no schema field (`cmd/cleat-worker/server.go:65-83`),
  `handleCreateDefinition` builds `engine.WorkflowDef{Name, Version, WASMBytes, ABIVersion,
  PluginDeps, Exposure}` (`:3694-3701`) with no `EntryPointSchemas`, so the store writes SQL NULL
  (`engine/store_deployment.go:273-281`); the schemas `cleat build` computes go to a sidecar file
  beside the wasm (`cmd/cleat/main.go:640-656`) and the only in-tree reader is `cleatctl deploy`
  (`cmd/cleatctl/deploy.go:135-152,334`), which writes the database directly and is therefore
  outside the parent's HTTP-only rule — using it here would need an exception this contract does
  not grant. Every definition in this suite's database arrived through `POST /api/definitions`,
  so the absence is observable, not just documented, and asserting it gives the exception teeth:
  if the document ever grows a start path — a schema field on the deploy route, or the templated
  `dynamicFamily` arm leaking in (`cmd/cleat-worker/routes_workflows.go:71-77`) — this test goes
  red. This is the executable link to `Refs #4877`: the guard asserts the whole-API document's
  static surface; the issue's "generated client" cannot be used from a Go test package (it is
  TypeScript), and this guard is the named deviation. README ownership note: `README.md` belongs
  to `cleat-4883-scenarios-hard`; report the documented-exception fact to that child's PR context
  (its README content list already carries the sentence) rather than editing it here.

## Files

`tests/contractsuite/{a_an_idempotent_restart_returns_the_same_run_test.go,
a_a_step_error_surfaces_in_the_runs_result_test.go, a_a_cancelled_run_reports_cancelled_test.go,
a_the_suites_routes_are_documented_test.go, testdata/contractfail/, testdata/contractcancel/}`

Off limits: every file the harness child owns (`harness_test.go`, `client_test.go`,
`recorder_test.go`, `no_engine_test.go`, build helpers), `README.md` (owned by
`cleat-4883-scenarios-hard`), the CI job, `skip-baseline.txt`, `skip-ledger.d/`, other children's
test and fixture files, `engine/`, `cmd/`, `cleat/`, `CHANGELOG.md`.

## Coupling

- `cleat-4883-harness`: consumed edge — dialect table, `scratchDB` (one database per dialect per
  process), `ownerDSN`, `startWorker`/`workerOpts`/`workerProc`, `mintKey`, `buildGuest(t, dir,
  version)`, the client (`newClient`; `start` with `startOpts.idempotencyKey`, `get`, `cancel`,
  `cancelPreemptive`, `query`, `waitForTerminal`, `openapi`), the recorder (`setOp`, `count`),
  `skipDialect`, `defaultTenantUUID`. MEDIUM (one package, disjoint files, must keep the package
  compiling). Report a missing/mismatched helper as a bug against the harness contract; do not
  edit its files.
- `cleat-4883-scenarios-lifecycle`, `cleat-4883-scenarios-hard`: MEDIUM — disjoint files in one
  package; no shared file or type with either. The package rules above are what makes
  side-by-side safe: no `t.Parallel`, prefixed identifiers (both children need a
  `phase`=`waiting` poll and each owns its own prefixed one).

## Acceptance

- Green locally with only PostgreSQL configured (other dialects skip through `skipDialect` — no
  new skip site, so no baseline or ledger edit); green in the all-three `Contract Suite` job, or
  the blocker stated per scenario as UNMEASURED.
- Mutation proof: (a) route guard — drop one static route (e.g. `…/{id}/cancel`) from the
  expectation set → red naming the missing route; restore; (b) scenario 9 — change the `setOp`
  body text → red because `error` no longer contains it; (c) scenario 8 — send the second start
  under a different idempotency key → red because the replay assertion fails; (d) scenario 10 —
  assert 200 instead of 409 on the second cancel → red with the status reason; (e) scenario 10 —
  swap `cancelPreemptive` for `cancel` in the pre-emptive half → red because `waitForTerminal`
  returns `done`, not `cancelled` (this is the proof that the pre-emptive form, not the fixture,
  produces the terminal status). Restores verified by content.
- PR: `Refs #4883`; `Closes nothing.` (the checker's accepted phrasing); `no-changelog:` line
  (test-only additions to an existing suite).
