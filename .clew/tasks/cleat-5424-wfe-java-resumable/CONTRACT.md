# Contract: cleat-5424-wfe-java-resumable

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-foundation-python-plain` has merged. One PR, READY, branch `feature/cleat-5424-wfe-java-resumable`. The body says `Part of #5424` and never `Closes`.

## Consumes from the foundation

- the `pollingOps` entry `java: wait_for_event_resumable`;
- Java's plain identity, already a permanent departure (inventory plus `permanentFor`);
- the shared timeout issue number.

## Delivers

1. **Op-table row** in the Java block of `runner/optable.go`: `{Op: "wait_for_event_resumable", Method: "waitForEventMs"}`.
2. **Guest arm** in `tests/hostcalls/testdata/guests/java/src/main/java/com/cleat/hostcalls/ScriptGuest.java`:
   - Call `h.waitForEventMs(plugin, function, input, names, timeoutMs)`. READ: `HostCalls.java:1445-1480`. It dispatches updates first (`:1448`) and loops on code 9.
   - Map its `CleatResult<String>` to an outcome the way the guest's other `CleatResult` arms do.
   - Update the class comment at `ScriptGuest.java:39`, which says the wait has no arm.
   - `TestOpTableRowsAreTheGuestsArms` (`runner/optable_test.go:80`) must pass.
   - No plain arm: Java never dispatches `cleat_wait_for_event` (`HostCalls.java:274-283`), and the foundation recorded that as permanent.
3. **Inventory** (Java block):
   - `core:cleat_wait_for_event_resumable` becomes `covered`;
   - delete its `expected_unsupported` entry.
4. **Timeout departures.**
   - The resumable `wfer/*-timeout-core` halves state Go's pre-host refusal. Java's binding passes the timeout straight to the host (READ: `HostCalls.java:1445-1480`, no check), so the zero and negative tuples are expected to depart; the max tuple is UNMEASURED.
   - For each departing tuple, add a `known-failures.json` entry citing the shared issue. Java is tier 2 (`tiers.yaml:522`), so the entry needs no `abi_cite`.
   - Insert the entries immediately after the LAST python entry, before the first csharp entry.
   - Never edit the resumable case file. Never cite #5424.
   - With no issue number, escalate.

## Files

- `tests/hostcalls/runner/optable.go` (Java block)
- `tests/hostcalls/testdata/guests/java/src/main/java/com/cleat/hostcalls/ScriptGuest.java`
- `tests/hostcalls/inventory.json` (Java block)
- `tests/hostcalls/known-failures.json` (at the insertion point above)
- `crates/cleat-java/src/main/java/cleat/HostCalls.java`: only if a binding defect blocks the arm. Then it gets a `changelog.d/5424-java-*.md` fragment.
- **Not:** the case files, `templates.go` (except Java's own `pollingOps` line if disproved; state it as a finding), `guard/`.

## Coupling

- `cleat-5424-wfe-ts-resumable`: MEDIUM. Disjoint blocks, and `known-failures.json` insertion points differ (TypeScript appends at the end). They run side by side.
- `cleat-5424-wfe-rust-arms`: MEDIUM. Disjoint blocks, different insertion point (Rust inserts at the top).
- `cleat-5424-wfe-csharp-arms`: LOOSE.
- `cleat-5424-wfe-close`: consumes this child.

## Verification

- **Database.** None (`runner/doc.go:24`); no container.
- **Guard and runner tests.** `go test ./tests/hostcalls/... -count=1 -json`. Test and package fail events must both be 0.
- **Java leg (the real cell, the merge gate).**
  - Command: `CLEAT_HOSTCALLS_SDK=java CLEAT_REQUIRE_TOOLCHAINS=java go test -count=1 -json -timeout 60m ./tests/hostcalls/...`.
  - An earlier session measured Java engine tests failing on this host with TeaVM class version 70. If the local leg fails for that reason, report the local leg as UNMEASURED with the error line.
  - The merge gate is then CI's `hostcalls.yml` Java job (`:291-293`), with every resumable tuple passing or reading as its declared known failure.
- **Mutant.** Drop the arm: the resumable tuples read `unarmed` or fail. Restore, check by content, re-run green. If the local leg cannot run, push the mutant as a draft commit on the branch, record CI red, then revert. Only do this if the local leg is UNMEASURED.
- **Lint and changelog.** `make lint`, `make guards`, `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`, `python3 scripts/sdk-host-call-coverage.py --check`.

## Not in scope

- A Java plain arm (permanent, recorded by the foundation).
- Engine semantics.
- Other SDKs.
- The docs.

## PR body and safety

As the parent contract requires: per-claim status, commands with their result lines, the mutant, Deviations (Java plain is permanent, not covered), Not done, containers (none), public wording, `Signed-off-by:`, DISK-LOW, never merge on red.
