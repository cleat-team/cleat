# Contract: cleat-4883-harness

**Parent:** cleat-4883-contract-suite

Create `tests/contractsuite/` (root module, package `contractsuite`, all `_test.go`, no build tag)
and prove it end to end with scenario 1, plus the CI wiring every later child relies on.

## Harness — `harness_test.go` (this child owns every file it creates)

- **TestMain:** build the worker binary once (`go build -o <tmp>/cleat-worker ./cmd/cleat-worker`,
  CGO on — the default) into a shared `os.MkdirTemp`; store a failed build and `t.Fatalf` at first
  use with a message naming `make wasmtime-archive`; drop every scratch database at exit.
- **Dialect table + DSN precedence:** `CLEAT_TEST_POSTGRES` (falling back to `CLEAT_TEST_DB`),
  `CLEAT_TEST_MYSQL`, `CLEAT_TEST_MSSQL`. A dialect with no DSN is skipped through ONE shared
  helper `skipDialect(t, d, reason)` — the only `t.Skip` site in the package, so
  `scripts/skip-baseline.txt` grows by exactly one line.
- **`scratchDB(t, d) string`:** fresh scratch database beside the dialect DSN; migrations applied
  once per dialect per process (`sync.Once`) via the worker's own `--migrate-only`; PostgreSQL
  serves as the `cleat_app` role with a per-run random password (copy `pgAppRoleDSN`,
  `cmd/cleat-worker/a_require_host_match_boots_as_the_app_role_test.go:178`); MySQL/MSSQL serve as
  root/sa. Every copied helper names its source file in a comment.
- **`startWorker(t, d, opts) *workerProc`:** `cleat-worker --driver=<d> --db=<serve dsn>
  --migrate-db=<owner dsn> --api-addr=127.0.0.1:0 …`; port discovered from the JSON log line
  `{"msg":"HTTP API listening","addr":…}`; returns after `GET /healthz` is 200.
  `workerOpts{poll time.Duration; residentMaxRuns int /* -1 = omit */; benchSvcURL string;
  extraArgs []string}`. `workerProc` exposes `apiURL(path)`, `logTail(n)`, `process()`, and
  `kill()` (SIGKILL of the process group — the one process-lifecycle act #4883 grants).
- **`mintKey(t, d, tenantUUID) string`:** `cleat-worker --generate-api-key …`, parse
  `^Key:\s*(\S+)`.
- **`buildGuest(t, fixtureRelDir) string`:** `go run ./cmd/cleat build --target go -o <tmp>
  ./tests/contractsuite/<fixtureRelDir>`; returns the single `.wasm` path; FAILS if the build
  wrote zero or more than one.

## Client — `client_test.go`

Bearer-auth JSON client over `net/http`. Methods return `(status int, …)` and never treat a
non-2xx as success:

```go
deploy(t, name, wasmPath, version string) (status int, defVersion string) // POST /api/definitions
start(t, name string, input any, o startOpts) (status int, runID string, replay bool, body []byte)
    // startOpts{ idempotencyKey, concurrencyKey, entryPoint string } → Idempotency-Key header
get(t, runID) (status int, run runWire)      // GET /api/workflows/{id}
list(t) (status int, runs []runWire)         // GET /api/workflows
query(t, runID, key) (status int, value string)
signal(t, runID, signalName, payload string) (status int)
cancel(t, runID, reason string) (status int)
openapi(t) (status int, doc []byte)
waitForTerminal(t, runID, budget) runWire    // on timeout: last body + worker logTail
```

`runWire` carries only fields the #4877 document publishes (`status`, `result`, `error`,
`error_code`, `def_version`, `cancellation_requested`, `tenant_id`). `result` is a JSON string and
is unmarshalled twice.

## Recorder — `recorder_test.go`

`httptest.Server` on 127.0.0.1 serving `POST /call/<service>/<op>`: per-op counters
`count(service, op) int` and per-op scripted responses `setOp(op string, status int, body string)`
(default 200). Reachable from the worker via `workerOpts.benchSvcURL` (`--bench-svc-url`); the
legacy egress guard exempts loopback, so no `admin.tenant_egress_allow` row is needed.

