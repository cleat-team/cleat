# CONTRACT: cleat#3552 S5e-4: `X-Cleat-Schedules-Guarded: true` on both listings, under all three conditions

**Parent:** cleat-3552-s5e-guarded-schedule-routes-header

Branch `feature/cleat-3552-s5e4-schedules-guarded-header`. Changelog fragment `changelog.d/5143-s5e4-schedules-guarded-header.md`.

Read first:
- `docs/design/tenant-provisioning-api.md` step 1's *Rule* and the three conditions (around 1228-1243), (r1)/(r2) (around 1248-1262), and §10's never-marks legs and mutations (around 3486-3520);
- `docs/design/schedule-coverage-guard.md` (the task 5 row at :111, :117, and *Task 5 as built*, :150-162);
- `internal/schedulecoverage/gate.go` (`Acquire` :87, `Eligible` :143, `Recheck` :170, `Release` :193);
- `cmd/cleat-worker/schedule_coverage_admission.go`;
- `cmd/cleat-worker/a_schedule_listing_never_marks_test.go`.

**Consumes from `cleat-3552-s5e2-guarded-schedule-routes`:** the core co-location verdict on `apiServer` and the plugin's `plugin.Environment` verdict field. Together they make condition 1, *the worker serves that backend's guarded route*. It also consumes the served routes themselves.

## What this child delivers

