# Contract: cleat-5424-wfe-foundation-python-rust

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`. One PR to `develop`, READY, branch `feature/cleat-5424-wfe-foundation-python-rust`. The body says `Part of #5424`, never `Closes #5424` (the closer carries it).

Labels: READ = read from code at `2eee868f4`; MEASURED = run; UNMEASURED = not run, with what would settle it.

Budget: about 4-6 h of agent time, most of it legs. See *Estimate* below.

## Why this node is larger than a foundation usually is

The plain row becomes `required` here. `guard/cases.go:103-111` wants every required outcome credited on both ABIs. Round 1 of review showed that a case file measured on one ABI only cannot be trusted to hold on the other. So this node measures the new case file on **Python (component) and Rust (core)** before any sibling builds on it. Rust was a separate child in the last plan; it is folded in here.

## 1. The `wait_for_event` op: one op, two routes

**Args.**
- The resumable op's five: `plugin`, `function`, `input`, `names`, `timeout_ms`, spelled as `cases/durable-wait-for-event-resumable.json` spells them.
- `via`: `"inert"` (the default) or `"handler"`.
- `update`: the update name, used only by `via: "handler"`. Default `"wfe"`.

**Route `inert`.** The arm puts the binding into the state a running update handler puts it in, calls the SDK's millisecond wait-for-event method, and restores the state on every exit path, a suspension included.
- The binding then takes its existing in-handler branch: the same import, the same arguments, and no update poll.
- Python:
  - save `h._dispatching_updates`, set it `True`, call `wait_for_event_ms`, restore it in `finally`;
  - READ: the flag is set by `dispatch_updates` at `host_calls.py:3202`, it makes `dispatch_updates` return at once (`:3195`), and it selects the plain branch (`:2913-2929`).
- Rust:
  - `cleat_sdk::updates::set_external_dispatch(true)`, then `h.wait_for_event_ms(...)`, then `set_external_dispatch(false)`;
  - READ: it is public and `#[doc(hidden)]` (`updates.rs:181`) and used by `crates/cleat-js-plugin/src/groups/updates.rs:30`;
  - `dispatch_is_inert()` (`:194-196`) then makes `dispatch_updates` a no-op and `wait_for_event_ms` take the plain branch (`host_calls.rs:1593-1620`).
  - The import is already declared (`host_calls.rs:219`). TASK.md's "Rust's missing `wait_for_event` import" is stale: only the dispatch was gated, so no binding is added.
