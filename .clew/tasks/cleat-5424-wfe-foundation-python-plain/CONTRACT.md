# Contract: cleat-5424-wfe-foundation-python-plain

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`. One PR to `develop`, READY, branch `feature/cleat-5424-wfe-foundation-python-plain`. The PR body says `Part of #5424` and must not write `Closes #5424`: the closer child carries that. (Deviation from the parent's single branch name: the parent allows a per-SDK split, and each PR needs a branch of its own.)

Status labels: READ = read from code at `2eee868f4`; MEASURED = run; UNMEASURED = not run, with what would settle it.

## What this child delivers

The shared foundation for every wait-for-event arm, plus Python's plain arm. After it merges, `durable-wait-for-event` is a `required` row with a case file, and Python measures it.

### 1. The `wait_for_event` op (the plain wait). Specified once here; Rust and C# implement the same arm.

- **Args.** The resumable op's five args (`plugin`, `function`, `input`, `names`, `timeout_ms`, as `cases/durable-wait-for-event-resumable.json` spells them), plus `update`, the update name the handler is registered under (default `"wfe"`).
- **Arm, in order.**
  1. Register an update handler named `update`. Its body calls the SDK's millisecond wait-for-event method with the step's args and stores the result or the failure in arm-local state. It re-raises the SDK's suspension signal unchanged.
  2. Call the SDK's public update dispatch.
  3. The step outcome is then one of:
     - the stored event as `ok`, in the same value shape as the resumable op's outcome;
     - `raised` with the failure text;
     - a guest error naming the cause, if the handler never ran (no pending update was delivered). Never `ok` in that case.
- **The update.** The case seeds it through `host.script.updates` with the `update` store. READ: `runner/leg.go:332-336`; the precedent is `cases/durable-poll-update.json:45`.
- **Python mechanism.**
  - The method is `HostCalls.register_update_handler`, with a closure in place of today's no-op lambda (`workflow.py:452-455`), followed by `HostCalls.dispatch_updates` (`host_calls.py:3170`).
  - The handler runs with `_dispatching_updates = True` (`:3202`), so `wait_for_event_ms` takes the plain branch (`:2913-2928`).
  - The earlier limitation was the guest, not the SDK: the guest registered only a no-op lambda. State this in the PR.
- **Op-table row.** Python gets `{Op: "wait_for_event", Method: "wait_for_event_ms"}` in its block of `runner/optable.go`. Sharing a method between two ops is precedented: Go's `call` and `service` both name `DurableCall`.

### 2. `tests/hostcalls/cases/durable-wait-for-event.json` (new)

- **Class and floor.** Class K2. Declare every floor ID (`guard/cases.go:19`) in `requires`, or in `na` with a reason of at least 16 characters (`cases.go:43-55`). Each `na` says what it rests on (READ or MEASURED).
- **D0.refused.** The d_slot `D0.refused` (`calls.json:427`) must be required (`cases.go:57-59`). It must also be credited by a case that applies on BOTH ABIs (`cases.go:103-111`). A case with no `only_abi` applies on both, so write the D0 case without one. If Rust later finds that core differs, the Rust child splits it.
- **Minimum cases.** The plain analogues of:
  - `wfer/claimed`: S.value, R.recorded;
  - a refusal or validation case;
  - `wfer/defer-scaffold`: D0.refused.
  Add any further floor ID the handler route reaches.
- **The trace.** State it as measured on Python. The arm's own update poll is tolerated through `pollingOps` (§4), so `want.trace` does not state it.
- **Status of the open questions.** The trace shape inside the handler, and whether a handler-nested wait can suspend and wake, are both UNMEASURED. The first Python run settles them.

### 3. Call table and guard

- `calls.json:422-429`: set the row's `cases` to `"required"`.
- `guard/check_test.go`:
  - Move `durable-wait-for-event` from `pendingK2` (`:56-58`) into `writtenK2`.
  - Reword the comments at `:44-45` and the message at `:94`.
  - With `pendingK2` empty, either delete the map and its switch arm, or keep it empty with a one-line comment. Say which.
  - The #5424 exception is removed here.
- `guard/promotion_test.go:108-110`: reword the comment. The blocked tier-1 control is now Python's three #5185 entries.
  - The tier-1 languages are go, python and typescript (`tiers.yaml:522`).
  - TypeScript stays blocked on its two #4193 entries.
  - Confirm the test stays green unmodified. Only the comment changes.

### 4. Shared runner tables, written once so the SDK children do not meet in `templates.go`

`runner/templates.go` `pollingOps` (`:493-498`):

