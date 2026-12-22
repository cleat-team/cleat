# Contract: cleat#4193 S6c — migrate C# groups E, F, G and H to the conformance table

**Parent:** cleat-4193-s6-csharp-migrate

Base: `develop` after **cleat-4193-s6a-csharp-guest-leg** has merged. That child supplies the `hostcalls (csharp)` leg (`required`,
running the whole table), `OpTable["csharp"]` and the C# inventory. PR targets `develop`. Read the design's §3.2–3.6, §4, §6.1–6.6,
§7.5 and the §8 S6 row, the merged `tests/hostcalls/` tree, S6a's guest, and the owned files below.

## Scope

Move the behaviours of `tests/csharp/group_e_test.go`, `group_f_test.go`, `group_g_test.go` and `group_h_test.go` into the case
table. Retire a test, and its `Group<X>.cs` entry, only when the table has an equal or stronger row. This is 54 `func Test` today
(8 + 14 + 19 + 13); re-derive the set with `grep -n '^func Test' tests/csharp/group_[efgh]_test.go`.

- **E:** update dispatch, poll/complete-update, set-query-state, sleep as a dispatch point.
- **F:** send, schedule-invoke, cron create/list/delete.
- **G:** fetch, side-effect, run-detached.
- **H:** plugin-call, plugin-call-streaming, typed plugin calls.

Expected kept classes:

- **Fetch**, because `wit:fetch` is listed pending #5166.
- **The delete half of the cron cycle**, because `wit:durable-delete-cron` is listed pending #5176.
- **The typed-serializer tests and the request/reply envelope tests**, which are SDK-only.

`GroupDispatch.cs`, `GroupDefer.cs` and `Smoke.cs` are **not** owned: `wait_dispatch_test.go`, `defer_test.go` and the harness
tests use them, and they stay.

**Owned case files** (only these, in `tests/hostcalls/cases/`): durable-poll-update, durable-complete-update,
durable-register-update-handler, set-query-state, durable-sleep, durable-send, durable-schedule-invoke, durable-schedule-cron,
durable-list-crons, side-effect-recorded, durable-run-detached, plugin-call, plugin-call-streaming. The `.json` suffix is implied.
Do not touch an unrelated `na` entry in them: the expressibility task edits those.

Done when:

- every test in the four owned files has a trace row;
- every deleted test traces to a case id whose C# tuple passes;
- all legs and the aggregate pass on the PR;
- no Go or Python row changed.

## Rules every retirement follows

For each `func Test…` in the owned `group_<x>_test.go` files, the PR body's trace table has exactly one row. Each row is one of:

