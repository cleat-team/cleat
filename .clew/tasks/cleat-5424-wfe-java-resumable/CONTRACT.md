# Contract: cleat-5424-wfe-java-resumable

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-foundation-python-rust` has merged. One PR, READY, branch `feature/cleat-5424-wfe-java-resumable`. The body says `Part of #5424` and never `Closes`.

Budget: about 1.5-2.5 h. Add CI time if the local Java leg cannot run.

## Consumes from the foundation

- The `pollingOps` entry `java: wait_for_event_resumable`.
- Java's plain identity, already a permanent departure: the inventory listing, `expected_unsupported`, `permanentFor` and the `NoArm` entry `wait_for_event`. Leave all four as they are.
- The shared timeout issue number. It is the `issue` of the foundation's Rust `wfer/*-timeout-core` entries in `known-failures.json` on `develop`:

      git show origin/develop:tests/hostcalls/known-failures.json | python3 -c 'import json,sys; print(sorted({e["issue"] for e in json.load(sys.stdin)["entries"] if e["sdk"]=="rust" and "-timeout-core" in e["case"]}))'

  - If it prints `[]`, Rust did not depart. If a Java tuple departs, search for the issue first (`gh issue list --search "wait-for-event timeout core" --state all`), and file one only if none exists.
  - If the token cannot create issues, escalate. Never invent a number.

## Delivers

1. **Op-table row** in the Java block of `runner/optable.go`: `{Op: "wait_for_event_resumable", Method: "waitForEventMs"}`.
2. **Guest arm** in `tests/hostcalls/testdata/guests/java/src/main/java/com/cleat/hostcalls/ScriptGuest.java`:
   - Call `h.waitForEventMs(plugin, function, input, names, timeoutMs)` (READ: `HostCalls.java:1445-1480`). It dispatches updates first (`:1448`) and loops on code 9.
   - Map its `CleatResult<String>` to an outcome the way the guest's other `CleatResult` arms do.
   - Update the class comment at `ScriptGuest.java:39`, which says the wait has no arm.
   - `TestOpTableRowsAreTheGuestsArms` (`runner/optable_test.go:80`) must pass.
   - No plain arm: Java's plain departure is permanent (Deviation D2).
3. **Inventory** (Java block):
   - `core:cleat_wait_for_event_resumable` becomes `covered`; delete its `expected_unsupported` entry.
   - Add `ambient.in_step` for `wait_for_event_resumable`: `@durable-complete-update`, with the pattern `(target code=9 (@durable-complete-update)*)* target`, following the Go and Python precedent. READ: with no handler registered, `wfer/update-inside-slice` completes the request with an error inside the step. If the Java run shows otherwise, omit the entry and say so.
4. **Timeout departures.**
   - The resumable `wfer/{zero,negative}-timeout-core` halves state Go's pre-host refusal. Java passes the timeout to the host unchecked (READ: `HostCalls.java:1445-1480`), so both tuples are expected to depart. `max` is UNMEASURED.
   - For each departing tuple, add a `known-failures.json` entry citing the shared issue. Java is tier 2 (`tiers.yaml:522`), so no `abi_cite`.
   - Insert the entries immediately after the LAST python entry, before the first csharp entry.
   - Never edit the resumable case file. Never cite #5424.

## Files

- `tests/hostcalls/runner/optable.go` (Java block)
- `tests/hostcalls/testdata/guests/java/src/main/java/com/cleat/hostcalls/ScriptGuest.java`
- `tests/hostcalls/inventory.json` (Java block)
- `tests/hostcalls/known-failures.json` (the insertion point above)
- `crates/cleat-java/src/main/java/cleat/HostCalls.java`: only if a binding defect blocks the arm. Then it gets a `changelog.d/5424-java-*.md` fragment and the defect is stated.
- **Not:**
  - the case files;
  - `templates.go`, except Java's own `pollingOps` line if the first run disproves it (state it as a finding);
  - `guard/`;
  - `NoArm`.

## Coupling

- `cleat-5424-wfe-csharp-arms`: MEDIUM.
  - Both edit `optable.go` and `inventory.json`, in disjoint SDK blocks.
  - In `known-failures.json`, Java inserts at about line 138 and C# at about line 229.
- `cleat-5424-wfe-ts-resumable`: MEDIUM. Disjoint blocks; TypeScript appends at the end of `known-failures.json`.
- `cleat-5424-wfe-close`: consumes this child.

## Verification

- **Database.** None (`runner/doc.go:24`); no container.
- **Guard and runner tests.** `go test ./tests/hostcalls/... -count=1 -json`. Test-level and package-level fail events must both be 0.
- **Java leg (the real cell, the merge gate).**
  - Command: `CLEAT_HOSTCALLS_SDK=java CLEAT_REQUIRE_TOOLCHAINS=java go test -count=1 -json -timeout 60m ./tests/hostcalls/...`.
  - An earlier session measured Java failing on this host with TeaVM class version 70. If that happens, the local leg is UNMEASURED, with the error line, and the merge gate is CI's `hostcalls.yml` Java job.
  - Every resumable tuple must pass, or read as its declared entry.
- **Mutant.** Drop the arm: the resumable tuples read `unarmed` or fail. Restore it, check the restore by content, and re-run green.
  - If the local leg cannot run, push the mutant as its own commit, record CI red on the Java job, and revert it with a new commit. Never force-push.
- **Lint and changelog.** `make lint`, `make guards`, `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`, `python3 scripts/sdk-host-call-coverage.py --check`.
- **Sacrifice order.** Nothing is dropped. The leg and the one mutant are the minimum.

## Not in scope

A Java plain arm (permanent); engine semantics; other SDKs; the docs.

## PR body and safety

- As the parent contract requires: per-claim status, each command with its result line, the mutant, Deviations (Java plain is permanent, D2), Not done, containers (none).
- Public wording. `Signed-off-by:`. Check DISK-LOW. Never merge on red.
