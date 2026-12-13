# Contract: cleat-4883-harness

**Parent:** cleat-4883-contract-suite

Create `tests/contractsuite/` (root module, package `contractsuite`, all `_test.go`, no build tag)
and prove it end to end with scenario 1, plus the CI wiring every later child relies on.

## Package rules (they bind every child, not just this one)

These four rules are package rules. They are repeated in each scenario child's contract; this
section is where they live.

- **No `t.Parallel` anywhere in the package, ever.** The suite is sequential by construction:
  one database per dialect is shared by every child's tests, scenarios 5-7 depend on ordering
  (recorder counts, two tenants, a redeploy while a run is in flight), and a `t.Parallel` added
  by a sibling makes those scenarios nondeterministic while each child's own tests still pass in
  isolation. Every child's contract says the same; CI compiles one package, so one rule-breaker
  is everyone's red.
- **One scratch database per dialect per process, migrated once.** Every test in the package runs
  against that one database; on MySQL the whole suite shares the default tenant's one database
  (MySQL is single-tenant by decision), so scenario tests use per-run definition names and run
  sequentially.
- **Per-child identifier prefixes.** The package is one Go package written by four agents in
  parallel. Every package-level identifier a child introduces — helpers, types, vars — carries
  that child's prefix: `lifecycle`, `protocol`, `hard`. The mandated test names are excluded
  (each is already a unique sentence name, e.g. `TestASignalWakesASuspendedWorkflow`). Two
  children defining the same package-level identifier stop the package compiling in the second
  child's CI run; the prefixes make that impossible rather than unlikely. The harness child's own
  helpers are the pinned surface below and need no prefix.
- **Exactly one skip site.** Only `skipDialect(t, d, reason)` may call `t.Skip` in this package.

## Dialect table and identifiers

The three dialect identifiers are pinned to `postgres`, `mysql`, `mssql` — the skip-ledger
regexes are end-anchored and a full run fails a line that matches nothing, so the identifiers the
`t.Run(dialect)` loops use must be exactly these. DSN precedence: `CLEAT_TEST_POSTGRES` (falling
back to `CLEAT_TEST_DB`), `CLEAT_TEST_MYSQL`, `CLEAT_TEST_MSSQL`. A dialect with no DSN is skipped
through `skipDialect` — `scripts/skip-baseline.txt` grows by exactly one line.

## Harness — `harness_test.go` (this child owns every file it creates)

- **TestMain:** build the worker binary once (`go build -o <tmp>/cleat-worker ./cmd/cleat-worker`,
  CGO on — the default) into a shared `os.MkdirTemp`; store a failed build and `t.Fatalf` at first
  use with a message naming `make wasmtime-archive`; drop every scratch database at exit.
- **`scratchDB(t, d) string`:** returns the **serve DSN** for dialect `d`, and the same one on
  every call. There is one scratch database per dialect per process, created and migrated
  memoized (`sync.Once`): migrations are applied once via the worker's own `--migrate-only`
  against the owner DSN. The `sync.Once` is not a detail — `startWorker` calls `scratchDB`, so a
  per-call "fresh" database would give a second worker a different database and break scenario 5
  (`tests/crash/harness_test.go:694` passes `workerDB` and `migrateDB` explicitly for exactly this
  reason). PostgreSQL serves as the `cleat_app` role with a per-run random password (copy
  `pgAppRoleDSN`, `cmd/cleat-worker/a_require_host_match_boots_as_the_app_role_test.go:178`);
  MySQL/MSSQL serve as root/sa. Every copied helper names its source file in a comment.
- **`ownerDSN(t, d) string`:** the privileged DSN for the worker's standalone modes —
  `--migrate-db`, `--migrate-only`, `--generate-api-key`, `--create-org`, `--create-tenant`
  (PostgreSQL: the owner DSN the serve DSN was derived from; MySQL/MSSQL: root/sa). Key minting
  and tenant provisioning run against this, not the serve DSN, so they never depend on what the
  app role may write.
