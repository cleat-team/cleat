# Contract: cleat-4883-scenarios-protocol

**Parent:** cleat-4883-contract-suite

Add scenarios 8, 9 and 10 of #4883 to the package `cleat-4883-harness` creates, plus the
route-document guard that links the suite to #4877. This child creates only NEW files in
`tests/contractsuite/` and edits no file any sibling owns.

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
  (scenario 10): start `contractcancel`; wait for query `phase`=`waiting`;
  `POST …/cancel {"reason":…}`; run reaches terminal `cancelled`; a second cancel is accepted
  (no 4xx/5xx). Chosen as the tenth scenario because the issue's list is a lifecycle list with no
  stop path, cancel is the one reachable contract-level verb it omits, and it pairs with the
  operator surface (`SettleReplyWire`).
- `a_the_suites_routes_are_documented_test.go` / `TestTheSuitesRoutesAreDocumented` (route
  guard): `openapi(t)` returns 200 and the document contains every route+method the suite drives
  (POST `/api/definitions`, POST `/api/workflows/{name}/start`, GET `/api/workflows/{id}`,
  GET `/api/workflows`, GET `/api/workflows/{id}/query`, POST `…/signal`, POST `…/cancel`,
  GET `/api/openapi.json`). Fail if the fetch is not 200 — never skip. This is the executable link
  to `Refs #4877`; the issue's "generated client" cannot be used from a Go test package (the
  generated client is TypeScript), and this guard is the named deviation.

## Files

`tests/contractsuite/{a_an_idempotent_restart_returns_the_same_run_test.go,
a_a_step_error_surfaces_in_the_runs_result_test.go, a_a_cancelled_run_reports_cancelled_test.go,
a_the_suites_routes_are_documented_test.go, testdata/contractfail/, testdata/contractcancel/}`

Off limits: every file the harness child owns (`harness_test.go`, `client_test.go`,
`recorder_test.go`, `no_engine_test.go`, build helpers), `README.md` (owned by
`cleat-4883-scenarios-hard`), the CI job, `skip-baseline.txt`, `skip-ledger.d/`, other children's
test and fixture files, `engine/`, `cmd/`, `cleat/`, `CHANGELOG.md`.

## Coupling

- `cleat-4883-harness`: consumed edge — dialect table, `scratchDB`, `startWorker`, `buildGuest`,
  the client (`start` with `startOpts.idempotencyKey`, `get`, `cancel`, `query`, `waitForTerminal`,
  `openapi`), the recorder (`setOp`, `count`), `skipDialect`. MEDIUM (one package, disjoint files,
  must keep the package compiling). Report a missing/mismatched helper as a bug against the
  harness contract; do not edit its files.
- `cleat-4883-scenarios-lifecycle`, `cleat-4883-scenarios-hard`: MEDIUM — disjoint files in one
  package; no shared file or type with either; each keeps the package compiling.

## Acceptance

- Green locally with only PostgreSQL configured (other dialects skip through `skipDialect` — no
  new skip site, so no baseline or ledger edit); green in the all-three `Contract Suite` job, or
  the blocker stated per scenario as UNMEASURED.
- Mutation proof: (a) route guard — remove one expected route from the expectation set → red
  naming the missing route; (b) scenario 9 — change the `setOp` body text → red because `error` no
  longer contains it; (c) scenario 8 — send the second start under a different idempotency key →
  red because the replay assertion fails. Restores verified by content.
- PR: `Refs #4883`; `no-changelog:` line (test-only additions to an existing suite).
