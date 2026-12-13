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
  observed.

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
  (scenario 10): start `contractcancel`; wait for query `phase`=`waiting` (the protocol-prefixed
  poll helper); `POST …/cancel {"reason":…}`; run reaches terminal `cancelled`; **a second cancel
  against the terminal run is refused with 409 and the body names `state_conflict`; the run stays
  `cancelled`.** This is the pinned claim, and it is read from the tree, not an aspiration: the
  cooperative path of `handleCancel` calls `RequestCancellation`, and `requestCancellationTo`
  refuses a chain end that has closed for good with `ErrAdminStateConflict`
  (`engine/store_signals.go:42-60`, `engine/settle_forward.go:45-62`), which `handleCancel` maps
  to 409 `state_conflict` (`cmd/cleat-worker/server.go:2081-2083`); `cancelled` is a settled
  status (`engine/status_vocabulary.go:169-175`) and is not in
  `reReplayableStatuses = {failed, terminated, dead_lettered}` (`engine/store_admin.go:101`).
  The refusal IS the contract: a client that repeats a cancel against a finished run learns
  exactly this, and it pairs with the `settleReply` surface the first cancel answers 200 on.
  Chosen as the tenth scenario because the issue's list is a lifecycle list with no stop path,
  cancel is the one reachable contract-level verb it omits, and it pairs with the operator
  surface (`SettleReplyWire`).
- `a_the_suites_routes_are_documented_test.go` / `TestTheSuitesRoutesAreDocumented` (route
  guard): `openapi(t)` returns 200 and the document contains every route+method the suite drives.
  **The start arm is asserted as a LITERAL path, not the templated one.** `POST
  /api/workflows/{name}/start` is never in `GET /api/openapi.json` and cannot be: the operation is
  `dynamicFamily: true` (`cmd/cleat-worker/routes_workflows.go:71-77`), `staticOperations()` skips
  dynamic-family operations (`openapi_components.go:279-290`), it is not in `x-cleat-excluded`
  either, and the document's form for the start arm is per-definition **literal** paths,
  `paths["/api/workflows/"+name+"/start"]` (`cmd/cleat-worker/openapi.go:200`), emitted only for
  definitions whose entry point carries a build-time schema — untyped definitions are omitted
  from the document (its own `info.description` says so). Every Go fixture built by `cleat build`
  emits `EntryPointSchemas.Params` (`cmd/cleat/entrypoint_schemas.go:22-52`), so the literal is
  emitted for any fixture this suite deploys. The test therefore deploys its own `contractfail`
  wasm under a protocol-prefixed definition name with the same client it fetches with, then
  asserts `paths` contains `POST /api/workflows/<that-name>/start`. The templated expectations
  stay for the `/{id}/…` family (GET `/api/workflows/{id}`, GET `…/query`, POST `…/signal`, POST
  `…/cancel`), plus POST `/api/definitions`, GET `/api/workflows` and GET `/api/openapi.json`.
  Fail if the fetch is not 200 — never skip. This is the executable link to `Refs #4877`; the
  issue's "generated client" cannot be used from a Go test package (the generated client is
  TypeScript), and this guard is the named deviation. README ownership note: `README.md` belongs
  to `cleat-4883-scenarios-hard`; report the per-definition-literals fact to that child's PR
  context (its README content list already carries the line) rather than editing it here.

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
  `query`, `waitForTerminal`, `openapi`), the recorder (`setOp`, `count`), `skipDialect`,
  `defaultTenantUUID`. MEDIUM (one package, disjoint files, must keep the package compiling).
  Report a missing/mismatched helper as a bug against the harness contract; do not edit its
  files.
- `cleat-4883-scenarios-lifecycle`, `cleat-4883-scenarios-hard`: MEDIUM — disjoint files in one
  package; no shared file or type with either. The package rules above are what makes
  side-by-side safe: no `t.Parallel`, prefixed identifiers (both children need a
  `phase`=`waiting` poll and each owns its own prefixed one).

## Acceptance

- Green locally with only PostgreSQL configured (other dialects skip through `skipDialect` — no
  new skip site, so no baseline or ledger edit); green in the all-three `Contract Suite` job, or
  the blocker stated per scenario as UNMEASURED.
- Mutation proof: (a) route guard — remove the literal start path from the expectation set → red
  naming the missing route; (b) scenario 9 — change the `setOp` body text → red because `error` no
  longer contains it; (c) scenario 8 — send the second start under a different idempotency key →
  red because the replay assertion fails; (d) scenario 10 — assert 200 instead of 409 on the
  second cancel → red with the status reason. Restores verified by content.
- PR: `Refs #4883`; `Closes nothing.` (the checker's accepted phrasing); `no-changelog:` line
  (test-only additions to an existing suite).