## Guards

- `no_engine_test.go` / `TestNoEngineImport`: `go list -deps -test .` names no
  `github.com/cleat-team/cleat/engine` (`-test` is load-bearing — the package is all `_test.go`,
  so plain `-deps` lists no test imports). Fail, never skip, if `go list` errors or prints nothing.
- `README.md` skeleton: what the suite is, how to run it per dialect, and the start of the
  not-covered list. (The final README is `cleat-4883-scenarios-hard`'s.)

## Scenario 1 (the harness's proof)

`testdata/contractbasic` — entry `Result`, returns `{"value": <input.value>}` — and
`a_start_workflow_and_read_its_result_test.go` / `TestStartWorkflowAndReadItsResult`, looped
`t.Run(dialect)`: deploy (201); start (201, non-empty id); `waitForTerminal`; status `done`; the
`result` string unmarshals to the input value.

## CI

`Contract Suite` job in `.github/workflows/multi-db-ci.yml` modelled on `Plugin Migrations`:
three service containers, `CLEAT_TEST_POSTGRES/MYSQL/MSSQL`, wasmtime prep, `needs: [edit-gate]`
and the edit-gate `if:`. Steps: `go test -count=1 -p 1 -timeout=<bound> -json -v
./tests/contractsuite` (teed to a report file) then
`scripts/check-skip-budget.sh multi-db/contract <report>`. The timeout is a starting bound — say
in the PR it is re-derived from the first green run's duration. Add the single
`scripts/skip-baseline.txt` line for `skipDialect`. Run `scripts/check-ci-package-coverage.sh` and
`scripts/check-workflow-guards.py` locally before pushing.

## Bookkeeping

`changelog.d/4883-black-box-contract-suite.md` (section: added). No `scripts/skip-ledger.d/`
fragment yet — the all-three job expects zero skips.

## Files

`tests/contractsuite/{harness_test.go, client_test.go, recorder_test.go, no_engine_test.go,
a_start_workflow_and_read_its_result_test.go, testdata/contractbasic/, README.md}`;
`.github/workflows/multi-db-ci.yml` (the one new job only); `scripts/skip-baseline.txt` (one
line); `changelog.d/4883-black-box-contract-suite.md`.

Off limits: `engine/`, `cmd/`, `cleat/`, `migrations/`, `deploy/`, the pin, `CHANGELOG.md`,
`scripts/skip-ledger.d/`, and every file another child owns (their contracts list them).

## Coupling

- `cleat-4883-scenarios-lifecycle`, `cleat-4883-scenarios-protocol`, `cleat-4883-scenarios-hard`:
  MEDIUM. One Go package, disjoint files — they only CALL this contract's helpers and add their
  own files; neither edits a file this child owns. Each must keep the package compiling (CI
  enforces it). Design the helpers and `startOpts`/`workerOpts` fields exactly as listed here, so
  no sibling needs a harness edit: they were derived from what the ten scenarios need.
- No dialect skip is expected in the all-three CI job; `skipDialect` exists for single-dialect
  local runs and carries the package's one skip site.

## Acceptance

- `go test ./tests/contractsuite -count=1` green with only PostgreSQL configured; MySQL/MSSQL
  subtests skip through `skipDialect`; `scripts/check-skips.sh` green with the one new baseline
  line.
- The `Contract Suite` job green on all three dialects, or the PR states the blocker as
  UNMEASURED per the repo's rules.
- The no-engine proof's command and its `0` in the PR body:
  `go list -deps -test ./tests/contractsuite | grep -c '^github.com/cleat-team/cleat/engine'`.
- Mutation proof: (a) add an `engine` import in a throwaway file in the package →
  `TestNoEngineImport` red for the engine reason, not a compile error in the test itself; restore
  and verify by content (`diff -q` against the commit). (b) change
  `TestStartWorkflowAndReadItsResult`'s expected result value → red for the value reason.
- PR: `Refs #4883`, `Refs #4930`, `Refs #4877` on their own lines.