1. **Gate plumbing (the gate's first production caller).**
   - Hoist `coverageGate` out of its block (`cmd/cleat-worker/main.go:2309-2320`, where it is built) and hand it to `apiServer` (built at `main.go:3134`) and to the plugin.
   - The plugin learns it from a new `plugin.Environment` field, for example `AcquireScheduleCoverage func(ctx context.Context) plugin.ScheduleCoverage`. `plugin.ScheduleCoverage` is a small interface (`Eligible() bool`, `Recheck(context.Context) bool`, `Release(context.Context)`), so `plugin` never exposes `internal/` types. The worker adapts `*schedulecoverage.Gate` to it. A nil field never marks.
   - Set the field on `pluginEnv` before plugin `Init` copies it (`main.go:2494`). READ: the gate is built before that copy.
   - Add the field to the guide's `type Environment struct` block (`plugin/environment_doc_drift_test.go`).
   - The boot readout (`logScheduleCoverageEligibility`) stays.
2. **The core listing** (`handleScheduleList`, `cmd/cleat-worker/server.go:3340`) sets the header only when all three conditions hold:
   - (1) the core verdict is true;
   - (2) the reply is a complete `200`;
   - (3) a gate exists and an `Eligibility` acquired **before** the list read reports `Eligible()`, and `Recheck(ctx)` returns true **after** the read completes, before the status is written. That is the generation interlock: a generation change during the read withholds.
   - `Release` runs on every path once the reply is written.
   - Every other path writes no header: error replies, MySQL (verdict false), sharded (verdict false, and the gate is `WithheldGate`), a nil gate, and an ineligible `Acquire` or a failed `Recheck`.
   - The inputs are those three and nothing else. No dialect, flag, validator or repository history.
3. **The plugin listing** (`handleList`, `plugins/scheduler/routes.go:143`): the same rule with the plugin's verdict and `AcquireScheduleCoverage`. S5p's `500` on a scan error or `rows.Err()` stays, and a `500` never carries the header.
4. **Stale prose fixed in the same PR** (CLAUDE.md, *fix the prose that describes it*): the comments at `main.go:2305-2308`, `schedule_coverage_admission.go:38-41` and `engine/schedule_coverage_predicate.go:16`, and `docs/design/schedule-coverage-guard.md`'s "nothing consults any of it yet" (:111, :152), written in the past tense with the date.
5. **Docs:** in `docs/operations/admin-api.md`, the header on both listings and what it does and does not promise (an observation of coverage, never proof of co-location for deletion, D-H). Add the response header in OpenAPI on `GET /api/schedules`, and wherever the plugin listing is documented.

## Tests

Each leg reads the reply's header directly. **Known-positive once per never-marks leg:** the same reply through a test-only wrapper that adds the header makes the leg fail.

| case | assertion |
|---|---|
| positive (PG, MS) | co-located worker (unsharded, no `--plugin-db`, scheduler linked) with the reference controller admitting, through D-I's existing fixtures in `schedule_coverage_admission_test.go`: both listings `200` **with** the header |
| interlock | the generation changes (or a mark lands) between `Acquire` and `Recheck`: both listings `200`, no header, and the permit is released (the controller's handle count returns to zero) |
| no gate | a co-located worker with no alias or token: both `200`, no header |
| wiring false, gate eligible (unit, a test gate double; core and plugin) | no header. In every shipped topology where the verdict is false the gate is already withheld or absent (`main.go:2311-2312`, the boot refusal at `schedule-coverage-guard.md:159`), so condition 1 never decides anything end to end. This unit leg is the only place it can be seen to (CLAUDE.md, *"a condition that never decides anything"*) |
| inspected worker beside an unverified peer (MS, runtime login) | W1 plus D2 holding an enabled `P` (read D2 first): W1's two listings `200 []`, no header |
| PostgreSQL never marks (`cleat_app`) | W1 on PG with no gate: `200 []`, no header |
| second active plugin database (PG) | (a) the design's fixture: co-located W1 with no gate, plus D2 holding an enabled `P` (read first): both `200 []`, no header. (b) W1 with `--plugin-db` naming D2: the plugin verdict is false, and the gate is `WithheldGate` for a split topology (boot refuses an admission token with `--plugin-db`, `schedule-coverage-guard.md:159`), so both `200`, no header |
| mixed version, legacy sharded worker on B (PG) | design §10's three fixtures (i)/(ii)/(iii): A's two listings `200 []`, no header |
| partial enumeration (no DB, `rows` double) | known-positive first with today's `continue` re-applied: `200 []`. (i) scan error → `500 {"error":"failed to list schedules"}`, no header; (ii) `Err()` after zero rows → same |
| MySQL | the core listing never marks |

Update D-I's tests that pin "eligible but unmarked" (READ: `TestCoverageReadErrorWithholdsBothHeaders`, `TestCoLocatedCoveragePredicateHoldsWhileListingsStayUnmarked`, `TestIncompleteOrUnwiredListingCannotMark`, all in `cmd/cleat-worker/schedule_coverage_admission_test.go`). The eligible state now shows the header. Every withholding assertion that is still true stays, and a test is renamed rather than deleted when its name stops being true.

Mutations, each on shipped code:
- (n1) the core handler writes the header on any complete `200` → the never-marks legs go red on the core route only;
- (n2) the plugin handler does the same → red on the plugin route only;
- (c4) restore the plugin list's `continue` → *partial enumeration* (i) red;
- (c5) drop the `rows.Err()` check → (ii) red;
- skip `Recheck` → *interlock* red;
- ignore the wiring verdict → *wiring false, gate eligible* red;
- derive condition 3 from the dialect (`dialect != mysql`) → *PostgreSQL never marks* red.

## Files

`cmd/cleat-worker/server.go` (`handleScheduleList` and the gate field only), `cmd/cleat-worker/main.go`, `cmd/cleat-worker/schedule_coverage_admission.go`, `cmd/cleat-worker/schedule_coverage_startup.go` (only if the hoist needs it), `cmd/cleat-worker/routes_core.go` (the listing op's response header), `cmd/cleat-worker/openapi.go`, `cmd/cleat-worker/openapi_components.go`, `cmd/cleat-worker/route_inventory_test.go`, `cmd/cleat-worker/a_schedule_listing_never_marks_test.go`, `cmd/cleat-worker/schedule_coverage_admission_test.go`, new `cmd/cleat-worker` tests, `plugin/plugin.go` (the new field and interface), `docs/contributor/plugins/plugin-developer-guide.md`, `plugins/scheduler/routes.go` (`handleList` only), scheduler tests, `engine/schedule_coverage_predicate.go` (the comment only), `docs/design/schedule-coverage-guard.md` (the status prose only), `docs/operations/admin-api.md` (the listing sections only), `docs/reference/openapi.md` (only if it lists headers), new `scripts/skip-ledger.d/*.tsv`, and the fragment.

## Coupling

- `cleat-3552-s5e2-guarded-schedule-routes`: TIGHT, consumed (edge).
- `cleat-3552-s5e1-key-incarnation`: LOOSE, reached through S5e-2.
- `cleat-3552-s5e3-cancel-guarded-incarnation`: MEDIUM. The shared files are `server.go` and `admin-api.md`, in disjoint functions and sections (see that contract). They run side by side, and the second to merge rebases.

## Not in this child

Guarded routes (S5e-2, S5e-3), the helper's use of the header (S5), and gate admission of guarded writes, the "generation binding … to later admission-dependent writes" of `schedule-coverage-guard.md:52`. TASK.md does not assign that, and the parent DAG flags it to the coordinator.

## Rules every child of this DAG follows

- **Base and preflight.** Branch from `origin/develop`. Before building, re-list `migrations/postgres` and `migrations/mssql` (MEASURED 2026-12-28 at `f89cb422a`: last are PG `035_a_tenant_has_a_drain_fence.sql`, MS `050_a_tenant_has_a_drain_fence.sql`) and the open PRs (MEASURED 2026-12-28, `gh pr list --state open`: none touches this DAG's files). Every `file:line` below was READ at `f89cb422a`; re-locate before citing, and every cite in the PR must exist at the pushed head. The design's own cites have drifted (it says `main.go:1822` for the `auth.TenantStore` wiring; it is `main.go:1915` at `f89cb422a`).
- **Tests per dialect, as the runtime role.** One ephemeral container at a time (`-p 127.0.0.1::<port>`, read the port back, name suffixed `$CLEW_SESSION`, removed with `docker rm -f -v` on every exit path; check `/Users/Shared/localssd/rcownie/DISK-LOW` and free disk first). Run each dialect with only that dialect's `CLEAT_TEST_*` DSN set. Connect as `cleat_app` on PostgreSQL and on SQL Server as a login whose user is in `cleat_app_role` and nothing else. Hand-SQL setup may use the owner if it says so. Read the skip NAMES with `go test -json` (CLAUDE.md, *Is this result real?*). Count package-level fails as well as test fails. Use `-p 1` across database-backed packages.
- **Skip-ledger.** Every test that can skip in a CI job gets its own `scripts/skip-ledger.d/<test-name>.tsv`, naming only its dialect, in the same commit and before the first push.
- **Mutations.** For every guard: break the code, see the named test go red FOR THE STATED REASON (not a compile error), restore, check the restore by content (`git diff` against the commit), run it green again. The PR gives each mutation, the test that went red and why. A mutation that no test turns red is reported as a finding.
- **Gates.** `gofmt -l` on touched files. Build and vet every module (CLAUDE.md, the `git ls-files '*go.mod'` loop). Run the targeted packages' tests, the migration chain tests, the OpenAPI/route-inventory/wire tests, and the repo's tree-scanning guards that Lint runs (`scripts/check-doc-consistency.sh`, the dead-exports guard, `scripts/check-skip-budget.sh`, `scripts/check-changelog-fragments.py`). Run `make wasmtime-archive` once per worktree. Build with CGO on.
- **Fail closed.** Each child's PR, merged alone on top of its parents, leaves every route either answering as before or refusing (`403`/`409`/`501`, nothing written). No drain becomes possible earlier than the design allows. None of the four touches the drained routes (S5c-2b). Reverting the four in reverse order restores the pre-S5e tree, which is the design's "revertable apart from the drained routes" property (`docs/design/tenant-provisioning-api.md` §10 S5e entry).
- **Labels.** Mark each claim MEASURED (with the date and the command), READ (`file:line`) or UNMEASURED (with what would measure it).
- **PR.** READY. `Refs #3552` and `Refs #5143` each on its own line. `Closes nothing.` The body has Summary, Verification (each command with its result line, per-dialect DSN runs, skips read), Deviations (or none), Not done, and Containers created (or none, and that each is gone). Add the `changelog.d/` fragment named below. Commits end with `Signed-off-by:` and the attribution trailer, contiguous and last. This agent clone has no hooks, so sign off by hand. The agent merges the PR, never on red. Shared machine: never `go clean -cache`/`-modcache` or prune; kill only PIDs you started; never print a credential.