- **`startWorker(t, d, opts) *workerProc`:** `cleat-worker --driver=<d> --db=<serve DSN from
  scratchDB> --migrate-db=<ownerDSN> --api-addr=127.0.0.1:0 …`. **Every worker started through it
  serves the same per-dialect database** — that identity is the contract, and scenario 5 (worker
  B reclaiming worker A's run) is its consumer. Port discovered from the JSON log line
  `{"msg":"HTTP API listening","addr":…}`; returns after `GET /healthz` is 200.
  `workerOpts{poll time.Duration; residentMaxRuns int /* -1 = omit */; benchSvcURL string;
  extraArgs []string}`. `workerProc` exposes `apiURL(path)`, `logTail(n)`, `process()`, and
  `kill()` (SIGKILL of the process group — the one process-lifecycle act #4883 grants).
- **`mintKey(t, d, tenantUUID) string`:** `cleat-worker --driver=<d> --db=<ownerDSN>
  --generate-api-key=<tenantUUID>`, parse `^Key:\s*(\S+)` (`cmd/cleat-worker/main.go:960` prints
  `Key:       %s`).
- **`buildGuest(t, fixtureRelDir string, version int) string`:** `go run ./cmd/cleat build
  --target go --version <version> -o <tmp> ./tests/contractsuite/<fixtureRelDir>` with `cmd.Dir =
  repoRoot(t)` — copy `repoRoot` from `tests/crash/harness_test.go:126`; a test's working
  directory is the package directory, so a root-relative command must set it. Returns the single
  `.wasm` path; FAILS if the build wrote zero or more than one. **The version parameter is
  load-bearing:** `cleat build` stamps version 1 by default (`cmd/cleat/main.go:151`) into the
  wasm's metadata, and the deploy handler refuses a requested version that differs from the stamp
  (`cmd/cleat-worker/server.go:3614-3619` — 400, "rebuild it with --version N"). A fixture must be
  built with the version its deploy will request; version 1 is the ordinary case.

## Client — `client_test.go`

Bearer-auth JSON client over `net/http`. **A `client` value, constructed per key** — the tenant is
resolved from the bearer key, not from the body: a body `tenant_id` that disagrees is refused 403
(`cmd/cleat-worker/server.go:1111-1135`), and keys resolve through `ResolveTenantFromAPIKey`. So
**tenant selection is key selection**: `newClient(t, baseURL, apiKey) *client`, and the methods
carry the receiver:

```go
type client struct{ /* baseURL, apiKey — the child's choice; the surface below is pinned */ }
func newClient(t *testing.T, baseURL, apiKey string) *client
func (c *client) deploy(t, name, wasmPath, version string) (status int, defVersion string)
    // POST /api/definitions; version "" leaves it out (the stamp supplies it)
func (c *client) start(t, name string, input any, o startOpts) (status int, runID string, replay bool, body []byte)
    // startOpts{ idempotencyKey, concurrencyKey, entryPoint string } → Idempotency-Key header
func (c *client) get(t, runID) (status int, run runWire)      // GET /api/workflows/{id}
func (c *client) list(t) (status int, runs []runWire)         // GET /api/workflows
func (c *client) query(t, runID, key) (status int, value string)
func (c *client) signal(t, runID, signalName, payload string) (status int)
func (c *client) cancel(t, runID, reason string) (status int)
func (c *client) openapi(t) (status int, doc []byte)
func (c *client) waitForTerminal(t, runID, budget) runWire    // on timeout: last body + worker logTail
```

`startOpts` carries **no tenant field and needs none** — the key selects the tenant. Methods
return `(status int, …)` and never treat a non-2xx as success.

`runWire` carries only fields the #4877 document publishes (`status`, `result`, `error`,
`error_code`, `def_version`, `cancellation_requested`, `tenant_id`). `result` is a JSON string and
is unmarshalled twice.

**The default tenant key.** Define locally, without importing `engine`:

```go
const defaultTenantUUID = "00000000-0000-0000-0000-000000000000" // engine.DefaultTenantUUID (engine/store_interface.go:999), copied so the package imports no engine
```

The all-zeros tenant row is seeded by `migrations/*/002_defaults.sql` on every dialect, so a key
minted for it works everywhere. Scenario 1 uses `newClient(baseURL, mintKey(t, d,
defaultTenantUUID))`.

## Recorder — `recorder_test.go`

`httptest.Server` on 127.0.0.1 serving `POST /call/<service>/<op>`: per-op counters
`count(service, op) int` and per-op scripted responses `setOp(op string, status int, body string)`
(default 200). Reachable from the worker via `workerOpts.benchSvcURL` (`--bench-svc-url`); the
legacy egress guard exempts loopback, so no `admin.tenant_egress_allow` row is needed.

## Guards

- `no_engine_test.go` / `TestNoEngineImport`: `go list -deps -test .` names no
  `github.com/cleat-team/cleat/engine` (`-test` is load-bearing — the package is all `_test.go`, so
  plain `-deps` lists no test imports). Fail, never skip, if `go list` errors or prints nothing.
- `README.md` skeleton: what the suite is, how to run it per dialect, and the start of the
  not-covered list. **This child creates it; the final version is `cleat-4883-scenarios-hard`'s** —
  a consumed edge (hard depends on this child), so no parallel sibling ever edits it.

## Scenario 1 (the harness's proof)

`testdata/contractbasic` — entry `Result`, returns `{"value": <input.value>}` — and
`a_start_workflow_and_read_its_result_test.go` / `TestStartWorkflowAndReadItsResult`, looped
`t.Run(dialect)` over the pinned identifiers: `buildGuest(t, "testdata/contractbasic", 1)`;
deploy (201); start (201, non-empty id); `waitForTerminal`; status `done`; the `result` string
unmarshals to the input value. The client is the default-tenant key client above.

## CI

`Contract Suite` job in `.github/workflows/multi-db-ci.yml`, modelled on `Plugin Migrations`
(`multi-db-ci.yml:1024`), **and `scripts/ci-path-groups.py` is part of this change** — Lint runs
`python3 scripts/ci-path-groups.py --check`, and its `check_wiring` fails any job of
`multi-db-ci.yml` that is in none of `GROUP_JOBS`, `SHARDED`, `KEEP_ALWAYS`.

- Add `("multi-db-ci.yml", "contract-suite")` to `GROUP_JOBS["multidb"]` (the
  `test-plugin-migrations` shape). Do **not** put it in `KEEP_ALWAYS` — a kept-always job is
  forbidden classifier wiring by the same check.
- The job: `needs: [edit-gate]`, job-level
  `if: ${{ !cancelled() && needs.edit-gate.outputs.skip != 'true' }}`; **step 0 is the `Path
  classifier` step** (`id: ci_paths`, `env: CI_PATH_GROUP: multidb`) copied **verbatim** from the
  Plugin Migrations job — `scripts/ci-path-groups.py` compares the run text to its canonical
  `CLASSIFIER_RUN` and fails on any difference; every later step is gated
  `if: ${{ steps.ci_paths.outputs.run != 'false' }}` (the skip-budget step:
  `if: ${{ (always()) && steps.ci_paths.outputs.run != 'false' }}`). Steps: checkout, setup-go,
  wasmtime prepare (`bash scripts/wasmtime-archive.sh prepare`), then the test step
  `go test -count=1 -p 1 -timeout=<bound> -json -v ./tests/contractsuite 2>&1 | tee
  contract-report.json` and `scripts/check-skip-budget.sh multi-db/contract contract-report.json`.
- The timeout is a starting bound — say in the PR it is re-derived from the first green run's
  duration.
- Add the single `scripts/skip-baseline.txt` line for `skipDialect`
  (`tests/contractsuite<TAB>skipDialect<TAB>1`).
- Run locally before pushing: `python3 scripts/ci-path-groups.py --check` (clean),
  `scripts/check-ci-package-coverage.sh`, `scripts/check-workflow-guards.py`.
- Say in the PR body that `.github/workflows/multi-db-ci.yml` gained one job.

## Bookkeeping

`changelog.d/4883-black-box-contract-suite.md` (section: added). No `scripts/skip-ledger.d/`
fragment yet — the all-three job expects zero skips.

## Files

`tests/contractsuite/{harness_test.go, client_test.go, recorder_test.go, no_engine_test.go,
a_start_workflow_and_read_its_result_test.go, testdata/contractbasic/, README.md}`;
`.github/workflows/multi-db-ci.yml` (the one new job only); `scripts/ci-path-groups.py` (the one
GROUP_JOBS entry only); `scripts/skip-baseline.txt` (one line);
`changelog.d/4883-black-box-contract-suite.md`.

Off limits: `engine/`, `cmd/`, `cleat/`, `migrations/`, `deploy/`, the pin, `CHANGELOG.md`,
`scripts/skip-ledger.d/`, and every file another child owns (their contracts list them).

## Coupling

- `cleat-4883-scenarios-lifecycle`, `cleat-4883-scenarios-protocol`, `cleat-4883-scenarios-hard`:
  MEDIUM. One Go package, disjoint files — they only CALL this contract's helpers and add their
  own files; neither edits a file this child owns. Each must keep the package compiling (CI
  enforces it). Design the helpers, the client constructor, `startOpts`/`workerOpts` fields and
  the package rules exactly as listed here, so no sibling needs a harness edit: they were derived
  from what the ten scenarios need, and two review rounds found the gaps.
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
  Restores verified by content.
- PR: `Refs #4883`, `Refs #4930`, `Refs #4877` on their own lines, and an explicit closing
  statement the checker accepts (`Closes nothing.` — `scripts/check-closing-reference-declared.py`).