- The suspension signal (Python `SuspendSentinel`, Rust's stop result) propagates out of the arm unchanged, exactly as the resumable op's arm propagates it.

**Why `inert` exists, and why it is not a weakened d0 check (READ).**
- The `d0` mode runs the case's X under `engine.WithDeferPhase()` (`runner/leg.go:800-809,863`), where `stopBeforeNewWork()` is true (`engine/durablecalls.go:51-57`).
- In that state `poll_update` refuses when an update store exists (`engine/updater.go:126`) and answers nothing when none does. So no handler runs in a defer segment, and the handler route cannot reach the plain import there on any SDK.
- The inert route reaches the same import through the same binding branch, with the same flag value the handler route would have set.
- The d0 template (`runner/d0.go:39-55`: `1 wait_for_event stop`, then `drain host`), `CompareD0` and the guard are all **unchanged**. Only the guest's route to X differs.
- State this in the PR as the mechanism, with these cites.

**Route `handler`** (the real-world route; the parent contract's "scripted handler that actually waits"):
1. Register an update handler named `update` whose body calls the millisecond wait-for-event method with the step's args and stores the result, or the failure, in arm-local state.
   - Python: `register_update_handler` with a closure, in place of the no-op lambda at `workflow.py:452-455`.
   - Rust: `register_update_handler_fn` (`updates.rs:459`).
2. Call the SDK's public update dispatch: Python `dispatch_updates` (`host_calls.py:3170`), Rust `dispatch_updates` (`updates.rs:481`).
3. The step outcome is one of:
   - the stored event as `ok`, in the resumable op's value shape;
   - `raised` with the stored failure text;
   - a guest error naming the cause if the handler never ran. Never `ok` in that case.
- **A plain wait that suspends inside a handler is NOT a case, by design.** The three SDKs disagree on it, and the disagreement is their handler semantics, not this import's:
  - Python's `_serve_update` catches it as an `Exception` and fails the update (`host_calls.py:327,3278-3286`);
  - Rust completes the update with an error (`updates.rs:540-566`);
  - C# propagates it and completes nothing (`UpdateDispatch.cs:190-193`).
  
  So the handler case uses the `plugin` store, whose first claim finds the event. If a suspension does escape dispatch (C#), the arm propagates it.
- The earlier limitation was the guest, not the SDK: the guest only ever registered a no-op lambda. Say so in the PR.

**Op-table rows** (`runner/optable.go`):
- Python `{Op: "wait_for_event", Method: "wait_for_event_ms"}`.
- Rust `{Op: "wait_for_event", Method: "wait_for_event_ms"}` and `{Op: "wait_for_event_resumable", Method: "wait_for_event_ms"}`.
- Correct Rust's note at `:336`. Precedent for one method serving two ops: Go's `call`/`service`.

**Rust resumable arm**: a top-level `h.wait_for_event_ms(...)`, which takes the resumable loop outside a handler (READ: `host_calls.rs:1571-1592`).

## 2. `tests/hostcalls/cases/durable-wait-for-event.json` (new)

Class K2. Every floor ID (`guard/cases.go:19`) goes in `requires`, or in `na` with a reason of at least 16 characters saying what it rests on.

**Credits** (each a case with no `only_abi` unless marked; the `via` is given per case):

| case | via | credits |
|---|---|---|
| `wfe/claimed` | inert | S.value, R.recorded |
| `wfe/suspend-then-wake` (claim-late; plain never interrupts, so no `I.*`) | inert | U.wait, R.wake |
| `wfe/defer-scaffold` (stores `claim-late` only, as `wfer/defer-scaffold`) | inert | D0.refused, D1.stop, D1.wake, D2.continue |
| `wfe/no-registry` | inert | N.no-store (and F.code0 if it holds on both ABIs) |
| `wfe/empty-plugin`, `wfe/empty-function` | inert | V.plugin, V.function |
| `wfe/zero-timeout`, `wfe/negative-timeout` | inert | L.timeout.zero, L.timeout.neg (see below) |
| `wfe/max-timeout-core` / `-component` split | inert | L.timeout.max |
| `wfe/wrapped-timeout-refused` (component-only, 2^63) | inert | L.timeout.wrap |
| `wfe/in-handler` (update store, `host.script.updates` seeds `wfe` as `cases/durable-poll-update.json:45` does; plugin store) | handler | `S.in-handler`, a new outcome in `requires` |

- **`S.in-handler`.**
  - Required, so the handler route is a named outcome rather than a side case.
  - An `S.` ID takes the fresh and replay modes (`guard/modes.go:24-26`), so the case needs a `replay` block.
  - Replaying the handler route is UNMEASURED; the first Python run settles it. If the replay diverges for handler-semantics reasons, stop and escalate with the tuple. Do not drop the credit.
- **`na`, each READ.**
  - `V.input`, `V.names`, `V.timeout-ms`: reasons as in the resumable file.
  - `V.deadline-ms`, `V.start-attempt`: not params of the plain WIT, so they are not declared.
  - `I.*`: not floor IDs, and the plain import never answers code 9, so they are not declared.
- **Codes.** Follow the resumable file's treatment, re-derived for what both ABIs measure.
- **Timeouts.**
  - Zero and negative are expected to dispatch on Python, Rust and C# alike, and the host answers a timeout:
    - Python: the binding validates only unlimited and over-100-year values;
    - Rust: no check (`host_calls.rs:1593-1620`);
    - C#: `<= 0 → 0`, then dispatch (`HostCalls.Wait.cs:73`).
    
    So one unsplit case each, IF both legs agree on the text. If the host's message carries the raw value (for example `-1ms` against `0ms`), split into an `only_abi` pair with both halves measured.
  - Max: Python refuses above 100 years before any dispatch. Rust passes `i64::MAX` unchecked, and the host saturates a deadline past 2^63-1 (`ABI.md:2367`; `beginWaitForEvent`, `engine/wait_deadline_carry.go:476`), so it is expected to suspend on its first slice (READ). Hence the split, READ and measured here.
- **Traces.**
  - The inert route has no poll.
  - The handler route's bracket is `0 wait_for_event/@durable-register-update-handler`, the poll (tolerated, §4), `0 wait_for_event`, `0 wait_for_event/@durable-complete-update`, then possibly a second empty poll (tolerated).
  - The roles resolve per ABI through `ResolveSequence` (`guard/tokens.go:167-191`). Without the §5 `in_step` entries they read `<p> !<identity>` (`guard/tokens.go:122-134`).
  - Write every `want` from the Python and Rust runs. A case whose halves the two legs cannot share becomes an `only_abi` pair, with both halves measured here.

## 3. Call table and guard

- `calls.json:422-429`: set `cases` to `"required"`. Keep the d_slot as it is (`D0.refused`, inline, `engine/wait_for_event.go:139`), which is now reachable through the inert route.
- `guard/check_test.go`:
  - move `durable-wait-for-event` from `pendingK2` (`:56-58`) to `writtenK2`;
  - reword `:44-45` and `:94`;
  - delete the now-empty `pendingK2` and its switch arm, or keep it empty with a one-line comment, and say which. The #5424 exception goes.
- `guard/promotion_test.go:108-110`: comment only.
  - Python stays the pending-clause control on its #5185 identities.
  - TypeScript stays blocked on `core:cleat_wait_for_event_resumable` (#5424). Its #4193 rows are K5, which the pending clause skips (`guard/promotion.go:176-178`). Round 1 said TypeScript "stays blocked on its two #4193 entries"; that was wrong.
  - Confirm the test stays green unmodified.
- `guard/check.go` `permanentFor`:
  - add `core:cleat_wait_for_event` for java and for typescript, each citing a line that carries the export name (`check.go:73-83`);
  - Java: the `cleat#4539` comment or `@Import` line at `HostCalls.java:272-274`;
  - TypeScript: `groups/plugins.ts:13-17`.

## 4. Runner tables, written once

- `runner/templates.go` `pollingOps` (`:493-498`):
  - add `wait_for_event_resumable` to java, csharp, rust and typescript. Dispatch points, READ: `HostCalls.java:1448`, `HostCalls.Wait.cs:74`, `host_calls.rs:1571`, `groups/plugins.ts:167`;
  - add `wait_for_event` to python, rust and csharp (the handler route's dispatch);
  - rewrite the comment block (`:462-488`), including the stale C# sentence (`:478-479`) and Rust's `(:1090 …)`.
- `runner/templates.go` `stopWordInADeferDrain` (`:116-122`): add `wait_for_event` with the resumable entry's cite.
  - READ: both imports run `waitForEventLoop`, which returns the sentinel once the session is suspended (`engine/wait_for_event.go:122-139` and the `:253-266` the entry cites).
  - This is a table derived from the engine, not edited to match a run. If the g1 or h run disagrees, stop and file.
- `runner/optable.go` `NoArm` (`:397-420`). Add `wait_for_event` for every SDK that has no arm, and add a fourth reason to the doc comment ("the binding never dispatches the import: a recorded permanent departure").
  - **go**: permanent. Go imports both hooks (`wasm/usage.go`), so without the entry its defer-body tuples would not read `unsupported`.
  - **typescript**: permanent. It links the whole runtime (`optable.go:412-415`).
  - **java**: permanent. Whether TeaVM keeps the uncalled import is UNMEASURED; the entry is correct either way, because the guest deliberately has no arm.
  - **csharp**: pending. A component has nil `Imports`, so a defer-body step is named only from `NoArm` (`runner/leg.go:1237-1247`, the existing comment at `optable.go:416-420`). So: `"csharp": {"wait_for_event_resumable", "wait_for_event"}`.
  - Then insert one blank line between the TypeScript entry and the C# comment, so the two children's hunks do not abut.
- Update the Java comment in `runner/optable_test.go:451-456`. It says Java has no `NoArm` entry; the assertion itself stays green, because its input has no `cleat_wait_for_event`.

## 5. Inventory (`tests/hostcalls/inventory.json`)

- **Python.** `wit:durable-wait-for-event` becomes `covered`. Add `ambient.in_step` for op `wait_for_event`: `@durable-register-update-handler` and `@durable-complete-update`, each with its reason (precedent: python's `wait_for_event_resumable` entry). Add a `pattern` only if `CheckPatterns` requires one.
- **Rust.**
  - `core:cleat_wait_for_event` and `core:cleat_wait_for_event_resumable` become `covered`; delete the resumable `expected_unsupported` entry.
  - Add `in_step` for `wait_for_event` (the two roles above).
  - Add `in_step` for `wait_for_event_resumable` with `@durable-complete-update`, plus the Go/Python pattern `(target code=9 (@durable-complete-update)*)* target`. Expected by READ: with no handler registered, the binding completes the request with an error inside the step. If Rust's run shows otherwise, omit it and say so.
- **Java and TypeScript plain: permanent departures** (Deviation D2 in the DAG). For `core:cleat_wait_for_event` on each:
  - listed `permanent:`, with the reason below;
  - an identical `expected_unsupported` entry;
  - the `permanentFor` entry (§3).
  
  The reason, READ: cleat#4539 retired the plain import on both SDKs (`HostCalls.java:272-273`; `groups/plugins.ts:13-16`), and their in-handler waits are resumable waits the host never interrupts while an update is open (`engine/wait_for_event_interrupt.go:36`), the same shape as Go's #5181. Adding a plain branch would change wait semantics, which TASK.md §5 puts out of scope.
- **C#.** Reword `wit:durable-wait-for-event`'s pending reason (the row is now measured on Python and Rust; C# has no arm yet, #5424) and add its `expected_unsupported` entry (`check.go:232`; `ExpectedSet` adds the tuples of every required row, `guard/expected.go:72-112`).
- **Go.** Unchanged.

## 6. Rust's resumable core-timeout departures, and the shared issue

- READ: the resumable file's `wfer/{zero,negative}-timeout-core` halves assert Go's pre-host refusal (`rounds to 0ms`, empty brackets). Rust has no such check.
- For each Rust tuple that departs:
  1. Search first (`gh issue list --search "wait-for-event timeout core" --state all`).
  2. File one issue if none exists: "wait-for-event: core-ABI SDKs disagree with Go on a non-positive or maximal timeout".
  3. Add a `known-failures.json` entry citing it at the TOP of `entries`. Rust is tier 2, so the entry needs no `abi_cite` (`guard/ledger.go:148`).
- **The hand-off to the siblings is the tree.** The issue number is the `issue` of the Rust `wfer/*-timeout-core` entries in `known-failures.json` on `develop`. The Java and TypeScript contracts read it from there. Name it in the PR body too.
- If the token cannot create issues, stop and escalate for the coordinator to file it. Never cite #5424 there. Never edit the resumable case file.

## Files

- `tests/hostcalls/runner/optable.go` (Python and Rust blocks; `NoArm` and its comment; the blank line), `runner/optable_test.go` (the Java comment)
- `tests/hostcalls/runner/templates.go` (`pollingOps` and its comment, `stopWordInADeferDrain`)
- `tests/hostcalls/runner/leg.go`, `runner/wake.go`: only if a route needs runner support; name the change
- `tests/hostcalls/testdata/guests/python/workflow.py`, `tests/hostcalls/testdata/guests/rust/src/lib.rs`
- `tests/hostcalls/cases/durable-wait-for-event.json` (new)
- `tests/hostcalls/calls.json` (the one row)
- `tests/hostcalls/inventory.json` (Python and Rust blocks; Java and TypeScript plain; the C# plain reason and `expected_unsupported`)
- `tests/hostcalls/known-failures.json` (top of `entries`, Rust only)
- `tests/hostcalls/guard/check_test.go`, `guard/check.go` (`permanentFor`), `guard/promotion_test.go` (comment), and other `guard/*_test.go` only where a fixture names the pending row
- **Not:** `docs/`, the resumable case file, any SDK binding, the C#, Java and TypeScript guests.

## Coupling

- `cleat-5424-wfe-csharp-arms`: TIGHT (op spec, case file, `pollingOps`, `NoArm`). Edge.
- `cleat-5424-wfe-java-resumable`: MEDIUM (`pollingOps`, the Java permanent listing, the issue number). Edge.
- `cleat-5424-wfe-ts-resumable`: MEDIUM (the same, plus `NoArm`). Edge.
- `cleat-5424-wfe-close`: LOOSE, reached through the SDK children.

## Verification (each command with its result line in the PR)

- **No database.** The suite uses in-memory fakes (`runner/doc.go:24`), so no dialect applies and no container is started. Say so.
- **Guard and runner tests.** `go test ./tests/hostcalls/... -count=1 -json > $TMPDIR/g.json`.
  - Test-level fail events must be 0, and package-level fail events must be 0.
  - Read the skip names.
- **Python and Rust legs: the real measurement cells and the merge gate.**
  - Command: `CLEAT_HOSTCALLS_SDK=<sdk> CLEAT_REQUIRE_TOOLCHAINS=<sdk> CLEAT_HOSTCALLS_INVOCATION=<one id> go test -count=1 -json -timeout 60m ./tests/hostcalls/...`.
  - Python needs the 3.12 venv with componentize-py.
  - Every `durable-wait-for-event` tuple must `pass`. Every Rust resumable tuple must pass or read as its §6 entry states.
- **Go, Java, TypeScript and C# legs.** The plain tuples read `unsupported`, and nothing else changes. A leg this host cannot run is UNMEASURED, with the error line; an earlier session saw Java fail here on TeaVM class version 70. CI's `hostcalls.yml` jobs then arbitrate.
- **Mutants.** Each must go red for the stated reason, not a build error. Restore it, check the restore by content (`diff -q`), and re-run green.
  - Narrow a leg with `-run`, after `-list` shows the pattern selects at least one tuple (`narrowed()`, `conformance_test.go:56`).
  - M1: the Python handler returns without waiting → `wfe/in-handler` is red on its outcome or trace.
  - M2: the Python inert arm omits the flag → `wfe/defer-scaffold` d0 is red on the template, with `!…` or a `poll` token where `1 wait_for_event stop` belongs.
  - M3: drop Rust's resumable arm → its tuples read `unarmed` or fail.
  - M4: delete Java's `permanentFor` entry → the guard names "permanent is not a recorded departure".
- **Lint and guards.**
  - `make lint` and `make guards`. `scripts/lint.sh` and `scripts/check-changelog.sh` do not exist (READ); say so.
  - `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`. The PR touches tests only, so it takes `no-changelog:`.
  - `python3 scripts/sdk-host-call-coverage.py --check`. Run `--update` only for a difference this change caused, and say which.
- **Estimate.** One full leg took 10.5 min idle and more than 30 min at load 100+ (MEASURED by an earlier session, C# leg; an assumption for the other SDKs).
  - Six full legs: about 1-3 h.
  - Four narrowed mutant runs: about 5 min each (assumption).
  - Rust's first wasm build: UNMEASURED.
- **Sacrifice order.** At 2 h into verification, drop the local C#, TypeScript and Java legs, in that order, and lean on CI for them. Then drop M4 to a guard-only run. Never drop the Python, Rust or Go legs, or the guard tests.

## Not in scope

Engine wait semantics; #5181; #5185; the C#, Java and TypeScript arms; `docs/design/cross-sdk-conformance.md`.

## PR body and safety

- The PR body gives, per SDK: the change, each command with its result line, READ/MEASURED/UNMEASURED per claim, the mutants, the Deviations (D1-D4 in the DAG description), Not done, and containers (none).
- Public wording only (CLAUDE.md rule 4). No credential in a test, a log or the body.
- `Signed-off-by:` by hand (the agent clone has no hooks), with the trailers contiguous and last.
- Check `/Users/Shared/localssd/rcownie/DISK-LOW` before the legs. Never clean shared caches. Never merge on red.
