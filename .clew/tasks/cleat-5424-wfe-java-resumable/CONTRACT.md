# Contract: cleat-5424-wfe-java-resumable

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-foundation-python-rust` has merged. One PR, READY, branch `feature/cleat-5424-wfe-java-resumable`. The body says `Part of #5424` and never `Closes`.

Budget: about 1.5-2.5 h. Add CI time if the local Java leg cannot run.

## Consumes from the foundation

- The `pollingOps` entry `java: wait_for_event_resumable`.
- Java's plain identity, already recorded as a permanent departure: the inventory listing, `expected_unsupported`, `permanentFor` and the `NoArm` entry (both plain ops). Leave all four as they are.
- The shared timeout issue, which the foundation files. Find it by its exact title:

      gh issue list --search 'in:title "wait-for-event: core-ABI SDKs disagree with Go"' --state all --json number,title

  - Cross-check it against the `issue` of any Rust `wfer/*-timeout-core` entry in `git show origin/develop:tests/hostcalls/known-failures.json`.
  - If the search finds zero or several matches, escalate. **This child never files the shared issue**, and never invents a number.

## Delivers

1. **Op-table row** in the Java block of `runner/optable.go`: `{Op: "wait_for_event_resumable", Method: "waitForEventMs"}`.
2. **Guest arm** in `tests/hostcalls/testdata/guests/java/src/main/java/com/cleat/hostcalls/ScriptGuest.java`:
   - Call `h.waitForEventMs(plugin, function, input, names, timeoutMs)` (READ: `HostCalls.java:1445-1480`). It dispatches updates first (`:1448`) and loops on code 9.
   - Map its `CleatResult<String>` to an outcome the way the guest's other `CleatResult` arms do.
   - Update the class comment at `ScriptGuest.java:39`, which says the wait has no arm.
   - `TestOpTableRowsAreTheGuestsArms` (`runner/optable_test.go:80`) and `TestJavaOpTableRowsAreTheGuestsArms` (`:639`) must pass.
   - No plain arm: Java's plain departure is permanent (Deviation D2).
3. **Inventory** (the Java block). The listing rule (foundation §5; `guard/check.go:454,472`; design §7.5):
   - **If no tuple of `core:cleat_wait_for_event_resumable` departs**: `covered`, and its `expected_unsupported` entry deleted.
   - **Otherwise** (expected by READ, item 4): `listed`, with reason `pending: <what departs, measured> #<shared issue>`; the `expected_unsupported` entry **still** deleted, because a kept entry beside a dispatching arm is stale (`check.go:306-313`); and the item 4 entries added.
   - Add `ambient.in_step` for `wait_for_event_resumable`: `@durable-complete-update`, with the pattern `(target code=9 (@durable-complete-update)*)* target`, following the Go and Python precedent.
     - READ: with no handler registered, `wfer/update-inside-slice` completes the request with an error inside the step.
     - If the Java run shows otherwise, omit the entry and say so.
4. **Timeout departures.**
   - The resumable file's `wfer/{zero,negative}-timeout-core` halves state Go's pre-host refusal. Java passes the timeout to the host unchecked (READ: `HostCalls.java:1445-1480`), so both tuples are expected to depart. `max` is UNMEASURED.
   - For each departing tuple, add a `known-failures.json` entry citing the shared issue, copied from the observed run (design §7.5). Java is tier 2 (`tiers.yaml:522` lists go, python and typescript), so it needs no `abi_cite`.
   - Insert the entries immediately after the LAST python entry, before the first csharp entry.
   - Never edit the resumable case file. Never cite #5424.

## Files

- `tests/hostcalls/runner/optable.go` (the Java block)
- `tests/hostcalls/testdata/guests/java/src/main/java/com/cleat/hostcalls/ScriptGuest.java`
- `tests/hostcalls/inventory.json` (the Java block)
- `tests/hostcalls/known-failures.json` (the insertion point above)
- `crates/cleat-java/src/main/java/cleat/HostCalls.java`: only if a binding defect blocks the arm. Then add a `changelog.d/5424-java-*.md` fragment and state the defect.
- **Not:**
  - the case files;
  - `templates.go`, except Java's own `pollingOps` line if the first run disproves it (state that as a finding);
  - `guard/`;
  - `NoArm`.

## Coupling

- `cleat-5424-wfe-csharp-arms`: MEDIUM.
  - Both edit `optable.go` and `inventory.json`, in disjoint SDK blocks.
  - In `known-failures.json`, Java inserts at about line 138 and C# at about line 229.
- `cleat-5424-wfe-ts-resumable`: MEDIUM. The blocks are disjoint, and TypeScript does not edit `known-failures.json`.
- `cleat-5424-wfe-close`: consumes this child.

## Verification

- **Database.** None (`runner/doc.go:24`); no container.
- **Guard and runner tests.** Run `go test ./tests/hostcalls/... -count=1 -json`. Test-level and package-level fail events must both be 0.
- **Java leg (the real cell, and the merge gate).**
  - The command: `CLEAT_HOSTCALLS_SDK=java CLEAT_REQUIRE_TOOLCHAINS=java go test -count=1 -json -timeout 60m ./tests/hostcalls/...`.
  - An earlier session measured Java failing on this host with TeaVM class version 70. If that happens, the local leg is UNMEASURED, with the error line, and the merge gate is CI's `hostcalls.yml` Java job.
  - Every resumable tuple must pass or read as its declared entry, and the listing must follow item 3.
- **Mutant.** Drop the arm: the resumable tuples read `unarmed` or fail. Restore it, check the restore by content, and re-run green.
  - If the local leg cannot run, push the mutant as its own commit, record the Java job going red in CI, and revert it with a new commit. Never force-push.
- **Lint and changelog.** Run `make lint`, `make guards`, `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>` and `python3 scripts/sdk-host-call-coverage.py --check`.
- **Sacrifice order.** Nothing is dropped. The leg and the one mutant are the minimum.

## Not in scope

A Java plain arm (permanent); engine semantics; other SDKs; the docs.

## PR body and safety

- As the parent contract requires: per-claim status, each command with its result line, the mutant, the Deviations (D2; D4 if the identity stays listed), Not done, and containers (none).
- Public wording. `Signed-off-by:`. Check DISK-LOW. Never merge on red.