- Add `wait_for_event_resumable` to `java`, `csharp`, `rust` and `typescript`. Each is READ from the binding's dispatch point:
  - Java: `HostCalls.java:1448` `dispatchUpdates();`
  - C#: `HostCalls.Wait.cs:74` `DispatchUpdates();`
  - Rust: `host_calls.rs:1571` `self.dispatch_updates();`
  - TypeScript: `groups/plugins.ts:167` `return dispatchThen(`
- Add `wait_for_event` to `python`, `rust` and `csharp`. The arm itself dispatches updates inside its bracket.
- Rewrite the comment block (`:462-488`), including the stale C# sentence (`:478-479`) and Rust's `(:1090 is wait_for_event_ms, no tuples.)` (`:481`).
- No SDK has an arm for these ops yet, so the entries change no tuple today. Each SDK's first run confirms its entry.

`runner/optable.go`: insert one blank line between the TypeScript `NoArm` entry (`:415`) and the C# comment that follows (`:416`). The TypeScript and C# children then delete their entries without abutting hunks. No other edit to `NoArm`.

### 5. Inventory (`tests/hostcalls/inventory.json`)

- **Python.** `wit:durable-wait-for-event` becomes `covered`.
- **Java and TypeScript: plain is a permanent departure.** Neither binding ever dispatches the import:
  - Java's `cleatWaitForEventRaw` is a private native that nothing calls (`HostCalls.java:274-283`).
  - TypeScript's `__cleat_wait_for_event` is declared and never called (`groups/plugins.ts:13-23`).

  This is the same shape as Go's #5181 departure. For `core:cleat_wait_for_event` on each:
  - an identity `listed` with a `permanent:` reason;
  - an identical `expected_unsupported` reason (`guard/check.go:211-228`);
  - a `permanentFor` entry in `guard/check.go`, whose cite line carries `cleat_wait_for_event` (`check.go:73-83`). Prefer a line that changes the day the binding starts dispatching the import.

  The PR states this as a Deviation from the task text ("plain and resumable" on Java and TypeScript).
- **Rust and C#.** `core:cleat_wait_for_event` (Rust) and `wit:durable-wait-for-event` (C#) stay `listed pending … #5424`, reworded: the row is now measured on Python, and the SDK has no arm yet. Add an `expected_unsupported` entry pending on the same issue (`check.go:232`).
  - This is needed because `ExpectedSet` adds the tuples of every required row, whatever the listing says (`guard/expected.go:72-112`).
- **Go.** The plain listing is unchanged.
- **Declared-unsupported tuples must read `unsupported`.** Go's plain tuples have never run, because until now the row had no cases. A declared `unsupported` tuple must not read `unarmed` (UNMEASURED) or "X did not enter the host" (a failure).
  - The mechanism is `NoArm` plus `ArmImports` (`optable.go:383-420`). TypeScript links the whole runtime, so its import set carries `cleat_wait_for_event` whatever the guest calls. Go pairs the two imports (`wasm/usage.go`).
  - If the Go, Java or TypeScript leg reads otherwise, add `wait_for_event` to that SDK's `NoArm` list, with its reason in the comment, and say which SDKs needed it.
  - The TypeScript child then edits the same `NoArm` line after this child has merged, which is sequential and conflict-free.

### 6. The shared timeout issue (consumed by the Rust, Java and TypeScript children)

The resumable file's core halves state GO's pre-host refusal:

- `wfer/zero-timeout-core` and `wfer/negative-timeout-core`: "rounds to 0ms", with empty brackets.
- `wfer/max-timeout-core`: saturates and suspends.

READ: the other core bindings do not refuse this way.

- Rust's `wait_for_event_ms` has no timeout check (`host_calls.rs:1563-1575`).
- Java's has none either (`HostCalls.java:1445-1480`).
- TypeScript refuses a negative timeout with its own text (`groups/plugins.ts:162`) and dispatches a zero one.

So those tuples will likely depart on Rust, Java and TypeScript. Before this PR merges:

1. File one issue: "wait-for-event: SDKs on the core ABI disagree on a non-positive or maximal timeout".
2. Record its number in the PR body.
3. If the token cannot create issues, say so in the reply for the coordinator to file. The SDK children need the number.

Do not edit the resumable case file.

## Files

