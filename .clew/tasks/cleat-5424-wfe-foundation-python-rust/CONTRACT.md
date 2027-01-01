# Contract: cleat-5424-wfe-foundation-python-rust

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`. One PR to `develop`, READY, branch `feature/cleat-5424-wfe-foundation-python-rust`. The body says `Part of #5424`, never `Closes #5424` (the closer carries it).

Labels: READ = read from code at `2eee868f4`; MEASURED = run; UNMEASURED = not run, with what would settle it.

Budget: about 5-8 h of agent time. See *Estimate* below for the derivation.

## Why this node is larger than a foundation usually is

The plain row becomes `required` here. `guard/cases.go:103-111` wants every required outcome credited on both ABIs. Round 1 of review showed that a case file measured on one ABI only cannot be trusted to hold on the other. So this node measures the new case file on **Python (component) and Rust (core)** before any sibling builds on it.

## 1. Two ops for the plain wait, one per route

The plain row gets **two ops**, one per route, so that every per-op table (`pollingOps`, `ambient.in_step`, `NoArm`) can treat the two routes differently. `durable-call` is the precedent for a row with two ops (`calls.json`, `ops: ["call", "service"]`; `guard/calls.go:76-83` allows it and refuses only an op that appears in two rows).

**Why two ops and not one op with a `via` argument (round-2 finding).** `dropPolls` tolerates a poll inside any step whose op is in `pollingOps[sdk]` (`runner/templates.go:505-526`), in the d0, scaffold and fresh/replay/wake comparisons alike (`:500-504`). The handler route needs that tolerance. With one op, the inert route would inherit it, so a poll on the inert route could never be seen, and the "no update poll" claim below could not fail. With two ops, only `wait_for_event_in_handler` is tolerated, and a poll inside a `wait_for_event` step is an untolerated token: a departure.

**Args** (both ops):
- the resumable op's five: `plugin`, `function`, `input`, `names`, `timeout_ms`, spelled as `cases/durable-wait-for-event-resumable.json` spells them;
- `update` (only `wait_for_event_in_handler`): the update name, default `"wfe"`.

**Op `wait_for_event`: the inert route.** The arm puts the binding into the state a running update handler puts it in, calls the SDK's public millisecond wait, and restores the state on every exit path, a suspension included. The binding then takes its existing in-handler branch: the same import, the same arguments, and no update poll.
- Python:
  - save `h._dispatching_updates`, set it `True`, call `h.wait_for_event_ms(...)`, and restore it in `finally`;
  - READ: `dispatch_updates` sets the flag (`host_calls.py:3202`), and the flag makes `dispatch_updates` return at once (`:3195`) and selects the plain branch (`:2913-2929`).
- Rust:
  - `cleat_sdk::updates::set_external_dispatch(true)`, then `h.wait_for_event_ms(...)`, then `set_external_dispatch(false)` on every path;
  - READ: `set_external_dispatch` is public and `#[doc(hidden)]` (`updates.rs:181`), and `crates/cleat-js-plugin/src/groups/updates.rs:30` uses it. `dispatch_is_inert()` (`:194-196`) then makes `dispatch_updates` a no-op, and `wait_for_event_ms` takes the plain branch (`host_calls.rs:1593-1620`).
  - The import is already declared (`host_calls.rs:219`). TASK.md's "Rust's missing `wait_for_event` import" is stale: only the dispatch was gated, so no binding is added.
- The suspension signal (Python's `SuspendSentinel`, Rust's stop result) propagates out of the arm unchanged, exactly as the resumable op's arm propagates it.

**Why the inert route exists, and why it does not weaken the d0 check (READ).**
- The `d0` mode runs the case's X under `engine.WithDeferPhase()` (`runner/leg.go:800-809,863`), where `stopBeforeNewWork()` is true (`engine/durablecalls.go:51-57`).
- In that state `poll_update` refuses when an update store exists (`engine/updater.go:126`), and answers nothing when none does. So no handler runs in a defer segment, and on no SDK can the handler route reach the plain import there.
- The inert route reaches the same import through the same binding branch, with the flag value the handler route would have set.
- The d0 template (`runner/d0.go:39-55`: `1 wait_for_event stop`, then `drain host`), `CompareD0` and the guard are all **unchanged**. Only the guest's route to X differs.
- State this in the PR as the mechanism, with these cites.