- **`retired → <case id>`**: an existing or newly added case asserts the same observables **equal or stronger**, and the C#
  tuple for that case passes on the `hostcalls (csharp)` leg. The observables are the value or shape, the effects (service,
  store, plugin writes), the suspension and the absence of later calls, the error code and its text, and the replay answer.
  The case must reach **the same public method and overload** as the retired entry. If the entry called a different overload
  (for example `Sleep(TimeSpan)` against the table's `SleepMs`), the row is not equal, and the test is kept.
- **`kept: <reason>`**: an SDK-only fact with no cross-SDK row. Examples are argument validation before the host, typed
  serializers, envelope unwrapping, and a call whose identity is `listed pending` (fetch #5166, delete-cron #5176). Also kept:
  any assertion the table cannot state without a schema or runner change, and anything C# departs on (with its known-failures
  row).
- **`retired after strengthening → <case id>`**: a new case row, or a stronger `want` on an existing row, in an **owned** case
  file. It passes on the go and python legs, and on every other leg that is `required` in the base's inventory when this
  merges, with **no new Go or Python known-failures row** and no change to their inventory. If another SDK fails it, do not add
  it: keep the C# test, and file the other SDK's departure as an issue if it is a defect.

Further rules for every retirement:

- **Entries.** Delete a `[CleatEntry]` from an owned `Group<X>.cs` only when no remaining file in `tests/` references its name.
  Check with `git grep -n '"<entry>"' -- tests/`. Delete a whole `Group<X>.cs` or `group_<x>_test.go` only when it is empty.
- **Helpers.** A helper in `tests/csharp/conformance_helpers_test.go` or `conformance_harness_test.go` is removed only when this
  child's own tree leaves it unused. Lint `unused` will say so. If the sibling migration child merged first, re-run lint on the
  rebased tree.
- **Citations.** Fix every citation of a deleted test or entry outside the design document, for example
  `packages/cleat-csharp/tests/Cleat.Tests/ATests.cs:9`. Find them with
  `git grep -n '<TestName>\|<entry>' -- ':!docs/design/cross-sdk-conformance.md'`. The design document is out of scope.
- **Mutation evidence (rule 6),** one per cited case id, not one per test. Temporarily break, in the C# SDK binding
  (`packages/cleat-csharp/src/Bindings/`), the behaviour the retired test protected. Show that the C# tuple for the cited case
  goes red **for that reason**, and that the retired test also went red before deletion. Restore, verify the restore by content
  (`git diff --exit-code` on the file), and re-run green.
  - Every new case row also gets its own mutation.
  - A mutation no case turns red is a finding: keep the test and say so.
  - Narrow these runs with the leg's case selection, never by editing the table.
- **Guest and runner.** This child does **not** edit the guest (`ConformanceScript*.cs`), `optable.go`, `runner/`, `guard/` or
  `inventory.json`. A behaviour that needs a new op or a runner feature is `kept: needs <what>`, named in Not done.
- **known-failures.json:** C# rows only, appended, each with exact `departures`, a filed `issue`, and an `abi_cite`. Search the
  tracker first. If filing is refused, escalate; never invent a number.

## Tests and safety

- **Run locally, as the workflow does:** all three legs (`CLEAT_HOSTCALLS_SDK=<sdk> CLEAT_REQUIRE_TOOLCHAINS=<sdk> go test
  -count=1 -json -timeout 30m ./tests/hostcalls/...`), the aggregate command from `hostcalls.yml`, and
  `CLEAT_REQUIRE_TOOLCHAINS=csharp go test -count=1 -json ./tests/csharp/...`.
  - Count test-level **and** package-level fail events, and read skip **names**.
  - Run the guard tests (`tests/hostcalls/guard`), `go vet`, lint, `scripts/check-doc-consistency.sh`, and the
    skip-baseline/ledger checks. A deleted test that a ledger or baseline line names gets that line removed.
  - Report anything unrun as UNMEASURED, with the reason.
- **Shared machine:** use `$TMPDIR`, docker names with a `$CLEW_SESSION` suffix, and remove everything you start. Never run
  `go clean -cache`.
- **PR:** `Refs #4193` on its own line; `Closes nothing.`; READY; `no-changelog: tests only`. The body has the summary, the
  complete trace table (every test in the owned files: retired, strengthened or kept), verification (the aggregate matrix, the
  mutation evidence, the filed issues), Deviations, and Not done. Trailers contiguous and last.

## Files

- `tests/csharp/group_{e,f,g,h}_test.go`.
- `packages/cleat-csharp/conformance/Group{E,F,G,H}.cs`.
- The owned case files above.
- `tests/hostcalls/known-failures.json` (C# rows only).
- `tests/csharp/conformance_helpers_test.go` and `conformance_harness_test.go`: only to remove a helper this child's tree leaves
  unused.
- Citation fixes outside the design document (comments only).
- `scripts/skip-baseline.txt` and `scripts/skip-ledger.d/`: only to remove a deleted test's line.

## Coupling

- **cleat-4193-s6a-csharp-guest-leg: TIGHT.** This child consumes its leg, op table and inventory (DAG edge).
- **cleat-4193-s6b-csharp-migrate-a-d-i: MEDIUM, and it runs beside this child.** The `Group*.cs` files, `group_*_test.go` files and
  case files are partitioned with no overlap. Three places are still shared:
  - `known-failures.json` C# rows: both append, and the coordinator unions them.
  - The two shared helper files: either child removes only what its own tree leaves unused; the second to merge re-runs lint
    on the rebased tree.
  - The single conformance component build: each deletes only its own `Group*.cs` entries.