- `tests/hostcalls/runner/optable.go` (Python block; one blank line in `NoArm`)
- `tests/hostcalls/runner/templates.go` (`pollingOps` and its comment)
- `tests/hostcalls/runner/leg.go` and `tests/hostcalls/runner/wake.go`, only if the handler-route arm needs runner support. Name the change.
- `tests/hostcalls/testdata/guests/python/workflow.py`
- `tests/hostcalls/cases/durable-wait-for-event.json` (new)
- `tests/hostcalls/calls.json` (the one row)
- `tests/hostcalls/inventory.json` (Python; the Java and TypeScript plain identities; the Rust and C# plain `expected_unsupported` entries)
- `tests/hostcalls/guard/check_test.go`, `tests/hostcalls/guard/check.go` (`permanentFor`), `tests/hostcalls/guard/promotion_test.go` (comment), and other `tests/hostcalls/guard/*_test.go` only where a fixture names the pending row
- **Not:** `docs/` (the closer child), the resumable case file, any SDK binding, `known-failures.json`

## Coupling

- `cleat-5424-wfe-rust-arms`: TIGHT. It consumes the op spec, the case file and `pollingOps`. Edge A → it.
- `cleat-5424-wfe-csharp-arms`: TIGHT. Same, via an edge.
- `cleat-5424-wfe-java-resumable`: MEDIUM. It consumes `pollingOps`, the Java inventory shape and the issue number. Edge.
- `cleat-5424-wfe-ts-resumable`: MEDIUM. Same, plus the `NoArm` separator. Edge.
- `cleat-5424-wfe-close`: LOOSE, via the SDK children.

## Verification (each with its result line in the PR)

- **Database.** The suite uses none (`runner/doc.go:24`: in-memory fakes, no DSN). No dialect applies and no container is started. Say so.
- **Guard and runner tests.**
  - Run `go test ./tests/hostcalls/... -count=1 -json`.
  - Test-level fail events and package-level fail events must both be 0.
  - Read the skip names.
- **Python leg (the real measurement cell).**
  - Command: `CLEAT_HOSTCALLS_SDK=python CLEAT_REQUIRE_TOOLCHAINS=python go test -count=1 -json -timeout 60m ./tests/hostcalls/...`, with the Python 3.12 venv carrying componentize-py.
  - Every `durable-wait-for-event` tuple must `pass`.
  - This is the gate: without it the PR does not merge.
- **Go leg.** Its plain tuples read `unsupported` (declared permanent), and nothing else changes.
- **Java, TypeScript, Rust and C# legs.** The plain tuples read `unsupported` (declared) and nothing else changes.
  - Share one `CLEAT_HOSTCALLS_INVOCATION` across the legs for the aggregate.
  - A leg that cannot run on this host is UNMEASURED, with the reason. For example, Java's TeaVM fails here with class version 70 (measured by an earlier session). CI's `hostcalls.yml` jobs then arbitrate.
- **Mutants.** Each goes red for the stated reason, then is restored and the restore is verified by content and by a green re-run.
  - M1: the Python handler returns without calling the wait. The plain tuples go red on the outcome or the trace, not on a build error.
  - M2: revert the `check_test.go` move. The guard goes red with the message at `:88` or `:94`.
  - M3: delete Java's `permanentFor` entry. The guard names "permanent is not a recorded departure".
- **Lint and guards.**
  - `make lint` and `make guards`. `scripts/lint.sh` and `scripts/check-changelog.sh` do not exist in the tree (READ); say so in the PR.
  - `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`. This PR touches tests only, so it needs no fragment (CLAUDE.md rule 2).
  - `python3 scripts/sdk-host-call-coverage.py --check`. Run `--update` only if `--check` reports a difference this change caused, and say which.
- **Estimate and sacrifice order.**
  - One leg took 10.5 min on an idle host and more than 30 min at load 100+ (MEASURED by an earlier session on the C# leg; no per-leg figure for the others, which is an assumption). Six legs are therefore about 1 to 3 h.
  - At 2 h into verification, drop the local Java, TypeScript, Rust and C# legs in that order, and lean on CI for them.
  - Never drop the Python leg, the Go leg, or the guard tests.

## Not in scope

- The wait semantics in `engine/`.
- #5181's Go departure.
- #5185's child awaits.
- Rust, C#, Java and TypeScript arms.
- `docs/design/cross-sdk-conformance.md`.

## PR body and safety

- Per-SDK change, each command with its result line, READ/MEASURED/UNMEASURED per claim, the mutants, Deviations, Not done, containers (none).
- Public wording only (CLAUDE.md rule 4). No credential in a test, a log or the body.
- Commits end with `Signed-off-by:` and the stated trailers, contiguous and last. The agent clone has no hooks, so sign off by hand.
- Check `/Users/Shared/localssd/rcownie/DISK-LOW` before legs.
- Never clean shared caches. Never merge on red.
