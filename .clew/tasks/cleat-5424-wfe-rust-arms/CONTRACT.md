# Contract: cleat-5424-wfe-rust-arms

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-foundation-python-plain` has merged. One PR, READY, branch `feature/cleat-5424-wfe-rust-arms`. The body says `Part of #5424` and never `Closes`.

## Consumes from the foundation

- the `wait_for_event` op spec (its contract §1);
- `cases/durable-wait-for-event.json`;
- the `pollingOps` entries `rust: wait_for_event_resumable, wait_for_event`;
- the Rust plain `expected_unsupported` entry;
- the shared timeout issue number.

## Delivers

1. **Op-table rows** in the Rust block of `runner/optable.go`: `{Op: "wait_for_event_resumable", Method: "wait_for_event_ms"}` and `{Op: "wait_for_event", Method: "wait_for_event_ms"}`. Also correct the note at `optable.go:336` ("neither wait_for_event import has a Rust arm").
2. **Guest arms** in `tests/hostcalls/testdata/guests/rust/src/lib.rs`:
   - **Resumable.** Call `h.wait_for_event_ms(...)` at top level. Outside a handler it takes the resumable loop (READ: `host_calls.rs:1571-1592`).
   - **Plain.** Follow the foundation's handler-route spec:
     - register with `register_update_handler_fn` (`updates.rs:459`), whose closure calls `wait_for_event_ms`, with its result held in shared arm state;
     - then call `dispatch_updates` (`updates.rs:481`);
     - inside the handler `dispatch_is_inert()` is true (`updates.rs:194-196`), so the plain import is dispatched (`host_calls.rs:1593-1620`).
   - **Fallback.** Only if the handler route cannot be made to run, use `set_external_dispatch(true)` (`updates.rs:181`) around a direct call. State which route and why. The fallback's trace has no poll or completion, so it may need a core split (item 3).
3. **The plain case file.**
   - Rust is the first core SDK to measure it.
   - If a case departs for an ABI reason, you may turn it into an `only_abi` split pair in `cases/durable-wait-for-event.json`. You are the only sibling allowed to edit that file.
   - The component half keeps Python's measured `want`.
   - Every required outcome must still be credited on both ABIs (`guard/cases.go:103-111`).
4. **Inventory** (`inventory.json`, Rust block):
   - `core:cleat_wait_for_event` and `core:cleat_wait_for_event_resumable` become `covered`;
   - delete both `expected_unsupported` entries.
5. **Timeout departures.**
   - The resumable `wfer/*-timeout-core` halves state Go's pre-host refusal, and Rust has no such check (READ: `host_calls.rs:1563-1575`).
   - For each Rust tuple that departs, add a `known-failures.json` entry citing the shared issue. Rust is tier 2, so the entry needs an issue and no `abi_cite` (`guard/ledger.go:150`).
   - Insert the entries at the TOP of `entries`, so siblings' insertions do not abut.
   - Never cite #5424 there; it closes.
   - Never edit `durable-wait-for-event-resumable.json`.
   - If no issue number is available yet, stop and escalate. Do not invent one.

## Files

- `tests/hostcalls/runner/optable.go` (Rust block only)
- `tests/hostcalls/testdata/guests/rust/src/lib.rs`
- `tests/hostcalls/cases/durable-wait-for-event.json` (splits only)
- `tests/hostcalls/inventory.json` (Rust block)
- `tests/hostcalls/known-failures.json` (top of `entries`)
- `tests/hostcalls/runner/templates.go`: only the Rust `pollingOps` line, and only if the first run disproves the foundation's READ entry. Say so as a finding.
- `crates/cleat-sdk/src/host_calls.rs`: only if a binding defect blocks the arm. Then it gets a `changelog.d/5424-rust-*.md` fragment, and the defect is stated.

## Coupling

- `cleat-5424-wfe-csharp-arms`: MEDIUM.
  - Both edit `optable.go` and `inventory.json`, but only their own SDK blocks, many lines apart.
  - `known-failures.json` insertion points differ (C# inserts after its first existing entry).
  - The C# child may not edit the plain case file.
  - So the two run side by side.
- `cleat-5424-wfe-java-resumable`, `cleat-5424-wfe-ts-resumable`: MEDIUM, for the same reasons. Java inserts between the python and csharp blocks; TypeScript at the end.
- `cleat-5424-wfe-close`: consumes this child.

## Verification

- **Database.** None (`runner/doc.go:24`); no container.
- **Guard and runner tests.** `go test ./tests/hostcalls/... -count=1 -json`. Test and package fail events must both be 0.
- **Rust leg (the real cell, the merge gate).** `CLEAT_HOSTCALLS_SDK=rust CLEAT_REQUIRE_TOOLCHAINS=rust go test -count=1 -json -timeout 60m ./tests/hostcalls/...`. Every plain and resumable tuple must pass, except declared known failures, each of which reads as its entry states.
- **Rust SDK tests.** Run `cargo test -p cleat-sdk` only if `crates/` was touched.
- **Mutants.** Each is red for the stated reason, then restored and checked by content and by a green re-run.
  - Drop the resumable arm: its tuples read `unarmed` or fail.
  - Make the plain handler skip the wait: the plain outcome departs.
- **Lint and changelog.** `make lint`, `make guards`, `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`, `python3 scripts/sdk-host-call-coverage.py --check`.
- **Sacrifice order.** At 90 min of verification, drop the second mutant and keep one. Never drop the Rust leg or the guard tests.

## Not in scope

- The engine's wait semantics.
- Other SDKs.
- The docs (the closer child).

## PR body and safety

As the parent contract requires:

- per-claim READ/MEASURED/UNMEASURED, commands with their result lines, the mutants, Deviations, Not done, containers (none);
- public wording;
- `Signed-off-by:` trailers;
- check DISK-LOW;
- never merge on red.