**Op `wait_for_event_in_handler`: the handler route** (the real-world route, and the parent contract's "scripted handler that actually waits").
1. Register an update handler named `update`. Its body calls the public millisecond wait with the step's args and stores the result, or the failure, in arm-local state.
   - Python: `register_update_handler` with a closure, in place of the no-op lambda at `workflow.py:452-455`.
   - Rust: `register_update_handler_fn` (`updates.rs:459`).
2. Call the SDK's public update dispatch: Python `dispatch_updates` (`host_calls.py:3170`), Rust `dispatch_updates` (`updates.rs:481`).
3. The step's outcome is one of:
   - the stored event as `ok`, in the resumable op's value shape;
   - `raised`, with the stored failure text;
   - a guest error naming the cause if the handler never ran. Never `ok` in that case.
- **A plain wait that suspends inside a handler is not a case, by design.** The three SDKs disagree on it, and the disagreement is in their handler semantics, not this import's:
  - Python's `_serve_update` catches the suspension as an `Exception` and fails the update (`host_calls.py:327,3278-3286`);
  - Rust completes the update with an error (`updates.rs:540-566`);
  - C# propagates it and completes nothing (`UpdateDispatch.cs:190-193`).

  So the handler case uses the `plugin` store, whose first claim finds the event. If a suspension does escape dispatch (C#), the arm propagates it.
- The earlier limitation was in the guest, not the SDK: the guest only ever registered a no-op lambda. Say so in the PR.

**Op-table rows** (`runner/optable.go`):
- Python: `{Op: "wait_for_event", Method: "wait_for_event_ms"}` and `{Op: "wait_for_event_in_handler", Method: "wait_for_event_ms"}`.
- Rust: the same two rows, plus `{Op: "wait_for_event_resumable", Method: "wait_for_event_ms"}`.
- The guest-arm tests require each arm's body to contain `h.<Method>(` (`optable_test.go:130` Python, `:784` Rust). Both routes' arms call `h.wait_for_event_ms(` directly.
- Correct Rust's note at `:336`. Go's `call`/`service` is the precedent for one method serving two ops.

**Rust resumable arm**: a top-level `h.wait_for_event_ms(...)`, which runs the resumable loop because it is outside a handler (READ: `host_calls.rs:1571-1592`).

## 2. `tests/hostcalls/cases/durable-wait-for-event.json` (new)

Class K2. Every floor ID (`guard/cases.go:19`) goes in `requires`, or in `na` with a reason of at least 16 characters saying what it rests on.

**Credits.** Each row is one case with no `only_abi` unless marked:

| case | op | credits |
|---|---|---|
| `wfe/claimed` | `wait_for_event` | S.value, R.recorded |
| `wfe/suspend-then-wake` (claim-late; the plain import never interrupts, so no `I.*`) | `wait_for_event` | U.wait, R.wake |
| `wfe/defer-scaffold` (stores `claim-late` only, as `wfer/defer-scaffold` does) | `wait_for_event` | D0.refused, D1.stop, D1.wake, D2.continue |
| `wfe/no-registry` | `wait_for_event` | N.no-store (and F.code0 if it holds on both ABIs) |
| `wfe/empty-plugin`, `wfe/empty-function` | `wait_for_event` | V.plugin, V.function |
| `wfe/zero-timeout`, `wfe/negative-timeout` | `wait_for_event` | L.timeout.zero, L.timeout.neg (see below) |
| `wfe/max-timeout-core` / `-component` split | `wait_for_event` | L.timeout.max |
| `wfe/wrapped-timeout-refused` (component-only, 2^63) | `wait_for_event` | L.timeout.wrap |
| `wfe/update-waiting-inert` (update store, `wfe` seeded, **no handler registered**; `claim-late`) | `wait_for_event` | none (a guard case, see below) |
| `wfe/in-handler` (update store, with `host.script.updates` seeding `wfe` as `cases/durable-poll-update.json:45` does; `plugin` store) | `wait_for_event_in_handler` | `S.in-handler`, a new outcome in `requires` |

- **`S.in-handler`.**
  - It is required, so the handler route is a named outcome rather than a side case.
  - An `S.` ID takes the fresh and replay modes (`guard/modes.go:24-26`), so the case needs a `replay` block.
  - Replay of the handler route is UNMEASURED; the first Python run settles it. If the replay diverges for handler-semantics reasons, stop and escalate with the tuple. Do not drop the credit.
- **`wfe/update-waiting-inert`** makes the inert route's no-poll claim observable even with a poll that answers something. An update is waiting and no handler is registered.
  - Its `want` is that step 0's bracket holds `0 wait_for_event` and no poll or completion token.
  - If the guard refuses a case with no credit, fold the seeded update into `wfe/claimed` instead, and say which.
  - READ, a mutant that dispatches here: the SDK completes the waiting update with an error inside the step, a `@durable-complete-update` dispatch that `dropPolls` does not remove. Even without it, the poll token is untolerated for this op (§1).
- **`na`, each READ.**
  - `V.input`, `V.names` and `V.timeout-ms`: reasons as in the resumable file.
  - `V.deadline-ms` and `V.start-attempt` are not params of the plain WIT, so they are not declared.
  - `I.*` are not floor IDs, and the plain import never answers code 9, so they are not declared either.
- **Codes.** Follow the resumable file's treatment, re-derived for what both ABIs measure.
- **Timeouts.**
  - Zero and negative are expected to dispatch on Python, Rust and C# alike, and the host answers a timeout:
    - Python: the binding validates only unlimited and over-100-year values;
    - Rust: no check (`host_calls.rs:1593-1620`);
    - C#: `<= 0 → 0`, then dispatch (`HostCalls.Wait.cs:73`).

    So each gets one unsplit case, IF both legs agree on the text. If the host's message carries the raw value (for example `-1ms` against `0ms`), split it into an `only_abi` pair and measure both halves.
  - Max: Python refuses above 100 years before any dispatch. Rust passes `i64::MAX` unchecked, and the host saturates a deadline past 2^63-1 (`ABI.md:2367`; `beginWaitForEvent`, `engine/wait_deadline_carry.go:476`), so it is expected to suspend on its first slice (READ). Hence the split, READ and measured here.
- **Traces.**
  - No `wait_for_event` case has a poll token.
  - The handler route's bracket is `0 wait_for_event_in_handler/@durable-register-update-handler`, then the poll (tolerated, §4), then `0 wait_for_event_in_handler`, then `0 wait_for_event_in_handler/@durable-complete-update`, then possibly a second empty poll (tolerated).
  - Tokens carry the step's op (`guard/tokens.go:122-131`). Roles resolve per ABI through `ResolveSequence` (`:167-191`). Without the §5 `in_step` entries they read `<p> !<identity>`.
  - Write every `want` from the Python and Rust runs. If a case's halves cannot be shared between the two legs, it becomes an `only_abi` pair with both halves measured here.

## 3. Call table and guard

- `calls.json:422-429`:
  - set `ops` to `["wait_for_event", "wait_for_event_in_handler"]`;
  - set `cases` to `"required"`;
  - keep the `d_slot` as it is (`D0.refused`, inline, `engine/wait_for_event.go:139`). It is now reachable through `wait_for_event`, which is in `row.Ops` as `guard/applicability.go:178` requires.
  - `calls.json` is outside the parent contract's Files list (Deviation D6).
- `guard/check_test.go`:
  - move `durable-wait-for-event` from `pendingK2` (`:56-58`) to `writtenK2`;
  - reword `:44-45` and `:94`;
  - delete the now-empty `pendingK2` and its switch arm, or keep it empty with a one-line comment, and say which. The #5424 exception goes.
- `guard/promotion_test.go:108-110`: comment only.
  - Python stays the pending-clause control on its #5185 identities.
  - TypeScript stays blocked on `core:cleat_wait_for_event_resumable` (#5424). Its #4193 rows are K5, which the pending clause skips (`guard/promotion.go:176-178`).
  - Confirm the test stays green unmodified.
- `guard/check.go` `permanentFor`: add `core:cleat_wait_for_event` for java and for typescript. `permanentCite` accepts only `path:line` and requires the cited line to carry the export name (`check.go:73-83`), so the cites are:
  - Java: `crates/cleat-java/src/main/java/cleat/HostCalls.java:276` (`@Import(module = "env", name = "cleat_wait_for_event")`);
  - TypeScript: `packages/cleat-ts/groups/plugins.ts:17` (`declare function __cleat_wait_for_event(`).

## 4. Runner tables, written once

- `runner/templates.go` `pollingOps` (`:493-498`):
  - add `wait_for_event_resumable` to java, csharp, rust and typescript. The dispatch points (READ) are `HostCalls.java:1448`, `HostCalls.Wait.cs:74`, `host_calls.rs:1571` and `groups/plugins.ts:167`;
  - add `wait_for_event_in_handler` to python, rust and csharp (the handler route's dispatch);
  - add `wait_for_event` to **no** SDK. Say so in the comment, with the reason from §1;
  - rewrite the comment block (`:462-488`), including the stale C# sentence (`:478-479`) and Rust's `(:1090 …)`.
- `runner/templates.go` `stopWordInADeferDrain` (`:116-122`): add `wait_for_event` with the resumable entry's cite.
  - READ: both imports run `waitForEventLoop`, which returns the sentinel once the session is suspended (`engine/wait_for_event.go:122-139`, and the `:253-266` the entry cites).
  - `wait_for_event_in_handler` is not added: no handler runs in a defer drain (§1).
  - This table is derived from the engine, not edited to match a run. If the g1 or h run disagrees, stop and file.
- Other op-keyed tables (`templates.go:260`, `:348`) get `wait_for_event_in_handler` only if a run shows the handler route needs them. It does not suspend by design, so a need there is a finding: stop and say so.
- `runner/optable.go` `NoArm` (`:397-422`): list **both** plain ops for every SDK that has no arm, and add a fourth reason to the doc comment ("the binding never dispatches the import: a recorded permanent departure").
  - **go**: permanent. Go imports both hooks (`wasm/usage.go`), so without the entry its defer-body tuples would not read `unsupported`.
  - **typescript**: permanent. It links the whole runtime (`optable.go:412-415`).
  - **java**: permanent. Whether TeaVM keeps the uncalled import is UNMEASURED; the entry is correct either way, because the guest deliberately has no arm.
  - **csharp**: pending. A component has nil `Imports`, so a defer-body step is named only from `NoArm` (`runner/leg.go:1237-1247`, and the existing comment at `optable.go:416-420`). So: `"csharp": {"wait_for_event_resumable", "wait_for_event", "wait_for_event_in_handler"}`.
  - Then insert one blank line between the TypeScript entry and the C# comment, so the two children's hunks do not abut.
- Update both stale Java comments:
  - `runner/optable.go:421-422`, "Java lists nothing";
  - `runner/optable_test.go:451-456`, which says Java has no `NoArm` entry.

  The assertion at `:453-456` stays green, because its input has no `cleat_wait_for_event`.

## 5. Inventory (`tests/hostcalls/inventory.json`)

**The listing rule, for every identity this DAG arms.** `checkCovered` reports `covered with a known failure` for any required outcome whose tuple is `known` (`guard/check.go:454,472`). `CheckResults` runs it for every `leg: required` SDK (`:320-331`), and the aggregate fails on it (`cmd/hostcalls-aggregate/aggregate.go:171-176,198-207`). The design states the same rule (`docs/design/cross-sdk-conformance.md` §7.5: "an identity with a known failure in any of its required credits is `listed pending` with that issue"). So:
- **if no tuple of the identity departs**: `covered`, and the `expected_unsupported` entry deleted;
- **otherwise**: `listed`, with reason `pending: <what departs, measured> #<issue>`. The `expected_unsupported` entry is **still** deleted, because a kept entry beside a dispatching arm is stale (`check.go:306-313`). The known-failure entries are added (§6).

- **Python.** `wit:durable-wait-for-event`, by the listing rule. Its `want`s are written from Python's run, so it is expected to be `covered`. Add `ambient.in_step` for op `wait_for_event_in_handler`, **not** `wait_for_event`: `@durable-register-update-handler` and `@durable-complete-update`, each with its reason (precedent: python's `wait_for_event_resumable` entry). Add a `pattern` only if `CheckPatterns` requires one.
- **Rust.**
  - `core:cleat_wait_for_event`, by the listing rule. Its core `want`s are written from Rust's run, so it is expected to be `covered`.
  - `core:cleat_wait_for_event_resumable`, by the listing rule. READ: it is expected to be `listed pending … #<shared issue>`, because Rust dispatches a zero and a negative timeout unchecked (`host_calls.rs:1563-1592`), where the core halves assert Go's pre-host refusal. Delete its `expected_unsupported` entry on either route.
  - Add `in_step` for `wait_for_event_in_handler` (the two roles above).
  - Add `in_step` for `wait_for_event_resumable` with `@durable-complete-update`, plus the Go/Python pattern `(target code=9 (@durable-complete-update)*)* target`. Expected by READ: with no handler registered, the binding completes the request with an error inside the step. If Rust's run shows otherwise, omit it and say so.
- **Java and TypeScript plain: permanent departures** (Deviation D2). For `core:cleat_wait_for_event` on each:
  - it is listed `permanent:`, with the reason below;
  - it gets an identical `expected_unsupported` entry;
  - it gets the `permanentFor` entry (§3).

  The reason, READ: cleat#4539 retired the plain import on both SDKs (`HostCalls.java:274-276`; `groups/plugins.ts:13-17`), and their in-handler waits are resumable waits the host never interrupts while an update is open (`engine/wait_for_event_interrupt.go:36`), the same shape as Go's #5181. Adding a plain branch would change wait semantics, which TASK.md §5 puts out of scope.
- **C#.** Reword `wit:durable-wait-for-event`'s pending reason (the row is now measured on Python and Rust, and C# has no arm yet, #5424), and add its `expected_unsupported` entry (`check.go:232`). `ExpectedSet` adds the tuples of every required row (`guard/expected.go:72-112`).
- **Go.** Unchanged.

## 6. The shared timeout issue, and Rust's departures

- **The foundation files the issue, and no sibling does.** Filing does not wait for a Rust departure. READ: at least one disagreement is already certain. TypeScript refuses a negative timeout with its own text (`groups/plugins.ts:160-166`), where the resumable core halves want `rounds to 0ms`. Rust (`host_calls.rs:1563-1592`) and Java (`HostCalls.java:1445-1480`) dispatch both values unchecked.
  1. Search first: `gh issue list --search 'in:title "wait-for-event: core-ABI SDKs disagree with Go"' --state all`.
  2. If there is none, file one with exactly the title `wait-for-event: core-ABI SDKs disagree with Go on a non-positive or maximal timeout`. The body gives the READ claims above, and says each SDK's PR adds its measured departures.
  3. Name the number in the PR body.
  4. If the token cannot create issues, stop and escalate for the coordinator to file it. Never cite #5424 for it.
- **The hand-off to the siblings** is the exact-title search in step 1, which every sibling runs. As a cross-check, the siblings can also read the `issue` of any Rust `wfer/*-timeout-core` entry in `known-failures.json`. A sibling that finds zero or several matches escalates and does not file.
- **For each Rust tuple that departs:** add a `known-failures.json` entry citing the issue at the TOP of `entries`. Rust is tier 2 (`tiers.yaml:522` lists go, python and typescript), so the entry needs no `abi_cite` (`guard/ledger.go:148`). The identity is listed per §5. Never edit the resumable case file.

## Files

- `tests/hostcalls/runner/optable.go` (the Python and Rust blocks; `NoArm` and its comments; the blank line), `runner/optable_test.go` (the Java comment)
- `tests/hostcalls/runner/templates.go` (`pollingOps` and its comment, `stopWordInADeferDrain`)
- `tests/hostcalls/runner/leg.go`, `runner/wake.go`: only if a route needs runner support; name the change
- `tests/hostcalls/testdata/guests/python/workflow.py`, `tests/hostcalls/testdata/guests/rust/src/lib.rs`
- `tests/hostcalls/cases/durable-wait-for-event.json` (new)
- `tests/hostcalls/calls.json` (the one row)
- `tests/hostcalls/inventory.json` (the Python and Rust blocks; Java and TypeScript plain; the C# plain reason and `expected_unsupported`)
- `tests/hostcalls/known-failures.json` (top of `entries`, Rust only)
- `tests/hostcalls/guard/check_test.go`, `guard/check.go` (`permanentFor`), `guard/promotion_test.go` (comment), and other `guard/*_test.go` only where a fixture names the pending row
- **Not:** `docs/`, the resumable case file, any SDK binding, or the C#, Java and TypeScript guests.

## Coupling

- `cleat-5424-wfe-csharp-arms`: TIGHT (the op spec, the case file, `pollingOps`, `NoArm`). Edge.
- `cleat-5424-wfe-java-resumable`: MEDIUM (`pollingOps`, the Java permanent listing, the issue). Edge.
- `cleat-5424-wfe-ts-resumable`: MEDIUM (the same, plus `NoArm`). Edge.
- `cleat-5424-wfe-close`: LOOSE, reached through the SDK children.

## Verification (each command with its result line in the PR)

- **No database.** The suite uses in-memory fakes (`runner/doc.go:24`), so no dialect applies and no container is started. Say so.
- **Guard and runner tests.** Run `go test ./tests/hostcalls/... -count=1 -json > $TMPDIR/g.json`.
  - Test-level fail events must be 0, and package-level fail events must be 0.
  - Read the skip names.
- **Python and Rust legs: the real measurement cells, and the merge gate.**
  - The command: `CLEAT_HOSTCALLS_SDK=<sdk> CLEAT_REQUIRE_TOOLCHAINS=<sdk> CLEAT_HOSTCALLS_INVOCATION=<one id> go test -count=1 -json -timeout 60m ./tests/hostcalls/...`.
  - Python needs the 3.12 venv with componentize-py.
  - Every `durable-wait-for-event` tuple must `pass`. Every Rust resumable tuple must pass or read as its §6 entry states, and the listing must follow §5.
- **Go, Java, TypeScript and C# legs.** The plain tuples read `unsupported`, and nothing else changes. A leg this host cannot run is UNMEASURED, with the error line (an earlier session saw Java fail here on TeaVM class version 70). CI's `hostcalls.yml` jobs then arbitrate.
- **Mutants.** Each must go red for the stated reason, not on a build error. Restore it, check the restore by content (`diff -q`), and re-run green.
  - Narrow a leg with `-run` only after `-list` shows the pattern selects at least one tuple (`narrowed()`, `conformance_test.go:56`).
  - M1: the Python handler returns without waiting → `wfe/in-handler` goes red on its outcome or trace.
  - M2: the Python inert arm omits the flag → every `wait_for_event` tuple goes red on an untolerated poll token, and on the resumable identity where `wait_for_event` belongs. `wfe/update-waiting-inert` also shows the completion.
  - M3: drop Rust's resumable arm → its tuples read `unarmed` or fail.
  - M4: delete Java's `permanentFor` entry → the guard names "permanent is not a recorded departure".
  - M5: the Rust inert arm omits `set_external_dispatch(true)` → the same reds as M2, on core. M2 and M5 are what make the inert no-poll claim falsifiable on each ABI.
- **Lint and guards.**
  - Run `make lint` and `make guards`. `scripts/lint.sh` and `scripts/check-changelog.sh` do not exist (READ); say so.
  - Run `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`. The PR touches tests only, so it takes `no-changelog:`.
  - Run `python3 scripts/sdk-host-call-coverage.py --check`. Run `--update` only for a difference this change caused, and say which.
- **Estimate** (the largest block is case authoring plus legs):
  - A full leg took 10.5 min idle and more than 30 min at load 100+ (MEASURED by an earlier session on the C# leg; an assumption for the other SDKs). Six legs: 1-3 h.
  - Case authoring: about eleven cases, each `want` taken from runs on two ABIs, iterating on `S.in-handler`'s replay. Assume 2-3 h (no prior timing; the resumable file was a PR of its own, cleat#5183).
  - Five narrowed mutant runs at about 5 min each (assumption): about 25 min.
  - Rust's first wasm build is UNMEASURED; assume up to 30 min.
  - Total: about 4-7 h, plus review iteration, so 5-8 h.
- **Sacrifice order.**
  - At 3 h into verification, drop the local C#, TypeScript and Java legs, in that order, and lean on CI for them.
  - At 4 h, run M4 as a guard-only run.
  - Never drop the Python, Rust or Go legs, the guard tests, M2 or M5.

## Not in scope

Engine wait semantics; #5181; #5185; the C#, Java and TypeScript arms; `docs/design/cross-sdk-conformance.md`.

## PR body and safety

- The PR body gives, per SDK: the change; each command with its result line; READ/MEASURED/UNMEASURED per claim; the mutants; the Deviations (D1-D6 in the DAG description); Not done; and containers (none).
- Public wording only (CLAUDE.md rule 4). No credential in a test, a log or the body.
- Add `Signed-off-by:` by hand (the agent clone has no hooks), with the trailers contiguous and last.
- Check `/Users/Shared/localssd/rcownie/DISK-LOW` before the legs. Never clean shared caches. Never merge on red.
