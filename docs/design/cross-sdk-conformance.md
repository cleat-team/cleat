# One host-call conformance suite for every SDK (cleat#4193)

**Status (2026-12-14): DESIGN ONLY. Nothing in this document is built.** It refs cleat#4193 and cleat#4185 (tier promotion).
Every `file:line` below was read at `develop` `413451a7`, `199f0636` or `765d8227` (2026-12-14); `git diff --stat 413451a7 765d8227`
touches none of the cited files. Every count carries the command that re-derives it; a count without one is a
defect in this document.

## 1. The short version

- **Today only the C# SDK has a per-host-call behavioural suite** (`tests/csharp/group_a_test.go` to `group_i_test.go`, 2,507 lines of Go
  test on 2026-12-14, `wc -l tests/csharp/group_*_test.go | tail -1`, and one guest entry per case in
  `packages/cleat-csharp/conformance/*.cs`). The other SDKs have status-only rows (Go, Java, Rust: `tests/plugin-harness/hostcall_*_test.go`,
  one outcome per call), a binding-presence inventory (TypeScript: `tests/typescript/typescript_bindings_test.go:266`), their own unit tests
  (section 2.1), or one shared table for one algorithm (`tests/conformance/quorum_cases.json`).
- **Recommendation.** One **case table** in `tests/hostcalls/cases/`, one **Go runner** in `tests/hostcalls/` that drives the real engine and
  wasmtime (as `tests/csharp/conformance_harness_test.go:149-152` does), and per SDK **one generic script guest** that executes a list of
  steps from its input through that SDK's real binding. The guest shape already exists twice in the tree: the #4169 chaos guest in Go and
  Python (`testdata/chaosscript/workflow.go:75`, `testdata/chaosscript_py/chaosscript.py:20`). A new case is a JSON change. A new host call
  costs one dispatch arm per SDK, and a missing arm is a named `unsupported` result, never a pass. An `unsupported` result is accepted
  only for an identity the SDK's inventory declares in `expected_unsupported` with a `pending:` reason and an issue, or with a `permanent:` reason
  under that SDK's `permanentFor` allowlist (section 3.4, amended by cleat#5125); any other fails the leg and the aggregate by name, so a binding
  that stops working cannot pass as "not supported". A declared gap excuses only the step under test: an
  `unsupported` helper or marker fails the tuple, so one call's gap cannot erase another call's outcome (section 3.4).
- **The unit of coverage is an entry point, not a call name.** Each WIT function and each core-module export is its own identity
  (`wit:durable-run-detached`, `core:cleat_run_detached`, `core:cleat_start_detached`). An outcome is credited to an identity only through a
  **credit**, a triple of (outcome ID, step, mode), and only when that identity was dispatched **inside that step's brackets**: the guest
  marks where each step starts and ends, independently of any dispatch, and nothing inside a step is filtered out. "Somewhere in the run"
  and "between the neighbouring dispatches" do not count (section 5.4). Two exports that share case data never share credit, and a helper that calls the right
  export cannot cover for a step that called the wrong one. A dispatch is labelled by the op its own step declares, never by looking its
  identity up, so two ops with one target (`call` and the `service` marker) stay two labels in one trace.
- **Each call declares its own required outcomes** (`requires`, plus a reason for each floor ID it omits). Where the floor depends on what the
  engine does (which failure codes a call can return, whether a defer segment refuses it), the case file **cites the engine line** and the
  guard checks the citation. The floor for argument checks is the call's WIT parameter list, parsed from the WIT (section 3.2). The guard
  checks that every required ID has a passing credit in this run, not that a file exists (section 6).
- **A call table, independent of the case files, says which case files must exist and where each case applies.** `tests/hostcalls/calls.json`
  has one row per call: its class, its identities, the ops that target it, its step spec, its D slot, and whether its case file is
  `required`. It is complete from slice S1b-1, so a case file is never partial and never the only record of what it covers; deleting a
  required file fails the guard, the leg and the aggregate by the call's name. A case's targets and the ABIs it applies to are **derived**
  from the table, never read from the case file, so no step of an applicable case can lose its target silently (sections 3.3, 3.8, 6.1, 7.4).
- **A call that takes a handle another call returned gets it from the host script, not from a prelude.** The runner seeds the child run,
  promise or lock in its fake store before the run and substitutes the id into `args`; a step-output reference is allowed only outside the
  defer scaffolds. An unknown handle is not a wait: Postgres answers an unknown run id as a running child and an unknown promise as
  pending, so no `U` or `D` credit may use one. A terminal child seed carries a completion instant the runner chooses before the run's
  pinned start, read back through both reads `PollChild` makes, and the stores are keyed, so settling one promise leaves every other id
  pending (sections 3.3, 5.3).
- **The existing `scripts/sdk-host-call-coverage.py` stays, and answers a different question.** It counts each SDK's public methods that
  fixtures compile and run; this suite counts host-call entry points that pass the shared cases. The two meet at the script guest's op
  table, and a check keeps them agreeing there (section 6.6).
- **A failure is asserted twice: at the ABI and at the SDK.** The host's code is read on the host side, from the dispatch trace, for every SDK.
  The SDK's public error is asserted only for the fields that SDK exposes. TypeScript exposed text only until cleat#5196, so for it the code and the retryability were recorded gaps with an issue, not fields the guest
  makes up (section 3.4); it now exposes `code`, `retryable` and `text` for the durable-call bindings (`CleatError` and `settle` in `packages/cleat-ts/index.ts`).
- **The stop around defers is three scenarios, not one**: the frontier refusal of the workflow body in a defer segment (D0), a guest drain that
  stops at a suspending body and finishes on the wake (D1), and a host drain that continues past one (D2). ABI.md requires opposite behaviour
  of the last two (`ABI.md:703-704`), so one expectation cannot cover both. **Each mode's expected sequence is a literal template, fixed
  before the run**, naming the steps a correct stop omits, so an early stop cannot satisfy it (section 3.6).
- **Completeness is checked against the current invocation, twice.** The modes a case must run come from its credits, through a fixed table in
  the runner, and not from a list in the case file that an edit could shorten. The leg fails if any expected (SDK, case, mode) tuple has no
  terminal result from this process. The aggregate job runs even after a leg fails or is cancelled. It recomputes each SDK's expected set on
  its own, reconciles every artifact against it tuple by tuple, and fails a leg whose job did not conclude `success`, whatever that leg
  uploaded (section 7.4).
- **First slice is the spec and the guard, in Go, with no guest** (section 8, S0), beside the engine's test-only trace option in its own PR
  (S1a). The checks that need results switch on at an explicit milestone, derived from whether the suite's workflow exists (section 6.4),
  and they run only where results exist: in the aggregate job, through its own entry point (section 6.5). The suite then grows one SDK and
  one call class at a time, and section 6.4 states what the tree holds at the end of each slice.

## 2. What was read, and what was not

Read for this document at `develop` `413451a7`, `199f0636` or `765d8227` (2026-12-14); none of the files below changed between them:

Line numbers are at that pin except for six constructs whose cites were refreshed to the current tree (2026-12-20) where this change touched them: `setResultCallOutcome`, `setResultString`, `refuseNameWithCallFailure`, `refuseOversizeWithCallFailure`, `DurableSleep`'s `packSleepResult` and the dispatcher's refusal decision. Every other engine line number in this document is at the pin.

| Source | What it gave |
|---|---|
| `python-sdk/wit/cleat.wit` | the WIT functions (52 on 2026-12-14: `grep -cE '^    [a-z0-9-]+: func' python-sdk/wit/cleat.wit`; the world's exports `run` and `run-deferred` are not host calls); the `call-failure` shape (`:30-64`); code 9 (`:55-57`, `:584-609`) |
| `engine/imports.go` | the core-module exports (58 on 2026-12-14: `grep -oE '\.Export\("[^"]+"\)' engine/imports.go \| sort -u \| grep -c .`) |
| `engine/wasmtime_hostbudget.go:175-186`, `engine/wasmtime_hostfuncs.go:17-19`, `engine/component_callbacks.go:1796` | the one wrapper every core host function goes through, the module's import list, and the WIT-name to callback map: where a dispatch trace can be taken (section 5.4) |
| `tests/csharp/conformance_harness_test.go`, `group_a_test.go` to `group_i_test.go`, `defer_test.go`, `unbound_drift_test.go`; `packages/cleat-csharp/conformance/*.cs` (one `CleatEntry` attribute per C# entry; re-derive the population, which grows with ordinary work, with `grep -ohE 'CleatEntry\("[a-z_0-9]+"' packages/cleat-csharp/conformance/*.cs \| wc -l`) | the reference harness, its entries and what each entry calls (section 4's C# column) |
| `engine/defer_suspension_rule_test.go` (all 207 lines), `ABI.md:57-67` and `:697-716` (section 2.10c) | the defer-suspension rule, its three arms H, G1, G2 and how they are set up (section 3.6) |
| `ABI.md:2314-2343` (section 2.61) and `engine/callerrors.go:78-80` | code 9, the interrupted outcome of `cleat_wait_for_event_resumable` |
| `engine/durablecalls.go:51-63` (`stopBeforeNewWork`), `:1150-1158` (`DurableLog`) | which calls a defer segment refuses, and that `durable-log` records nothing and is silent on replay |
| `engine/scope_acquire_failure_test.go:128-150` | a replay that re-enters the host on purpose (section 3.5) |
| `testdata/chaosscript/workflow.go`, `testdata/chaosscript_py/chaosscript.py`, `tests/chaos/env_test.go:184,213`, `tests/chaos/README.md:8-9` | the #4169 script guest: one guest per language interpreting a JSON op list, Go and Python, already in the tree |
| `engine/memory.go:88,94` | the payload limit by name |
| `engine/callerrors.go:25-81,120-141,274-281`; `engine/memory.go:327,343,350-357`; `engine/flush.go:119` | the constant block declares codes 0, 2, 4, 6, 7, 8, and 9 as an outcome (read from the block, not from the comment above it); `guestCallErrorCodes` lists 0-8 with each code's name and retryability; where 7 and 8 are produced and where they are classified (section 3.2, the F floor) |
| `engine/step_dispatcher.go:66-77,213-220,470-486,640-658`; every `Refuse:` field in `engine/` (`grep -nE '^\s+Refuse: ' engine/*.go \| grep -v _test`) and every spec (`grep -nE '^var [A-Za-z]+ = stepSpec\{' engine/*.go \| grep -v _test`) | which steps a defer segment refuses: the default is `stopBeforeNewWork`; `neverRefuse` and two custom conditions (`engine/durablecalls.go:1079`, `engine/updater.go:126`) differ; a refusal returns `callSuspendSentinel`; and the result layout each step's guest decodes (sections 3.2, 3.6, 5.4) |
| `engine/children.go:167,923`, `engine/durablecalls.go:1260`, `engine/wait_for_event.go:139` (`grep -n 'stopBeforeNewWork()' engine/*.go \| grep -v _test`) | the calls that refuse **inline**, outside any step spec, and return the same sentinel (section 3.2, the D slot) |
| `engine/lifecycle.go:539-550` | `side_effect_recorded` is `effectEffect` with no `Refuse:`, so the default refuses it |
| `engine/durablecalls.go:948-1017`, `engine/park.go:135-146`, `engine/signaller.go:558-568`, `engine/children.go:422` | `durable-sleep` is never refused and suspends in a defer segment; `durable-poll-signal` and `durable-poll-child` have no refusal |
| `engine/durablecalls.go:114,1146-1158`, `engine/wasmtime_hostfuncs_core.go:57`, `engine/component_callbacks.go:199-210,1699` | `DurableLog` records nothing, skips on replay after entry, and both ABIs reach it: the step brackets' carrier (section 5.4); `setDeferDrain`, where the host drain switches on |
| `engine/stop_at_last_stoppable.go:144-148` | `WithStopAtLastStoppable` does nothing for a core module (section 3.6) |
| `engine/locking.go:51,87-114`, `engine/locking_test.go:68-89` | a contended `acquire-lock` records `LockAcquired: 0` and returns "not acquired" with code 0, and replay answers from that record. It does not suspend |
| `packages/cleat-ts/index.ts:80-91` | (read before cleat#5196, which added the durable-call code) TypeScript's public failure was `CleatError(r.err)`, a string and nothing else |
| `tests/plugin-harness/hostcall_harness_test.go`, `hostcall_go_test.go` and its Java and Rust siblings | the existing cross-SDK status-only table |
| `tests/typescript/typescript_bindings_test.go:137,139,266,289` | the bound-or-listed guard this design extends |
| `tests/conformance/quorum_cases.json`, `python-sdk/tests/test_quorum_conformance.py` | the precedent for one table consumed by several SDKs |
| `cmd/cleat/build_rust.go:61-62` and the other `cmd/cleat/build_*.go` | which ABI each SDK's guest is built to (section 5.2) |
| `tiers.yaml` `tier1.languages`, and the `sdk-rust`, `sdk-java` and `sdk-csharp` components under `tier2.components` | which SDKs are tier 1 and tier 2 (the `sdk-typescript` component this once listed left with the move to tier 1, cleat#4185) |
| `wasm/hostfunctions_completeness_test.go:18,40,44-46,49`; `cleat/runtime_workflow.go:229-237`; `wasm/wait_for_event_hooks_test.go:13` | the host calls the Go SDK does not reach (`cleat_defer_phase` left the list in cleat#5192, when `DeferPhase` bound it; `cleat_wait_for_event` is reached by no public path because the resumable hook is dispatched first, cleat#5181, and is recorded by the last file alone): `cleat_interrupt_requested`, `cleat_uuid` (derived in Go from the workflow id and seed by SHA-256, no host call), `cleat_json_parse` and `cleat_json_stringify` (Go uses `encoding/json`), and `cleat_fetch` (routed to `cleat_call`) (section 3.4) |
| `engine/component_cgo.go:1233-1236,1272-1278`; `engine/component_callbacks.go:354-357,695,774,850,1399` | how a component callback hands a stop to the guest: every stop becomes `callOutcome{suspended: true}`, set by `decodeCallOutcome` or by the five callbacks that test the mask themselves, and written by `setResultCallOutcome` (section 5.4, the `stop` source) |
| `engine/children.go:335,437-450`, `engine/store_children.go:235-236`; `engine/promises.go:258`, `engine/store_promises.go:159-160` | a child or promise handle is looked up in its store by id, with no history check, and an unknown id reads as a running child or a pending promise (section 3.3, handles) |
| `engine/updater.go:126`, `engine/durablecalls.go:1079` | the two custom `Refuse:` conditions, and what each depends on (section 3.2) |
| `scripts/sdk-host-call-coverage.py:43-51,108-114`; `scripts/pr-edit-already-green.py:53-59,95-106` | the adapter fields the method-coverage script excludes and the Go fixture pattern (section 6.6); what the body-edit gate's verdict does with a job that never ran (section 7.2) |
| the SDKs' own host-call tests | section 2.1 |

### 2.1 What each SDK's own tests assert today

A bounded review, read 2026-12-14: representative assertions and gaps, not an inventory. These are SDK-local tests; none is evidence that
the SDK passes a shared case, and the suite's results for every SDK are **UNMEASURED** until its slice runs.

| SDK | Where its host-call tests live | Real engine or stand-in | Representative assertions | Gaps (pattern searched, zero relevant hits) |
|---|---|---|---|---|
| Go | `cleat/*_test.go` (unit); `tests/plugin-harness/hostcall_go_test.go`, `await_unwinds_go_test.go` | unit tests inject closures through `HostCallsOptions`; the plugin harness runs the real engine | the host's own error text beside the value (`tests/plugin-harness/hostcall_go_test.go:95-97`); a suspending await really unwinds, history holds only the await (`tests/plugin-harness/await_unwinds_go_test.go:65-95`); a sub-millisecond timeout is refused before the host (`cleat/submillisecond_timeout_test.go:34-68`); each code's retryability matches the engine's table (`cleat/callerror_contract_test.go:97-105`) | payload limits (`grep -lEi 'too large\|MaxPayload\|payload limit\|exceeds' cleat/*_test.go`, two unrelated hits); code 9 (`grep -rl interrupted --include='*_test.go' cleat`, none; the SDK's code list stops at 8, `cleat/callerror_contract_test.go:34-44`) |
| Python | `python-sdk/tests/` | stand-in: tests monkeypatch `cleat_sdk.host_calls._import_cleat_*` (`python-sdk/tests/test_await_signals_stop.py:16-18`); real-component tests are `engine/python_*_test.go` | a stop, a host failure and a timeout are three different results (`python-sdk/tests/test_await_signals_stop.py:53-73`); code 1 and code 4 reach different error classes (`python-sdk/tests/test_call_outcomes.py:69-81`); an over-cap timeout never reaches the binding (`python-sdk/tests/test_wait_for_event.py:181-196`); an interrupted wait dispatches updates and resumes with the host's deadline and attempt (`python-sdk/tests/test_wait_for_event.py:83-97`) | payload limits (`grep -rlEi 'too large\|max_payload\|size limit\|exceeds' python-sdk/tests`, only a fake host message); no plugin-harness row for Python (`ls tests/plugin-harness/hostcall_python_test.go` fails) |
| Rust | `crates/cleat-sdk/src/*.rs` test modules, `crates/cleat-sdk/tests/`; `tests/plugin-harness/hostcall_rust_test.go` | unit tests use pure decoders and host-side extern stubs; the plugin harness runs the real engine | the stop bit is tested before the timed-out field is decoded (`crates/cleat-sdk/src/host_calls.rs:3117-3133`); an ordinary failure word is not a stop (`:3094-3103`); the plugin-call value and error text match Go byte for byte (`tests/plugin-harness/hostcall_rust_test.go:88-91`) | failure code to class (`grep -n 'OutputTruncated\|RetryPolicyTooLong'` over the crate's test modules, none); payload limits (doc comments only); host-call replay (the one replay test, `crates/cleat-sdk/src/updates.rs:1224`, is about the update envelope) |
| Java | `crates/cleat-java/src/test/java/cleat/`; `tests/plugin-harness/hostcall_java_test.go` | unit tests are JVM static decoders, no wasm; the plugin harness runs the real engine | the stop bit throws `SuspendSignal` (`crates/cleat-java/src/test/java/cleat/SuspendStopBitTest.java:22-26`); the packed word's three fields decode (`crates/cleat-java/src/test/java/cleat/MemoryTest.java:54-61`); a recorded divergence from Go, poll-signal raising where Go reports absent (`tests/plugin-harness/hostcall_java_test.go:111-114`) | code 9 in unit tests (`grep -nEi 'waitForEvent\|UPDATE_PENDING\|nterrupt'`, one unrelated hit; engine-side only); payload limits (none); host-call replay (none) |
| TypeScript | `tests/typescript/*_test.go`; `packages/cleat-ts/testing.test.ts` | real engine with wasmtime and scripted Go-side fakes | a refused fetch throws with the host's message (`tests/typescript/typescript_utilities_test.go:110-127`); a recorded fetch is not asked again on replay (`:169-193`); after a suspension nothing is recorded and the fetcher is not reached (`:197-219`); a wait interrupted twice still ends at its first deadline (`tests/typescript/typescript_wait_for_event_update_wake_test.go:564-573`) | payload limits (none); failure code to class (read before cleat#5196, which added the durable-call code): failures reach JS as a message string only (`crates/cleat-js-plugin/src/groups/plugins.rs:88`); `tests/typescript/typescript_calls_test.go` now pins the code and `retryable` of a failed call, a refused interval, a refused `maxAttempts` and a refused retry policy |

**What this changed in the case model.** Four things. **(1)** Every SDK already distinguishes a stop from a failure from a timeout somewhere (Python and Rust and Java by unit test,
Go by the plugin harness), so the outcome vocabulary keeps those three apart and gives a stop no `kind` (section 3.4). **(2)** No SDK tests
a payload limit, in any tree: `L.payload.*` is the dimension most likely to find something new. **(3)** Code 9 never reaches a workflow in
any SDK; each loops internally (section 10, U8 resolved), so the shared case asserts the public behaviour, dimension I, not a raised error.
**(4)** Most SDK-local tests run against a stand-in for the host, so they cannot show what the real engine answers; the plugin harness and
the TypeScript suite do run it, which is why the runner drives the real engine and wasmtime for every SDK.

### 2.2 Not read

The Java and TypeScript SDK test trees beyond what section 2.1 cites. The #4169 harness's fault machinery (only its guest was read; its
faults are out of scope, section 9). Slice sizes are estimates and **UNMEASURED**.

## 3. The case model

### 3.1 Dimensions, and the outcome IDs inside them

A **dimension** is one part of a host call's contract. Inside each dimension a call has one or more **outcome IDs**, and the outcome ID is the
unit of coverage: a call is covered for an SDK when every outcome ID it requires (section 3.2) has a passing **credit** in this run (section
5.4). One row per dimension is not enough: a call with six failure codes is not covered by a case for one of them.

| Dim | Name | What it asserts | Outcome IDs (examples; the per-call list is in the case file) | Source of the expectation |
|---|---|---|---|---|
| **S** | success | the call returns the host's answer, decoded whole (an empty value is a value, not an absence) | `S.value`, `S.empty`, `S.unicode` | the host script supplies the answer; the case states the decoded value |
| **F** | failure and its code | each distinct way the host refuses or the service fails is asserted at two layers. **At the ABI**: the host returned this code, read by the runner from the dispatch trace, never from the guest. **At the SDK**: the guest saw an error, never a value, and each field the SDK's public error exposes (code, retryability, text) matches (section 3.4) | `F.code<n>` for each code in the call's code table (section 3.2), `F.divergence` | `CallErrorCode` (`cleat/runtime.go:521`): 0 unknown, 1 timeout, 2 unavailable, 3 not found, 4 invalid request, 5 permission denied, 6 retry policy too long, 7 output truncated, 8 output write failed. The engine declares constants for 0, 2, 4, 6, 7 and 8 (`engine/callerrors.go:25-81`). **Code 9 is not a failure** (dimension I) |
| **I** | interrupted | `durable-wait-for-event-resumable` only: an update pending inside the wait returns code 9 with error code 0 and `D,K` in the buffer; the guest dispatches the update and calls again with `D` and `K`, and the wait still ends at the deadline first asked for | `I.update-inside-slice`, `I.update-pending-at-start`, `I.deadline-unchanged` | `ABI.md:2316` and `:2336-2344`; `python-sdk/wit/cleat.wit:55-57` ("an OUTCOME, not a failure"), `:596-598`; `engine/callerrors.go:78-80` |
| **D0** | frontier refusal | in a defer segment, when the call under test is the first call the workflow **body** makes past the end of recorded history, the host refuses it with the stop: the call **entered the host** and reached none of its effect boundaries, the guest unwinds, no later body call is made, and the registered defer body still runs once, marked as a defer body's call | `D0.refused` and `D0.suspends` (both ABIs; which one is the call's `d_slot`, section 3.2); `D0.registration` (`durable-defer`, component only) | `python-sdk/wit/cleat.wit:32-40`; `stopBeforeNewWork` (`engine/durablecalls.go:51-63`), each step's `Refuse:` (`engine/step_dispatcher.go:213-216`) and the inline sites (section 3.2); arm H's setup (`engine/defer_suspension_rule_test.go:102-106`); `D0.registration` from `tests/csharp/defer_test.go:17-63` |
| **D1** | guest drain stops, wake finishes | a defer body whose call suspends ends the guest's own drain: no later body runs in that segment, the segment returns the suspension; the wake finishes that body, then runs the later bodies, each once | `D1.stop`, `D1.wake` | `ABI.md:703` (R1); arms G1 and G2, `engine/defer_suspension_rule_test.go:108-118` |
| **D2** | host drain continues | in a host-run drain (a defer segment), the drain continues when a suspension signal ends a body. The SDK clears the suspended state before each later body so its calls reach the host | `D2.continue` | `ABI.md:704` (R2); arm H, `engine/defer_suspension_rule_test.go:102-106` |
| **D3** | answered in a defer segment | a call the defer segment does not refuse (a read that starts nothing, or a step whose `Refuse:` is `neverRefuse`) is answered there: it returns its value and the guest goes on to the next call | `D3.answers` | `ABI.md:67`; the call's `d_slot` citation (section 3.2) |
| **R** | replay | a replay over the recorded history returns **the recorded outcome** and touches each effect boundary exactly as the case says (section 3.5); a replay that diverges is an error naming the mismatch | `R.recorded`, `R.reenter`, `R.wake`, `R.diverge` | the first run's own history |
| **L** | size and range | negative, zero, one, the largest representable value, a value that overflows the wire type, and a payload at, one over, and far over the limit, each with a stated outcome | `L.timeout.neg`, `L.timeout.zero`, `L.timeout.max` (2^63-1), `L.timeout.wrap` (a `u64` above 2^63-1, which WIT's `timeout-ms: u64` can carry, `python-sdk/wit/cleat.wit:211`, and any signed reading turns negative), `L.payload.at`, `L.payload.over`, `L.response.over` | the WIT parameter types and the payload limit (section 3.7) |
| **U** | suspension | a call that suspends stops the guest at that call: **no later call is made** (the case makes one service call after it and asserts it did not happen, as `GroupB.cs` does), and the suspension reason names the call | `U.wait`, `U.busy` (`set-scope` on a virtual object another workflow holds, `tests/csharp/group_d_test.go:229-246`) | `ABI.md:57-66` (after a suspension the host refuses fresh work). **A contended lock is not a suspension**: `acquire-lock` records `LockAcquired: 0` and returns "not acquired" with code 0 (`engine/locking.go:87-114`, `engine/locking_test.go:68-89`). That is its own success outcome, `S.not-acquired`, with `R.recorded` |
| **V** | refused before the host | an argument the SDK or host can refuse without asking a store never reaches a service or store | `V.<param>`, one per WIT parameter (section 3.2) | per call; the case states the layers allowed to refuse, `["sdk"]`, `["host"]` or both, and the trace shows which one did (section 5.4) |
| **N** | not configured | a call whose store is absent says which store or flag is missing, in the host's words | `N.no-store` | the engine's message, asserted by substring (`tests/plugin-harness/hostcall_go_test.go:95-97`); `TestFreshAcquireLock_NoStore` (`engine/locking_test.go:90`) is one in the tree |

### 3.2 Classes are floors; each call declares its own list, and the engine-dependent parts are cited

A **class** gives a default list of outcome IDs, the floor. Each call's case file carries a `requires` list and an `na` map, and **every floor
ID must appear in one or the other**. An `na` entry needs a reason of at least 16 characters (`"n/a: lists crons, has no argument to
validate"`), the same rule `bindingReasonPrefix` enforces for listed bindings (`tests/typescript/typescript_bindings_test.go:139`). A call
may add IDs the floor does not have, and should: `set-scope` adds `U.busy` (`tests/csharp/group_d_test.go:229-246`, a busy virtual object
suspends the run); `durable-acquire-lock` adds `S.not-acquired` (a contended lock, section 3.1 row U); `durable-wait-for-event-resumable`
adds every `I.*`; `durable-defer` adds `D0.registration`, which applies to the component ABI only (section 3.6).

**Three parts of the floor depend on what the engine does, so none of them is a wildcard.** The guard expands each from a source in the
tree, so an ID a case author leaves out is a named `na` and never a silence.

**F, the code table.** The guard takes the codes from `engine.GuestCallErrorCodes()` (`engine/callerrors.go:132-141`, the table at
`:120-130`), which `tests/hostcalls` can call, so the list is the engine's and not a copy. Each case file has a `codes` object with one key per
code. A code is either required, with `F.code<n>` in `requires` and `"produced_at": "<path:line>"`, or `na` with a reason.

**The token a `produced_at` line must carry is derived per code, and it is a whole identifier, not a suffix.** For code *n* the guard
reads the table entry's `Name` (`OutputTruncated` for 7, `engine/callerrors.go:128`) and accepts exactly these identifiers, matched with
`\b…\b`:

| Code | Accepted tokens | Where the tree produces it (read at `199f0636`) |
|---|---|---|
| any *n* | `callError<Name>`, `errCode<Name>` | each name exists only if the tree declares it: `grep -nE '(callError\|errCode)[A-Za-z]+ +byte = [0-9]' engine/*.go` |
| 2 | also `callFailureCode`, declared as `callErrorUnavailable` at `engine/callerrors.go:86` | the call's own packing site |
| 6 | `callErrorRetryPolicyTooLong` | `engine/durablecalls.go:601` (`refuseRetryPolicy`) |
| 7 | `callErrorOutputTruncated`, `errCodeOutputTruncated` | `engine/memory.go:354` (`asTruncation`, which every output write goes through, `:347-349`); for a durable call's classification field, `engine/callerrors.go:277` (`writeErrorClass`) |
| 8 | `callErrorOutputWriteFailed`, `errCodeOutputWriteFailed` | `engine/flush.go:119`; classification at `engine/callerrors.go:279` |

**A declaration is not a production site, and the guard says so.** A cited line that matches `^\s*(const\s+)?<token>\s+(byte\s+)?=` is
rejected by name: `engine/memory.go:327` (`const errCodeOutputTruncated byte = 7`) and `engine/callerrors.go:65` both carry a token and both
fail. The guard checks: every code has a key; each `produced_at` path is tracked (`git ls-files`) and the line exists; the line carries one
of that code's tokens; and it is not a declaration. The engine declares no constant for codes 1, 3 and 5 (read from the constant block,
`engine/callerrors.go:25-81`; the comment above that block, `:15-20`, undercounts what the block declares, so the guard reads the block and
not the comment). For a code with no token the guard supplies the `na` itself, with that reason. That default disappears the day a constant
is added, and every case file must then decide.

What the citation check proves is narrow, and the asymmetry is deliberate. **A required code is proved by its case running**: a call that
cannot produce the code fails the case. **An `na` code is proved only by its reason and by review**, because no guard can show that a call
never produces a code. An error in the required direction is loud. An error in the `na` direction is a named line a reviewer can disagree with.

**V, the parameter list.** For a WIT function the guard parses the parameter names from the WIT, from `<name>: func(` to the matching `)`
across lines (`durable-await-signals` spans `python-sdk/wit/cleat.wit:209-212`). The floor holds `V.<param>` for each one, for example
`V.timeout-ms`. Each is required or `na` with a reason (`"n/a: any string is a valid signal name"`). A core-only export has pointer and
length parameters and no names, so its case file lists `params` by hand. **That list is not cross-checked.** It is the one floor a case
author can thin without a named `na`, and it applies to four identities: `cleat_start_detached`, `cleat_interrupt_requested`,
`cleat_json_parse` and `cleat_json_stringify`.

**The D slot: what a defer segment does with the call, decided per call from the tree.** There is no class default. Every call in K1-K4
declares its slot, the **path** in the engine that decides it, and a citation the guard checks against that path. The declaration lives
in the call's row of the **call table** (section 3.8), not in its case file, so every call has one from slice S1b-1 on, before its case
file is written. Four paths exist, read at `199f0636`:

| `by` | What decides it | Slot it allows | The cited line must | Example |
|---|---|---|---|---|
| `spec-refuse` | the call's step spec has a `Refuse:` field | `D3.answers` for `neverRefuse`. For a custom condition, **the one slot the call-table row declares**, with a `when` naming what the condition depends on; the `d0` run confirms it and never chooses it | be that `Refuse:` field, inside the spec literal whose `Name:` the row's `step` names | `durable-await-child`, `engine/children.go:316`; `durable-poll-update`, `engine/updater.go:126`: it refuses only when an update store is configured, so its row declares `D0.refused` with `"when": {"store": "update"}`, and every case crediting the slot must select the update store in its `host` block (a guard check); `durable-defer`, `engine/durablecalls.go:1079`: it refuses only when the stop point is armed, which `d0` never does, so its row declares `D3.answers` with `"when": {"stop_armed": false}`, and the armed refusal is `D0.registration` in `d0reg` |
| `spec-default` | the step spec has **no** `Refuse:` field and is not `effectPure`, so the dispatcher applies `stopBeforeNewWork` | `D0.refused` only | be the dispatcher's default line, the one containing `refused = s.stopBeforeNewWork()` (`engine/step_dispatcher.go:645`, inside the block at `:640-652`); the guard finds that line by content, and separately confirms the named spec literal has no `Refuse:` | `side-effect-recorded`: `engine/lifecycle.go:539-550`, `Effect: effectEffect` and no `Refuse:`; `durable-await-signals`: `engine/signaller.go:64-` and no `Refuse:` in that literal |
| `inline` | the call has no step spec, **or a `neverRefuse` step the gate sits ahead of** (the resumable wait, cleat#5183: the export refuses first and the step only ever sees a call the gate let through), and its host function calls `stopBeforeNewWork()` itself and returns `callSuspendSentinel` | `D0.refused` only | contain `stopBeforeNewWork()` | `durable-child-workflow` (`engine/children.go:167`), `durable-run-detached` (`engine/children.go:923`), `durable-schedule-invoke` (`engine/durablecalls.go:1260`), `durable-wait-for-event` and `durable-wait-for-event-resumable` (`engine/wait_for_event.go:139`, fresh only: `!s.isReplay &&`; the resumable row keeps its `neverRefuse` step, which is why `D0.refused` and not `D3.answers`) |
| `no-refusal` | no step spec and no refusal on its path | `D3.answers`, or `D0.suspends` for a wait that suspends instead | be the host function's `func` line (the guard cannot prove an absence; the `d0` run does) | `durable-poll-signal` (`engine/signaller.go:558-568`), `durable-poll-child` (`engine/children.go:422`); `durable-sleep` is `D0.suspends` (`engine/durablecalls.go:948`): it is never refused, and in a defer segment `canPark` returns false (`engine/park.go:139`), so `parkOrSuspend` refuses to park and the sleep suspends with its own status (`engine/durablecalls.go:1010-1017`) |

So the slot has three values, not two. **`D0.refused`**: the call entered the host and got the stop back without reaching an effect
boundary. **`D0.suspends`**: the call entered the host and suspended with its own reason. **`D3.answers`**: the call was answered and the
guest went on. Each is asserted from the dispatch trace in mode `d0` (section 3.6), whose expected sequence is generated from the declared
slot, so a wrong declaration fails at run time whatever the citation says.

**The spec list is re-derived, never counted here.** `grep -nE '^\s+Refuse: ' engine/*.go | grep -v _test` lists every `Refuse:` field
(the anchored pattern drops the three comment lines that the unanchored `grep -n 'Refuse: '` also returns, at `engine/schedules.go:301` and
`engine/step_dispatcher.go:422,484`), and `grep -nE '^var [A-Za-z]+ = stepSpec\{' engine/*.go | grep -v _test` lists every spec. Read the
`Name:` under each. Two refuse under a narrower condition than the default: `defer` only when the stop point is armed
(`engine/durablecalls.go:1079`), and `poll_update` only when there is an update store (`engine/updater.go:126`). Every other `Refuse:` field
is `neverRefuse`, and the wait among them is U9.

**Every step spec is claimed, by the call table.** Each call-table row names the call's step spec (`"step": "await_signals"`, or `null`
for a call with none). The guard lists every spec `Name:` with the second command above and fails if a spec is named by no row and not
listed in `calls.json` `unclaimed_specs` with a reason. That is what stops a call from declaring `inline` or `no-refusal` when it in fact
has a spec. Because the table is complete from S1b-1, this check holds on the tree from the slice that writes it, and does not wait for case
files. **Read at `199f0636`, every spec `Name:` the command prints belongs to a guest-reachable K1-K4 call** (the WIT function or core
export of the same name, `abiImportFor`'s convention below), so `unclaimed_specs` is written empty in S1b-1 and nothing drains it later. It
exists for a spec added afterwards that no call dispatches (an internal step), which must then be listed with its reason. As a second
derivation, the guard checks the row's core identity against its `step` by the convention the engine's own ABI test uses (`name` or
`cleat_` + `name`, with exceptions; `abiImportFor`, `engine/a_spec_result_matches_the_abi_return_packing_test.go:51-62`), so a `step` that
names the wrong spec disagrees with the row's identities.

**What `D3.answers` asserts for a `neverRefuse` wait is narrower than for a read.** For a read it means a value. For a wait the segment does
not refuse, the case asserts only that the call entered the host and the trace shows neither `stop` nor `refused: true` (section 5.4).
What the wait should answer instead (a value, as O1 answered on a component until cleat#5185, or a suspension) is U9. The summary matrix marks such a cell
`D3 (not-refused only)` so it is not read as the full contract.

| Class | Calls | Floor |
|---|---|---|
| **K1 recorded effect** | `durable-call`, `-call-retry`, `-call-heartbeat`, `durable-send`, `-schedule-invoke`, `-signal-workflow`, `-child-workflow`, `-child-workflow-with-options`, `-create-promise`, `-resolve-promise`, `-reject-promise`, `-schedule-cron`, `-delete-cron`, `-list-crons`, `-run-detached`, `fetch`, `plugin-call`, `plugin-call-streaming`, `side-effect`; core-only `cleat_start_detached` | `S.value`, the F code table, the D slot, `R.recorded`, `R.diverge`, `L.payload.at`, `L.payload.over`, the V parameter list, `N.no-store` |
| **K2 wait** | `durable-sleep`, `-await-signals`, `-await-child`, `-await-all-children`, `-await-any-child`, `-await-promise`, `-wait-for-event`, `-wait-for-event-resumable` | `S.value`, the F code table, `U.wait`, the D slot, `D1.stop`, `D1.wake`, `D2.continue`, `R.recorded`, `R.wake`, `L.timeout.neg`, `L.timeout.zero`, `L.timeout.max`, `L.timeout.wrap`, the V parameter list, `N.no-store` |
| **K3 read** | `durable-poll-signal`, `-poll-child`, `-poll-cancellation`, `-poll-update`, `get-scope`, `durable-workflow-id`, `-run-id`, `-version`, `-min-version`, `-now`, `-random`, `uuid`, `side-effect-recorded`, `durable-log`; core-only `cleat_interrupt_requested`, `cleat_json_parse`, `cleat_json_stringify` | `S.value`, `R.recorded`, the D slot |
| **K4 lifecycle and state** | `durable-continue-as-new`, `continue-as-new-versioned`, `durable-defer`, `-defer-phase`, `set-scope`, `durable-acquire-lock`, `-release-lock`, `set-query-state`, `durable-register-update-handler`, `-complete-update` | `S.value`, the F code table, the D slot, `R.recorded`, the V parameter list, `N.no-store` (continue-as-new in a defer body is refused: `tests/csharp/group_a_test.go:239`) |
| **K5 not guest-reachable** | core `cleat_poll_work`, `cleat_complete` (a third, `durable-register-query-handler` / `cleat_register_query_handler`, left with the export in cleat#4108) | none: `listed pending:` today (#4193); `permanent:` where the rule allows (amended by cleat#5125), pinned by name (section 6) |

Three per-call decisions that the floor cannot make, written here so they are not rediscovered:

- **`durable-log` records nothing.** `DurableLog` writes to the engine's logger and returns 0 without a step, and on replay returns 0 without
  logging (`engine/durablecalls.go:1150-1158`). Its `R.recorded` is therefore "the replay emits no log line", observed at the `log` effect
  boundary (section 3.5), not at a history row. It is a K3 read for refusal purposes too: it is not a step, so `stopBeforeNewWork` never sees it. **It is also the
  bracket carrier** (section 5.4), so its own K3 credits are earned only by **non-bracket** `durable-log` dispatches: a step `log` whose
  text does not carry the run's `cleat-hostcalls/<nonce>/` prefix. A bracket is labelled in the trace and is never a step's dispatch, so the
  carrier cannot credit itself; and a binding too broken to carry brackets fails the leg's bracket probe, which makes the leg UNMEASURED
  before any `durable-log` case runs.
- **K1 calls do not suspend**, so `D1`/`D2`/`U` are not in their floor. A K4 call that can suspend (`set-scope` on a busy object) adds them.
  `acquire-lock` does not suspend and does not add them.
- **`await-child` inside a drain on a component guest** was answered with an empty value, not a stop (O1, `ABI.md:714`), until cleat#5185 typed the three awaits
  `result<string, call-failure>`: a pending child is `err(suspended)` in every context now, and Python and C# raise their suspension on it. The three identities
  (`durable-await-child`, `-all-children`, `-any-child`) have no `known-failures.json` entry (their `g1` and `h` tuples, six per SDK, passed and the entries were deleted)
  and their `wit:` identities are `covered` for both. **Python is tier 1**
  (`tiers.yaml` `tier1.languages`), and no tier-1 entry remains: the carve-out for a recorded engine departure (section 7.5) has nothing in it.

**Non-deterministic reads** (`durable-now`, `-random`, `uuid`, `side-effect` with a value the closure computes) cannot state a `value`. Their
`want` is a **predicate** and a **relation**: `"shape": "u64" | "uuid" | "epoch-ms"` (`u64` and `epoch-ms` are each an unquoted JSON integer in [0, 2^64-1], and `epoch-ms` is unsigned; `uuid` is a quoted lower-case string), plus `"equal_across": ["fresh", "replay"]`, which the
runner checks by comparing the fresh outcome with the replay outcome of the same tuple. `uuid` is deterministic from its seed
(`python-sdk/wit/cleat.wit:474-476`), so it also states `"equal_across_steps": [0, 2]` for two calls with one seed (the C# `d_uuid` entry checks the same,
`packages/cleat-csharp/conformance/GroupD.cs:108-112`).

### 3.3 The case schema

One file per WIT function or core-only export, `tests/hostcalls/cases/<name>.json`; a file holds several cases. Section 8 sizes slices in
**case files** (one per identity) and says how many cases it expects separately. The files are strict JSON parsed with `encoding/json`; a
file that does not parse, or parses to zero cases, fails the guard (the vacuous-table rule `python-sdk/tests/test_quorum_conformance.py:27`
already states). Example, abbreviated:

```json
{
  "call": "durable-await-signals",
  "class": "K2",
  "requires": ["S.value", "U.wait", "D0.refused", "D1.stop", "D1.wake", "D2.continue", "R.recorded", "R.wake",
               "L.timeout.neg", "L.timeout.zero", "L.timeout.max", "L.timeout.wrap", "F.code7", "F.code8", "V.timeout-ms"],
  "na": { "N.no-store": "n/a: abbreviated example; the real file decides from the engine",
          "V.names": "n/a: any string is a valid signal name to wait for" },
  "codes": {
    "2": { "na": "n/a: a signal wait asks no service, so no service can be unavailable" },
    "6": { "na": "n/a: only cleat_call_retry returns code 6 (engine/durablecalls.go:601)" },
    "7": { "produced_at": "engine/memory.go:354" },
    "8": { "produced_at": "engine/flush.go:119" }
  },
  "cases": [
    {
      "id": "await-signals/zero-timeout-does-not-wait",
      "why": "cleat#4144/#4189: timeout <= 0 means do not wait",
      "host": { "signals": [] },
      "steps": [ { "op": "await_signals", "args": { "names": ["approve"], "timeout_ms": 0 } },
                 { "op": "service", "args": { "svc": "svc", "operation": "after" } } ],
      "credits": [ { "outcome": "L.timeout.zero", "step": "0" } ],
      "want": { "outcomes": [ { "kind": "timed_out" }, { "kind": "ok" } ],
                "effects": { "service": ["svc/after"], "signal_store.consume": [] },
                "suspended": false,
                "trace": {
                  "fresh":  { "sequence": ["open 0", "0 await_signals", "close 0", "open 1", "1 service", "close 1",
                                           "return", "end completed"],
                              "omitted": [] },
                  "replay": { "sequence": "fresh", "omitted": [] } } },
      "replay": { "expect": "recorded", "effects": { "service": [], "signal_store.consume": [] } }
    },
    {
      "id": "await-signals/defer-scaffold",
      "why": "the defer rule (ABI.md section 2.10c) with this call as the suspending body call",
      "scaffold": "defer",
      "steps": [ { "op": "await_signals", "args": { "names": ["approve"], "timeout_ms": 3600000 } } ],
      "credits": [ { "outcome": "D0.refused", "step": "x" }, { "outcome": "D1.stop", "step": "x" },
                   { "outcome": "D1.wake", "step": "x" }, { "outcome": "D2.continue", "step": "x" } ],
      "wake": { "deliver_signal": { "name": "approve", "payload": "{}" } }
    }
  ]
}
```

Legend. A real file has a credit for every ID in `requires` and a key in `codes` for every code 0-8, and the guard names what is missing.
**A case file carries no targets.** The identity each op must dispatch on each ABI is derived from the call table: the op is in exactly one
row's `ops`, and its target on ABI `a` is that row's identity on `a` (section 3.8). `requires`, `na` and `codes` are section 3.2. The call's class must equal its call-table row's; its step spec and D slot are **not** in the
case file, they are in that row (section 3.8). `host` selects stores
and scripts service responses and failures. `want.effects` names, per effect boundary, the accesses the run must make, in order. **`effects_unordered`** (a list of effect keys, on `want` and on `replay`) relaxes that order for the named keys only, which then compare as multisets: the same accesses in any order, duplicates counting, so `[a,a]` is not `[a,b]` (cleat#5187). It exists for one reason, a call whose engine reads are concurrent: `await_all_children` reads each child in its own goroutine, so two children make two `get` accesses in either order (measured `[c2,c1]` and then `[c1,c2]` on consecutive runs). Four rules keep it from hiding a deterministic order (`guard/unordered.go`): **U1** every named key is a key of the same block's `effects`; **U2** its list has at least two entries (one entry has no order, and the `"*"` wildcard is one); **U3** the (call, key) pair is in the guard's `concurrentReads` list, today only `durable-await-all-children` / `child`, so `await_any_child`, which reads sequentially in sorted order, keeps the ordered comparison; **U4** no key is named twice. A misspelling of the field is refused by the strict decoder like any other unknown key. The scaffold runs compare the ordered form: a scaffold tuple never reads a case's `effects` block (`ScaffoldEffects` builds its own), so the field cannot reach it. The answer's own order is a value in `want.outcomes` and stays ordered: an all-children answer lists the children in the order asked, and a case whose ids are not in sorted order asserts it. **`limit`** (`{"of": "payload"|"response", "bytes": N}`) sets one engine ceiling for the case's whole run (section 3.7), and a **`{"$fill": "at"|"over"|"at-json"|"over-json"}`** object stands for a string of exactly `bytes` or `bytes+1` bytes (the `-json` forms are the same sizes written as a JSON string document, for an argument the engine parses, such as a cron's `input`). It is legal in step arguments, in the raw `host.service`, `host.plugin`, `host.fetch` (nested in its reply document's `body`) and `host.schedules` blocks, in `wake` and in `want.answer` and `want.history`, and is expanded once, before anything else reads the case, so `parseHost`'s strict decoder and every later reader see only literals. `host.stores` also takes `no-promise-store`, which leaves the promise store out so the engine answers with its no-store refusal; a case that stores nothing a call could refuse on has no such spelling (the child store has none, because no call that credits `N.no-store` refuses on it: a child start with no store succeeds with a minted id). `replay` is
section 3.5. Step paths are strings: `"0"`, `"1"` for top-level steps, `"1.2"` for the third step of the body registered by step 1, and
`"x"` for the call under test in a scaffold (below).

**No case file is partial.** A case file is written whole, in the slice that writes its class: every floor ID has a credit or an `na`
with its real reason. An `na` never means "not written yet"; a call whose cases are not written has **no file**, and its call-table row says
`"cases": "pending: <why> #<issue>"` (section 3.8). That is why the case-file checks of section 6.1 can run on every file present from the
first slice that writes one.

**`credits` replaces a per-case list of outcome IDs.** Each credit names an outcome ID and the **step** whose dispatch earns it. A credit can
add `"layers": ["sdk", "host"]` for a V outcome, or for an L outcome whose answer on one ABI is an SDK refusal (the resumable wait's Go zero and negative timeout, its Python timeout above 100 years; section 5.4). It does **not** name modes.

**Which ABIs a case applies to is derived, and a case that stops applying fails rather than drops out.** Two derivations, from different
sources, must agree:

- **from the call table**: the call applies to ABI `a` if its row has an identity on `a`. For a case, `D(c)` is the set of ABIs on which
  **every** op the case uses has a target: each top-level step, each defer body's step, helpers and markers alike, all derived from the
  call table as above;
- **from the case file**: a case that applies to fewer ABIs than its call declares `"only_abi": { "abis": ["core"], "why": "<16+ chars>" }`.
  A case with no declaration claims every ABI its call has.

The guard fails, by case, step, op and ABI, when the two differ: an undeclared case whose op has no target on an ABI the call has ("case
`version/replay-helper` step `1` op `x` has no target on `core`, and the case declares no `only_abi`"), and a declaration that the call
table does not bear out. It then checks the floor **per ABI**: for every ABI the call has, every required outcome ID needs a credit in a
case that applies on that ABI, so a case that stops applying on one ABI cannot leave that ABI's floor short while another case of the same
call keeps the call in E ("`R.recorded` of `durable-version` has no credit in a case that applies on `core`"). The only per-ABI exception
is the **component-only outcome table** (`componentOnlyOutcomes`, `tests/hostcalls/guard/applicability.go`): `D0.registration` (section 3.6) and `L.timeout.wrap` (a `u64` above 2^63-1 has no `i64` spelling, cleat#5182), for which a core SDK has no tuple and the guard asks for no credit on `core`. The same per-ABI
floor is checked against E in the leg and the aggregate (section 7.4 step 1). So a step's target can disappear only by editing the call
table, where removing an identity fails the universe check (section 3.8), or by editing the case, where the change fails one of the two
checks above by name.

**A component-only outcome needs no split (cleat#5182).** A split is for one probe that both ABIs can state and answer differently. `L.timeout.wrap` is not that: 2^63 is no `i64`, so the
core ABI cannot state the probe at all, and a split would need a core half that states something else. So the outcome joins `D0.registration` in the component-only table, and a
non-split case that declares exactly `"only_abi": { "abis": ["component"] }` and credits **only** outcomes in that table is admitted and narrowed to the component ABI: the
call-table refusals below (redundant, not borne out) do not apply to it, because the reason is the outcome and not an op. A case that also credits an outcome a core SDK has, or
that declares `core`, is judged as any other `only_abi`. Every other `L.timeout.wrap` state on a core SDK stays `na` with its reason.

**A split: one probe the two ABIs answer differently (cleat#5166).** The call table can bear an `only_abi` out only when an op has no target on an
ABI. A call whose every op targets both (a fetch with an oversize body, an empty cron workflow name) has no such op, so `only_abi` on it was refused
as redundant and a probe the two ABIs answer in different words had no legal declaration. The declaration that is legal there is a **split**: two
ordinary cases, each with `"only_abi": { "abis": [...], "why": "...", "split": "<the other case's id>" }`, running one probe and expecting one answer
per ABI. `caseTargets` narrows a split half to the ABIs it declares and does nothing else; `checkSplits` (`guard/splits.go`) certifies the pair, before
the per-case loop, and a rejected half earns **no credit** (a violation recorded before the loop would otherwise be invisible to the loop's own test):

- **S1** a split sits only where `only_abi` would otherwise be refused as redundant: every op of the case has a target on every ABI of the call;
- **S2** the sibling exists in the same file and names this case back, and the two `abis` lists are disjoint and together are exactly the call's ABIs;
- **S3** the same probe: `scaffold`, `host`, `steps`, `replay.steps`, `limit` and `wake` are equal across the halves, compared after decoding
  (`host` fields are raw JSON and keep the file's whitespace);
- **S4** a real divergence: the halves' `want` differs, else the pair is one case with a restriction nobody needed;
- **S5** the same claim: both halves credit the same outcomes. A split cannot express an outcome that exists on one ABI only, so a code one ABI
  never produces stays an `na` with that reason (it cannot be credited per call: the F code rows are per call and each ABI must earn every
  required one).

The aggregate applies the same derivation: a covered identity's `checkCovered` skips a case that does not apply on the SDK's ABI, so a leg is never
reported as missing the other half's tuples. Where the two ABIs answer alike (a raise, with no code on either), no split is wanted and the case
carries no `only_abi` at all.

**Handles: a call whose argument is a value another call returned.** `durable-await-child`, `-poll-child`, `-await-all-children` and
`-await-any-child` take run ids a child start returns; `durable-await-promise`, `-resolve-promise` and `-reject-promise` take the
"generated promise ID" `durable-create-promise` returns (`python-sdk/wit/cleat.wit:243-263`, `:303-331`). (`durable-release-lock` takes
a key the caller chooses, `:337-340`, so it needs no handle, only a held lock, which is the lock seed below.) `args` are otherwise
literals, and the defer scaffolds have no room for a producing step: in `d0` any call placed before X is itself the first fresh body call
and is refused, and in `g1`, `g2` and `h` X sits at `1.1` after one marker (section 3.6). Two mechanisms, and which one a case may use
depends on its modes:

| Mechanism | Written as | Who resolves it | Allowed in |
|---|---|---|---|
| **host seed** | `host.seed`: `{ "child:c1": {"state": "running"} }`, `{ "child:c2": {"state": "completed", "result": "\"r\""} }`, `{ "promise:p1": {"state": "pending"} }`, `{ "lock:k1": {"holder": "self"} }`; in `args`, `{"$handle": "c1"}` | **the runner**: before the run it creates the object in its fake store under an id derived from the case id and the name, owned by the run's workflow id, reads it back through **every** store method the engine calls for that object (`GetChildResult`, `engine/children.go:335`, `:437`, and, for a terminal child, `GetChildCompletedAtMs`, `:460`; `GetPromise`, `engine/promises.go:258`) and requires the seeded state, then replaces each `$handle` with the literal id before the step list goes to the guest. The guest sees only literals, so its input is still the step list alone (section 3.4). The name-to-id map is written into the result file | every mode, and the **only** one the scaffold modes `d0`, `d0reg`, `g1`, `g2` and `h` may use |
| **step-output reference** | in `args`, `{"$from": "0"}`: the `value` of the `ok` outcome of step `0` | **the guest**, at call time, from its own outcome list: the one piece of plumbing every guest carries beyond its op table, written once per guest | `fresh`, `replay` and `wake` only. It is what shows produce-then-use, for example that the id `create-promise` returned is accepted by `resolve-promise` and `await-promise` in the same run, which a seed cannot show |

**A terminal child seed carries a completion instant, and the runner chooses it.** `PollChild` does not answer from `GetChildResult`
alone. For a terminal child it also asks `GetChildCompletedAtMs` and compares that instant with the parent's durable time `s.nowMs`
(`engine/children.go:460-486`): a terminal child with no instant answers `failed`, "child is complete but has no completion timestamp"
(`engine/children.go:465-485`), and one whose instant is after `s.nowMs` answers `running` (`engine/children.go:486-488`). A seed checked through `GetChildResult` alone could
therefore pass its read-back and still poll as `failed` or `running`. So:

- **the runner pins the parent's durable start.** Every engine it builds for a tuple (fresh, replay, wake and every scaffold mode) gets
  `engine.WithWorkflowStartTime(S0)` (`engine/engine.go:1107-1108`), where `S0` is the runner's wall clock read once when the tuple
  starts and written into the result file. `seedNowMs` returns `S0` for an empty history and a replayed one alike
  (`engine/engine.go:1142-1145`), and durable time only moves forward from it: a record stamped earlier than `s.nowMs` is lifted to it
  (`engine/lifecycle.go:296-298`) and a sleep advances it (`engine/durablecalls.go:985`). So `s.nowMs >= S0` at every call in the tuple.
  `S0` is read from the wall clock, not fixed, because a sleep's deadline is `s.nowMs` plus its duration compared with the wall clock
  (`engine/durablecalls.go:985-987`): a fixed past `S0` would make `sleep(60000)` already elapsed and break every suspending template.
  **Pinning makes every tuple run the worker's configuration**: the worker passes `WithWorkflowStartTime`, and `seedNowMs`'s comment
  (`engine/engine.go:1134-1141`) records that only an embedder with no start time replays a `Now()` read before an answered await later
  than the live run read it (measured there at +131 to +148 ms). That path (`cleat run`, embedded use) is therefore **not** what these
  tuples measure, and no `now` or `random` credit says anything about it (section 9). The rule test's arms pass no start time
  (`engine/defer_suspension_rule_test.go:104-117`); whether that difference changes any token is
  UNMEASURED until S4's Go sleep cross-check (section 3.6), which is the comparison that would show it;
- **every terminal child seed** (`completed` or `failed`) is written with `completed_at = S0 - 1000`. The case has no field for it, so no
  case can choose an instant that changes the answer; a `running` seed has none (`ok = false`, as a live row has,
  `engine/store_children.go:407-408`);
- **the read-back is both reads `PollChild` makes**: `GetChildResult` returns the seeded state and result, **and** `GetChildCompletedAtMs`
  returns `ok = true` and exactly `S0 - 1000`. Either read disagreeing makes the tuple UNMEASURED, naming the seed, the read and both
  values ("seed `c2`: `GetChildCompletedAtMs` ok=false, want `S0-1000`; `PollChild` would answer `failed`"), never a pass;
- **a child that a `wake` block completes is awaited, never polled.** `AwaitChild` reads `GetChildResult` only (`engine/children.go:335`),
  while a poll after a wake would compare an instant written at the wake with a durable time replayed from the fresh run's records, which is
  #847's question (the note above `PollChild`, `engine/children.go:385-394`) and not this suite's. The guard rejects a `poll_child` step
  whose handle a `wake` block settles.

**The answer is read from the trace, because a stopped run writes no outcomes.** In `d0` the run stops at step `2`, so the guest never
writes its outcome list (section 3.4), and `1 X`, `close 1` reads the same whether `PollChild` answered `completed`, `failed` or `running`.
So a `D3.answers` credit on a handle-taking X is checked against the trace's `answer` for X's dispatch (section 5.4), the string the host
handed the guest, under the assertion `answer@<path>` (section 7.5). With the seed above, `durable-poll-child`'s answer is
`{"status":"completed","result":"\"r\""}`: `pollResult.Result` is a `string` (`engine/children.go:428`), so the seed's result text, the
JSON `"r"` that a child returning the string `r` stores, reaches the guest unchanged and is marshalled as a string. The two ways a seed can
be wrong read `{"status":"failed",…}` and `{"status":"running"}`.

**No scaffold gets a prelude.** A seed replaces it, and a prelude in `d0` would itself be the first fresh call and be refused. The guard
rejects a `$from` in a case whose credits derive a scaffold mode, a `$from` naming a step that is not earlier in the same body, and a
`$handle` naming no seed.

**An unknown handle is not a wait, so no `U` or `D` credit may use one.** Read in the tree: Postgres answers a child run id it has no row
for with an empty outcome and no error (`engine/store_children.go:235-236`), which `PollChild` reports as `running` (`engine/children.go:450`),
and a promise id it has no row for as `pending` (`engine/store_promises.go:159-160`). So an await on an unknown handle suspends exactly as
an await on a live one does, and a `U.wait` or `D1.stop` asserted that way would pass whether or not the handle reached the host. Hence:

- **`D3.answers`** with a handle means the call was answered **for the seeded object(s)**: the seed is in a terminal state (a child
  `completed` or `failed`, with the runner's completion instant, a promise `resolved` or `rejected`) whose answer differs from an unknown
  id's, and the case states that answer, compared with the trace's `answer` for X's dispatch (`answer@<path>`, above); for a list
  parameter the answered seed is the member the wait settles (below);
- **`U.wait`, `D1.stop` and `D2.continue`** with a handle mean the call suspended on the seeded object(s) named by the step's **ordered
  `$handle` list** — one id for a single-id parameter, one or more for a list parameter (`durable-await-all-children`,
  `durable-await-any-child`, section 5.4's `handle_in`) — and the case's `wake` block settles **those same seeds by name**, so the `wake`
  or `g2` tuple shows the settled value arriving; a handle that resolved to a different id, or a member list differing in order or length
  from the input list, is not the seeded input and fails at that member. For `durable-await-all-children`, the wake settles **every** seed
  in the input list before the call answers (all children terminal, `engine/children.go:740-800`); for `durable-await-any-child`, the wake
  settles at least one seed in the input list and the answer names that settled member (one terminal child, `engine/children.go:600-639`).
  The positive two-child wake expectation is stated in the case: for `await-all-children`, both children in input order; for
  `await-any-child`, the settled member's outcome. A wrong-member control (one member replaced or reordered) proves the comparison itself:
  the call still suspends on the unknown/other member and the case loses the credit at the `handle_in` index, not merely because an
  id is unknown;
- **`D2.continue` has no wake of its own** (`h` ends after the older body runs), so a handle-taking `D2.continue` credit is earned only together with a **same-seed companion**: the case must also credit `U.wait` or `D1.stop` for the same call and the same ordered `$handle` list, whose `wake` settles those seeds under the rule above. The guard rejects a handle-taking `D2.continue` with no such companion. The runner also records the handle input X received at the `h` dispatch (`handle_in`, a trace field captured by S1a at the ABI boundary like `pair_in`, section 5.4) and requires its list to equal the seeded-id list of the step's `$handle` names, in order and with its length. S4, where the `h` template exists, pins a wrong-handle control (section 6.2): X is given an id seeded nowhere (for a list call, a list with one wrong or reordered member), still suspends, and the older body still runs, and the case loses `D2.continue` on `handle_in`;
- a handle the host does not know is written `{"$unknown": "x"}` (an id seeded nowhere). It may be used only by an outcome that names it
  (`S.unknown-handle`, or an `F` code), in `fresh` and `replay`, and the case cites the store line that produces the answer. The runner's
  fake stores answer an unknown id as the Postgres store does, cited above; the fakes' self-test pins it (section 6.2).

**There is no `modes` field.** The modes a case runs are derived from its credits by one table in the runner, so deleting a mode from a case
file is not something an edit can do:

| Outcome IDs | Modes the runner must run for the credit | Where that mode's expected trace comes from | Block the case must supply |
|---|---|---|---|
| `S.*`, `F.*`, `L.*`, `V.*`, `N.*`, `R.recorded`, `R.reenter`, `R.diverge` | `fresh` and `replay` | `want.trace.fresh` and `want.trace.replay`, written in the case | `replay` |
| `I.*` | `wake` only | `want.trace.wake`, written in the case (a re-entry exists only where an update is pending at a wake, and only the wake replay applies a wake block, so a case crediting only `I.*` derives that one tuple, cleat#5183) | `wake` |
| `U.*`, `R.wake` | `fresh` and `wake` | `want.trace.fresh` and `want.trace.wake`, written in the case | `wake` |
| `D0.refused`, `D0.suspends`, `D3.answers` | `d0` | the runner's `d0` template, generated from the `d_slot` in the call's call-table row (sections 3.6, 3.8) | none: the scaffold is the runner's; the case supplies only the call under test |
| `D0.registration` | `d0reg` | the runner's `d0reg` template (section 3.6) | none |
| `D1.stop`, `D1.wake` | `g1` and `g2` | the runner's `g1` and `g2` templates | `wake` (applied to `g2`) |
| `D2.continue` | `h` | the runner's `h` template | none |

**The expected trace is stated per mode, before the run, and never derived from what the run did** (section 5.4). For a mode the case
writes, `want.trace.<mode>` is a literal `sequence` and an `omitted` list. `"sequence": "fresh"` in another mode means "the same tokens as
`fresh`", which the guard expands before checking, so it is still literal. For a scaffold mode the runner generates both from a fixed
template and the call's declared `d_slot`. Either way the guard checks, for every mode a case's credits derive:

- every step path in the script (including each defer body's steps) appears in exactly one of `sequence` (as `open <path>`) and `omitted`.
  A scripted step that a correct run does not reach is therefore **named** as omitted, and a step that is in neither fails the guard;
- the last token is an `end` token, and a stop token (`refused stop`, `stop` or `suspends`) is followed by no `open` of a later step in the
  same body;
- **the bracket rule is per body, not per sequence.** A *body* is the top-level script (step paths with no `.`) or one defer body `p` (paths
  `p.<k>`); the top-level body runs in the workflow, each defer body in the drain (host or guest) that runs it. **Within each body**, at most
  one step has an `open` with no matching `close`, and that step's dispatch token carries a stop token; every other step of that body that is
  in `sequence` is closed. So a template may leave one step unclosed **per body**, and the `h` template (section 3.6) leaves two by
  construction: `2` in the top-level body (`2 service refused stop`, the frontier refusal before the host drain) and `1.1` in defer body `1`
  (`1.1 X suspends`, inside the drain), while defer body `0`, which the host drain runs next, closes `0.0`. A rule counting unclosed steps over
  the whole sequence would reject that literal template before it ran, and D2 could never be measured. The rule per body rejects exactly the
  missing close it exists for: an unclosed step whose dispatch carries no stop token, or a second unclosed step in the same body. Section
  6.2 pins both directions on the literal `h` sequence.

So D0's scripted `after` step is in `omitted`, and G1's `newer_after` and the whole OLDER body are in `omitted`, by name (section 3.6).

The table is Go code in the runner, and the guard's self-test pins every row, every column (section 6.2), so changing it changes a reviewed
test, not a data file. A case whose credits derive a mode whose block column is not `none`, and which lacks that block, fails the guard by
name; that covers `wake` for the `g2` row as well as for `U.*`.

### 3.4 The outcome vocabulary, and what a stopped run reports instead

Every SDK's native result is normalised by its script guest into one of a closed set, so the runner never sees a language. **The guest's
input is the step list and nothing else.** `want` never crosses into the guest, so the adapter cannot shape an outcome to fit an
expectation. Its mapping from a native result to an outcome is a function of the native result alone:

| `kind` | Meaning | Fields |
|---|---|---|
| `ok` | a value | `value` (decoded JSON); `empty: true` if the value was the empty string, which is **not** `timed_out` |
| `raised` | the SDK reported a **failure** | only the fields the SDK's public error exposes: `retryable` (bool), `code` (0-8), `text`. A field the SDK does not expose is **absent**, never filled in (below) |
| `interrupted` | the raw resumable wait returned code 9; reported only by a guest whose SDK exposes the raw outcome | `deadline_ms`, `attempt` |
| `timed_out` | a wait ended by its timeout | none |
| `not_found` / `rejected` | `not_found` is the named end of a poll. **`rejected` is rendered by no guest** (cleat#5227): a rejected promise, a failed any-child winner and a failed polled child each have one stated outcome, below | none / `reason` |
| `unsupported` | the SDK has no binding for this op | none; a first-class status, as `statusUnsupported` is (`tests/plugin-harness/hostcall_harness_test.go:73`): a missing binding is not an error and not a pass, and it is accepted **only** for an identity the SDK declares in `expected_unsupported` (below) |

**A rejected promise, a failed winner and a failed child each have one answer on every guest (cleat#5227).** They were three different answers across the SDKs (a raise on Go, a returned value on C# and Python), because each guest rendered what its SDK happened to hand back. The rows:

| the engine's answer | the outcome, on all six guests | why |
|---|---|---|
| a promise settled `rejected` (`await_promise`) | `raised`, the reason in `text` | on the core ABI the result word cannot carry a rejection: a rejection and a host error both pack errCode 1 (`engine/promises.go`), so a core guest could tell `rejected` from `raised` only by reading the text, which this section forbids. `raised` is the one answer all six can give from the native result alone. The component SDKs, which do carry the distinction (C# `PromiseResult.Rejected`, Python `PromiseResult.rejected`), state the same raise from that flag |
| an any-child winner that failed (`await_any_child`) | `ok` `{"run_id", "error"}` | the winner is an answer, not a host error: the engine's document carries `run_id` and `error`, and a host error carries no run id. Go recovers it from the adapter's `(run id, "", err)`, TypeScript from the child run id its SDK tags on the rejection |
| a polled child that failed (`poll_child`) | `ok` `{"status":"failed","error"}` | the poll answers a document, and a store that could not answer is a host error (`engine/children.go`), which stays a `raised`. Go recovers it from the adapter's `("failed", result, err)` |

The `rejected` kind stays in the vocabulary and is rendered by no guest; a case that stated it would fail every leg.

**`unsupported` is accepted only where it was declared beforehand.** A guest that loses a working binding (an arm deleted, a binding
renamed in the SDK) reports `unsupported` for every tuple of that identity. Before the gated milestone no identity is `covered` (section
6.4), so no covered-row check exists to notice, and a status that is "not a pass" would still let the leg go green. So each SDK's inventory
entry (section 6.1) carries `expected_unsupported`, a map from identity to `"pending: <why> #<issue>"` or, where the SDK's `permanentFor`
allowlist records a departure, `"permanent: <why>"` (amended by cleat#5125). It is written by **reading that
SDK's binding source**, with the command in the reason, and never copied from a run's results. The rules, applied by the leg's `TestMain`
(section 7.4 step 3) and again by the aggregate over O (section 7.4 step 5.3), each by name:

- **`unsupported` is a step's status first, and a tuple takes it only from a credited step.** A tuple reports `unsupported` only when
  every step that reported `unsupported` is a **credited** step: one a credit of the case names, whose op is therefore in the case's own
  call-table row (section 3.3). An `unsupported` at any other step (a helper, a marker, a defer-body step that no credit names) **fails**
  the tuple, whatever the SDK declares: "helper op `json_parse` is declared unsupported on `go` (`core:cleat_json_parse`) and is used by
  case `<case>` step `1`, which no credit names; the case's credits (`R.recorded` of `<call>`) cannot be earned on `go`". A declaration
  excuses a gap in the call under test, never a gap in the scaffolding around a different call's test: otherwise one SDK's declared gap
  would erase another call's required outcome while both completeness checks stayed green, because section 7.4 step 1 counts a tuple in E
  whatever its status. The repair for such a case is a helper the SDK binds;
- a tuple whose status is `unsupported` for an identity **not** in its SDK's `expected_unsupported` fails: "unexpected unsupported: `<sdk>`
  has no binding for `<identity>` (op `<op>`, step `<path>`, case `<case>`)". This is the rule that catches a binding regression even while every
  identity is still `listed` (`pending:` or a permanent record);
- an identity in `expected_unsupported` that has any tuple in E whose status is not `unsupported` fails as **stale** ("the binding exists:
  delete the entry"), so the map only shrinks, as the ledger does (section 7.5);
- an identity in `expected_unsupported` must be `listed` in the same SDK's inventory with a `pending:` reason carrying the **same** issue
  number, or with a `permanent:` reason of the same text under that SDK's `permanentFor` allowlist (a tree row, section 6.1), so an expected gap
  is never also a coverage claim. S8's predicate counts each `pending:` entry as blocking promotion; a permanent entry does not, and for an identity
  with tuples cannot hide a binding (the stale rule above fails a tuple of a declared identity whose status is not `unsupported`). `fetch` has
  tuples since its case file (cleat#5166), so Go's permanent `core:cleat_fetch` is under that rule: deleting the record turns Go's fetch tuples into
  `unexpected unsupported`, measured when the row was flipped. `defer_phase` had no tuples until cleat#5192 gave Go and Python a public binding (`DeferPhase`, `defer_phase`) and its row a case file;
  Rust and Java followed in cleat#5242, and C# in cleat#5206 (`HostCalls.DeferPhase`), so no SDK declares the identity in `expected_unsupported` for want of a binding now; TypeScript's is a `permanent:` record (cleat#5239) (amended by cleat#5192 and cleat#5206).

**Go's are read already, and the tree records them.** `notDeclaredForGo` (`wasm/hostfunctions_completeness_test.go:18`) lists the host
calls the engine registers that no Go `HostCalls` method reaches, each with its reason, and a test there fails if an entry goes stale.
Six of its entries were identities of this suite, five are now (`core:cleat_defer_phase` left in cleat#5192), and S1b-1 declares each in Go's `expected_unsupported`, quoting that reason; cleat#5125
records each as a `permanent:` departure cited back to these lines, so none carries an issue (amended by cleat#5125 and cleat#5192):

| Identity (class) | Read at | Why Go never dispatches it |
|---|---|---|
| `core:cleat_uuid` (K3, required from S1b-2) | `wasm/hostfunctions_completeness_test.go:44`; `cleat/runtime_workflow.go:229-237` | `HostCallsImpl.UUID` derives the value in Go: SHA-256 over the workflow id (`h.WorkflowID()`, itself a host call for `core:cleat_workflow_id`) and the seed, so it never dispatches `core:cleat_uuid` |
| `core:cleat_json_parse`, `core:cleat_json_stringify` (K3) | `wasm/hostfunctions_completeness_test.go:45-46` | Go uses `encoding/json`; there is no method. This settles what this section left UNMEASURED before: the generator's import list (`wasm/generator.go:437-450`) is not a binding |
| `core:cleat_interrupt_requested` (K3) | `wasm/hostfunctions_completeness_test.go:40`; and `grep -rn 'cleat_interrupt' cleat wasm cmd/cleat \| grep -v _test` prints nothing | no Go binding; a Go workflow keeps the hard kill |
| `core:cleat_fetch` (K1) | `wasm/hostfunctions_completeness_test.go:49` | the `Fetch*` methods dispatch `cleat_call`, so a Go `fetch` step would show `!core:cleat_call` inside its brackets, never `cleat_fetch` |
| `core:cleat_wait_for_event` (K2), cleat#5181 | `wasm/wait_for_event_hooks_test.go:13` (the assertion; **not** in `notDeclaredForGo`, the import is declared and the SDK reaches the resumable one) | a compiled Go module imports **both** waits (`wasm/usage.go` maps `WaitForEvent` to the plain import and `compositeRequires` adds the resumable one), so the adapter sets both hooks and `HostCallsImpl.WaitForEvent` takes the resumable branch first (`cleat/runtime_signals.go`); `TestWaitForEventDispatchesOnlyTheResumableHookWhenBothAreSet` pins the order, and the `wasm/` test fails if the pairing stops, which is the day this record turns false |
| `core:cleat_defer_phase` (K4), until cleat#5192 | the entry left `wasm/hostfunctions_completeness_test.go` when `wasm/usage.go` mapped it to `DeferPhase` | the generated defer table still calls it around a drain, an `ambient.outside` dispatch (section 5.4); since cleat#5192 Go's `h.DeferPhase` also dispatches it as a step, so its tuples run and pass |

**None of the five earns Go any evidence.** The Go guest has no arm for these ops: an arm calling `h.UUID(seed)` would dispatch
`core:cleat_workflow_id`, not `core:cleat_uuid`, inside its brackets, which is a dispatch of the wrong identity, not a conformance result, so
the arm is deliberately absent and the tuple reports `unsupported`. An `unsupported` tuple earns no credit in any mode, so `core:cleat_uuid` contributes nothing to Go's
dispatch, replay or D0 evidence, and the identity stays `listed` with a `permanent:` record under Go's `permanentFor` allowlist, which S8's
predicate does not count as blocking (amended by cleat#5125). If a Go binding later reaches one of them, its arm is added, its tuples pass, and the entry is **stale** and fails until it is deleted (this happened to `core:cleat_defer_phase` in cleat#5192: `DeferPhase`, an arm, and the entry gone). The K3
three are in Go's E from S1b-2, because their rows are `required` and have a `core` identity, so the rule above is exercised from the first
Go run. The other SDKs' entries are written by their own slices (S2, S5, S6), by the same reading.

**A failure is asserted at two layers, and the layers do not share a source.**

| Layer | Observed by | Asserts | Applies to |
|---|---|---|---|
| **ABI** (`want.abi` per step) | the runner, from the dispatch trace (section 5.4): the code the host function returned at that step, decoded inside the engine with the step's declared result layout (`engine/step_dispatcher.go:66-77,218-220`); for a component, the `code` of the returned `call-failure` (`python-sdk/wit/cleat.wit:30-64`) | the host returned code *n* at this step, and the step was not refused | every SDK, whatever it exposes |
| **SDK** (`want.outcomes`) | the guest's outcome for that step | `kind: raised`, never a value, and each field in the SDK's **failure surface** equals the case's | the fields that SDK exposes |

Each SDK's failure surface is declared once, in the inventory (section 6.1), with a citation:

| SDK | exposes | Evidence |
|---|---|---|
| Go | `code`, `retryable`, `text` | `CallErrorCode` and `Retryable()` (`cleat/runtime.go:521`; `cleat/callerror_contract_test.go:97-105`) |
| Python | `code`, `retryable`, `text` | distinct classes per code (`python-sdk/tests/test_call_outcomes.py:69-81`) |
| Rust, Java, C# | `code`, `retryable`, `text` | the decoded failure word (section 2.1); confirmed per SDK in its slice |
| TypeScript | `code`, `retryable`, `text` | `settle` rejects with `new CleatError(r.err, r.code)`, and `CleatError` derives `retryable` from the code (codes 1 and 2), as Go and Python do. The envelope carries `code` for the three durable-call bindings only (plugin `coded`, over the cleat-sdk `coded_call*` functions); every other binding hands its failure over as a message string (`crates/cleat-js-plugin/src/groups/plugins.rs:88`), so for those the guest reports `text` alone. Before cleat#5196 TypeScript was `text` only |

**A field the SDK does not expose is a recorded gap, not a field to make up.** The TypeScript inventory row carried
`"failure_gaps": { "code": "pending: <why> #<issue>", "retryable": "pending: <why> #<issue>" }` until cleat#5196 closed both; the rule below is unchanged, and an SDK with an open gap carries one in that form (Java and Rust carried one until cleat#5208 and cleat#5197 closed them).
The runner compares every field in the surface and **fails a guest outcome that carries a field outside it**: an adapter for an SDK whose surface lacks `code` that
reports one has derived it from text, or from somewhere worse, and that is the fabrication this rule exists to stop. The ABI layer
still checks the code for every SDK, so an engine that returns the wrong code is caught on all of them. What an SDK with a gap cannot show
is whether the right code reaches the workflow, and the gap says so (TypeScript's said so until cleat#5196). **Promotion disposition:** S8's predicate counts each `failure_gaps`
entry as blocking promotion, so a gap is visible in #4185's bar until it is fixed or #4185 accepts it in writing.

**A stop has no `kind`.** A step that stops the guest (a suspension, a frontier refusal) unwinds the guest through its SDK's entry wrapper,
so the guest never writes an outcome array: the guest must not catch the stop (`ABI.md:701` lists each SDK's signal), and a guest that did
could not then be trusted to report it. So a case whose run stops states **host-side** expectations only:

- `want.suspended`: `{ "reason_contains": "<text>" }` or `false`, read from the engine's `SuspendResult` (as `deferSuspensionArm.Suspended`
  is, `engine/defer_suspension_rule_test.go:55`);
- `want.effects`: the accesses at each effect boundary, including **marker** calls (`service` steps the case places before and after the step
  under test, and inside each defer body, so the host sees how far the guest and each drain got);
- `want.history`: per-event assertions the runner reads from the recorded history (`in_defer_phase` on a defer body's call,
  `tests/csharp/defer_test.go:54-62`).

The outcomes of the steps **before** a stop are still observable, because each is followed by its marker. **Text is compared by the host's
own words**: the host script chooses failure text, so `text_contains` names text the case put there, never an SDK's wording.

### 3.5 Replay: per-case observations at the effect boundaries

A blanket "same outcomes, zero new service calls" is wrong in both directions: it misses writes to stores (a replayed signal wait that
consumed the signal again makes no service call), and it rejects replay paths that re-enter the host on purpose.
`TestSetScopeReplayOfRecordedFailureRetriesAcquisition` (`engine/scope_acquire_failure_test.go:128-150`) is one: a replay over a recorded
failed acquisition must acquire again.

So each case's `replay` block states one of four expectations, and its `effects` per boundary:

| `expect` | When | Runner asserts |
|---|---|---|
| `recorded` | the call finished in the fresh run | same outcomes; **zero** accesses at every boundary the case names (service caller, each fake store's write log, the plugin observer, the `log` handler) |
| `reenter` | the recorded outcome is one the engine retries on replay (the recorded scope-acquisition failure) | the listed accesses happen, and only those |
| `wake` | the fresh run suspended at the call | the runner applies the case's `wake` block (deliver the signal, settle the promise, finish the child, free a seeded lock, queue an update request (`enqueue_update`, after the fresh run, so the replay is the first to meet it, cleat#5183), or a clock an hour on, as arm G2 does with `WithClock`, `engine/defer_suspension_rule_test.go:116-117`); outcomes from the wake; accesses = the later steps only |
| `diverge` | a variant swaps the recorded call or its arguments | an error naming the mismatch, as `group_g_test.go:236`, `group_f_test.go:141` and `group_g_test.go:325` do for C# |

**Effect boundaries are counted through the fakes, not inferred.** The runner's fakes (moved once from `tests/csharp`, except the promise and child stores, which are rewritten keyed, section 5.3: `recordingCaller`,
`conformance_harness_test.go:39`, and the group tests' stores, `fakeSignalStore` in `group_b_test.go`, `newFakeKeyStore` in
`group_d_test.go`) each keep an ordered write log, and the plugin boundary is observed with `engine.WithPluginCallObserver`
(`engine/engine.go:340`). The **`log`** boundary is the engine's logger: the runner builds the engine with `engine.WithLogger`
(`engine/engine.go:1162`) over a `slog.Handler` that appends each record carrying `source=workflow`, the attribute `DurableLog` sets
(`engine/durablecalls.go:1154-1156`), to an ordered write log, leaving out records whose message carries the run's bracket prefix (section
5.4). S1b-2 writes that handler with the runner. A boundary a case does not name is still checked: it must have **no** accesses, so a call that writes somewhere the
case did not anticipate fails rather than passes.

### 3.6 The defer scenarios, each with its expected sequence written down before the run

ABI.md section 2.10c requires opposite behaviour from the two drains (`ABI.md:703-704`), and `python-sdk/wit/cleat.wit:32-40` describes a
third thing, the refusal of the workflow body itself. The suite keeps them apart. All of them are already set up in the tree, by
`runDeferSuspensionArms` (`engine/defer_suspension_rule_test.go:74-123`); the runner generalises that setup from one fixed suspending call
(`cleat_sleep(60000ms)`, `:40`) to every call that can stop or suspend.

**A correct stop omits scripted steps, so the expected sequence is per mode and is fixed before the run.** Comparing a stopped run with its
full script would fail every correct stop; comparing it with "whatever ran before the stop" would pass every early stop. Neither is a
check. So each scaffold mode has a **template**: a literal token sequence (section 5.4's vocabulary), an `omitted` list naming every
scripted step a correct run does not reach, the terminal token, the host drain transition where there is one, and the effects. The runner
fills in only the call under test, `X`, and X's flags, which come from the call's declared `d_slot` (section 3.2), never from the run. An
early stop produces a shorter observed sequence, which is not equal to the template, and the mismatch is named at the first differing
token. A run that goes on past where it should stop produces a longer one, and fails the same way.

**The scaffold.** One script for `g1`, `g2` and `h`, as the rule's fixture: step `0` registers OLDER, whose body is `0.0 service older`;
step `1` registers NEWER, whose body is `1.0 service newer_before`, `1.1 X`, `1.2 service newer_after`; step `2` is `service body`; then
the script returns. `d0` uses a shorter script: step `0` registers a body `0.0 service cleanup`, step `1` is X, step `2` is
`service after`.

**X's arguments, when X takes a handle, come from a host seed and from nothing else** (section 3.3). The scaffolds have no prelude and no
slot for a producing step, and need none: the runner creates the child, promise or lock before the segment runs, so in `d0` X is still
the first fresh body call, and in `g1`, `g2` and `h` it is still `1.1`. A `$from` in a scaffold case is rejected by the guard. The seed's
state is part of the case and decides what the slot means: `durable-poll-child`'s `d0` (`D3.answers`, written in S1b-2) seeds a
`completed` child with a result, written with the runner's completion instant and read back through both reads `PollChild` makes
(section 3.3), and expects that result as X's `answer`, which an unknown run id (answered `running`) cannot produce; S4's
`durable-await-child` and `durable-await-promise` as X in `g1`, `g2` and `h` seed a `running` child or a `pending` promise, and their
`wake` blocks complete or resolve that seed by name, so the `g2` tuple shows the seeded value arriving.

**The templates.** `X` is the target op; `[f]` is X's flag set from the `d_slot`, written in the **canonical flag order of section 5.4**
(`refused`, `stop`, `suspends`, `code=<n>`), which is the order the runner writes an observed token in, so a template token and an observed
one are compared as strings. For `D0.refused` it is `refused stop` when `by` is `spec-refuse` or `spec-default`, and `stop` when `by` is
`inline` (no dispatcher decision, so `refused` is absent); for `D0.suspends` it is `suspends`. So the `d0` row for `durable-call` (a
`spec-default` call) reads `1 call refused stop`. For `g1`, `g2` and `h`, X is the suspending call and its flag is `suspends`, or `stop suspends` for an op in `sentinelSuspend` (`await_signals`, `await_promise`: their `g1` row is `1.1 X stop suspends`, the engine's suspend word recorded as a stop, cleat#5184) and for a contended `set_scope` inside a drain. `wait_for_event_resumable` is `stop suspends` in EVERY mode it suspends in, not only in a drain: `waitForEventLoop` returns `callSuspendSentinel` whenever the session is suspended, whatever the await answered (`engine/wait_for_event.go:253-266`), so its fresh trace outside any drain reads `X stop suspends` too (it is in `stopWordInADeferDrain` for the drain-scoped tables, and unlike `set_scope` it has no ordinary-word mode). Of those, the two `sentinelSuspend` ops have no `h` row: a HOST-run drain is answered with the timeout word on purpose, so the body goes on and `D2.continue` is `na` for them (ABI.md:724 states why; cleat#933).

**A flag with no source, wherever a template expects it.** The `stop` flag has a source only where the identity's return path can carry
the stop: every core function, through the wrapper; and on a component, a callback whose result can carry one by either of two paths:
**a call outcome**, because a stop handed to a component guest through a `result<…, call-failure>` becomes `callOutcome{suspended: true}` and is written by
`setResultCallOutcome` (section 5.4, `engine/component_cgo.go:1287`); or **a packed word**, a bare `u64` result returned untouched through `setResultU64`
with the stop bit still set, as `durable-run-detached` does (`engine/component_callbacks.go:1322-1340`). Classifying by the first path alone would call a
correct stop on the second UNMEASURED and fail the leg, so the second is a source in its own right. A component callback whose result type cannot carry one
(`durable-poll-child` returns a bare `string`, `python-sdk/wit/cleat.wit:262`) has no `stop` source. S1a records, per identity, which
flags have a source (`flag_sources` in the trace's self-description), derived twice so that a helper cannot hide a source (section 8, S1a).

**The rule covers every template token that carries a flag, not only X's**: X's `[f]`; the marker's `2 service refused stop` in the
`D3.answers` and `h` rows; and the registration's `1 defer stop` in `d0reg`. For each such token the runner looks the flag up on the
identity of the dispatch that token stands for (the target of that step's declared op on this ABI, section 5.4 rule 2) and, where it has
no source, drops that flag from the template token **and** the observed token alike. Every other token is compared as usual, **including
every structural one**: the stopped step's missing `close`, any `open` of a later step, `drain host`, and `end`. So the independent
evidence of running past a stop stays in the comparison whatever the flag says: a guest that ran on past a refused call shows `close 1`
(or `close 2` for the marker) where the template has `drain host`, and fails there.

**Which way such a tuple goes, and that it is red either way.** If every token matches once the sourceless flags are dropped, the tuple is
**UNMEASURED** ("`stop` has no source on `wit:<name>` at step `<p>`", one line per dropped flag): it never compares `1 X refused stop` with
an observed `1 X refused` and calls that a failure, and it never passes it. If another token differs, the tuple **fails** at that token,
because that difference does not depend on the missing flag. **Neither is a way to merge.** An `unmeasured` tuple fails its leg (section
7.4 step 3), and a ledger entry may not name a precondition (section 7.5), so it cannot be carried as `known`; it is not taken out of any
denominator to let a leg go green. A tuple whose only gap is a missing source is therefore **red until the engine gives that callback a
source**, and the slice that meets it does not merge around it (section 8, S2 and S3). A failing tuple can instead take the recorded-
departure route section 8 gives S2 and S3, because its failure is a token, which a ledger entry can name.

**That second case was predicted, from the tree, for three component identities whose slot is `D0.refused`, and none is open.**
`durable-poll-update` and `set-scope` returned a bare `string` and their callbacks turned the packed word into a string with
`extractStringFromSimplePacked`, never testing the stop; with an update store configured `poll_update`'s spec refuses in a defer segment
(`engine/updater.go:126`). So on a component the refusal reached the guest as `""`, which that callback's own comment defined as "nothing
pending" (and, for `set-scope`, as "no previous scope"), and the guest went on. `durable-create-promise` had the same shape until
cleat#5170 typed its WIT result `result<string, call-failure>` and cleat#5145 did the same for the other two
(`python-sdk/wit/cleat.wit`), and their dispatchers began finishing through `setResultCallOutcome` (`engine/component_callbacks.go`,
`dispatchCreatePromise`, `dispatchPollUpdate`, `dispatchSetScope`), so each is now a typed refusal like the calls above. The
`durable-poll-update` and `durable-create-promise` conformance tuples are `covered`; `set-scope`'s K4 case is S4d's. The prediction held
for `durable-poll-update` when S2 ran it (`close 1` where the template has `drain host`), and the departure was recorded under #5145
until the WIT change landed. S1a's `flag_sources` is the full list. This document does not enumerate
it, because the only scan it could run here, of direct `setResultCallOutcome` calls, cannot see a callback that reaches it through a
helper such as `refuseNameWithCallFailure` (`engine/component_cgo.go:1389`) or `refuseOversizeWithCallFailure` (`:1344`); S1a's
ABI-layout-and-returned-value classifier is built so that it can.

| Mode | Engine setup | `sequence` | `omitted` | Effects (service, fresh only) |
|---|---|---|---|---|
| `d0`, slot `D0.refused` or `D0.suspends` | `WithDeferPhase()`, empty history: arm H's setup (`engine/defer_suspension_rule_test.go:102-106`) | `open 0`, `0 defer`, `close 0`, `open 1`, `1 X [f]`, `drain host`, `open 0.0`, `0.0 service`, `close 0.0`, `end suspended` | `2` | `[cleanup]` |
| `d0`, slot `D3.answers` | the same | `open 0`, `0 defer`, `close 0`, `open 1`, `1 X`, `close 1`, `open 2`, `2 service refused stop`, `drain host`, `open 0.0`, `0.0 service`, `close 0.0`, `end suspended` | none | X's own declared effects, then `[cleanup]` |
| `h` (D2) | `WithDeferPhase()`, empty history (arm H, `:102-106`) | `open 0`, `0 defer`, `close 0`, `open 1`, `1 defer`, `close 1`, `open 2`, `2 service refused stop`, `drain host`, `open 1.0`, `1.0 service`, `close 1.0`, `open 1.1`, `1.1 X suspends`, `open 0.0`, `0.0 service`, `close 0.0`, `end suspended <X's reason>` | `1.2` | `[newer_before, older]` = `deferSuspensionWantH` (`:36`) |
| `g1` (D1 stop) | fresh first segment (arm G1, `:108-111`) | `open 0`, `0 defer`, `close 0`, `open 1`, `1 defer`, `close 1`, `open 2`, `2 service`, `close 2`, `return`, `open 1.0`, `1.0 service`, `close 1.0`, `open 1.1`, `1.1 X suspends`, `end suspended <X's reason>` | `1.2`, `0.0` | `[body, newer_before]` = `deferSuspensionWantG1` (`:37`) |
| `g2` (D1 wake) | replay of `g1`'s history with the case's `wake` block applied (arm G2, `:113-118`, which uses a clock an hour on) | `open 0`, `0 defer`, `close 0`, `open 1`, `1 defer`, `close 1`, `open 2`, `2 service`, `close 2`, `return`, `open 1.0`, `1.0 service`, `close 1.0`, `open 1.1`, `1.1 X`, `close 1.1`, `open 1.2`, `1.2 service`, `close 1.2`, `open 0.0`, `0.0 service`, `close 0.0`, `end completed` | none | `[newer_after, older]` = `deferSuspensionWantG2` (`:38`); `g1` then `g2` = `deferSuspensionWantAll` (`:39`) |
| `d0reg` (`D0.registration`, component only) | history cut after the registration, replayed with `WithDeferPhase()` and `WithStopAtLastStoppable()` (`tests/csharp/defer_test.go:17-63`) | `open 0`, `0 service`, `close 0`, `open 1`, `1 defer stop`, `drain host`, `open 1.0`, `1.0 service`, `close 1.0`, `end suspended` | `2` | `[cleanup]`, with `in_defer_phase` on its history row |

Notes on the table, each read from the tree:

- **`return` is the guest's own bracket** (section 5.4): the script emits it after its last top-level step, before returning to its SDK's
  entry wrapper. What follows it in `g1` and `g2` is therefore the **guest** drain. **`drain host`** is an engine event, recorded where the
  host drain switches on (`setDeferDrain`, `engine/durablecalls.go:114`). The two transitions come from different sources, so `g1` (a guest
  drain) and `h` (a host drain) cannot be confused by a trace that merely contains the same body calls.
- **`d0`'s refused step has no `close`.** The stop unwinds the guest, so `1` has `open 1` and no `close 1`, and `2` is omitted. The `D3.answers`
  row is the mirror: X is answered and closed, and the next body call, `2`, is the first refusable one and is refused.
- **`h`'s step `2` is refused before the drain** (arm H's precondition, `:135-137`: `body` must be absent). If the observed sequence holds
  `2 service` without `refused stop`, the runner reports the tuple **UNMEASURED** (arm H never reached a host drain), not failed and not passed,
  as the rule test does.
- **`h` leaves two steps unclosed, one per body**: `2` in the top-level body, refused before the drain, and `1.1` in defer body `1`,
  suspended inside it. Section 3.3's bracket rule is per body for this reason, and section 6.2 pins the guard accepting this literal
  sequence and rejecting it with an unrelated close removed.
- **`g1` must suspend** (the rule test's precondition, `:132-134`). If X did not suspend, the tuple is UNMEASURED.
- **`end suspended` for `d0` carries no reason text.** What reason the frontier refusal leaves in `SuspendResult` is UNMEASURED at design
  time; S1b-2's D0 known-positive (`TestD0KnownPositive`, below) observes it and the template pins it from then on.
- **The `D0.suspends` row is a derivation, not a measurement.** It follows arm H's setup with a suspending first call instead of a refused
  one, and it is UNMEASURED until S4 runs `durable-sleep`'s `d0` tuple. S1b-2's known-positive exercises only `D0.refused`.
- **Every template has `0 defer`**, a dispatch of the SDK's defer registration inside step `0`'s brackets. Go, Rust and Python import it
  (`wasm/generator.go:173-174`, `crates/cleat-sdk/src/host_calls.rs:730-733`, `python-sdk/cleat_sdk/host_calls.py:171`); whether every
  SDK's registration path dispatches it is measured by each leg. An SDK that registers a defer guest-side only shows `open 0`, `close 0`
  there, a named mismatch: a finding about that SDK, not a template error.
- **`d0reg` is component only.** On a core module `armStopAtLastStoppable` returns at once (`engine/stop_at_last_stoppable.go:144-148`), so the
  option does nothing there, and the runner's outcome table supplies the core-ABI `na` with that citation. Its precondition is that the cut
  history is `[call, defer]`, which the C# test already checks and reports as `PRECONDITION FAILED` (`tests/csharp/defer_test.go:29-30`).

**Two derivations of the templates, so either can be the wrong one.** `tests/hostcalls` cannot import the engine's test files, so the
templates' effects columns are a written copy of the six want-lists. (The rule test's comment says `tests/typescript` and `tests/csharp`
already hold such copies, `engine/defer_suspension_rule_test.go:28-34`; read on 2026-12-14,
`grep -rln newer_before --include='*.go' tests engine` returns only the rule test, so there is no existing copy to follow.) The check that
keeps the copy honest is a run, not a comment: S4 runs the **Go guest with X = `durable-sleep(60000)`** through `g1`, `g2` and `h`. That is
the rule test's own fixture, so if a template is wrong, that tuple fails while `TestGoDeferSuspensionRule`
(`engine/defer_suspension_rule_test.go:200-207`) passes, and the two disagreeing is the signal.

**D0 precondition.** X entered the host: an `open 1` is followed by a dispatch inside it. If `open 1` is followed by nothing (the guest stopped
before X), the tuple is **UNMEASURED**, not passed.

**What D0 asserts, per path** (section 3.2's `by`):

| `by` | D0 evidence |
|---|---|
| `spec-default`, `spec-refuse` | the dispatch carries `refused: true` (the dispatcher's decision, `engine/step_dispatcher.go:640-652`) and `stop: true`; no effect boundary was reached; no history row was written by it |
| `inline` | there is no dispatcher decision to read, so `refused` is `null`. The evidence is `stop: true` (the host function returned `callSuspendSentinel`, as each inline site does on the line after its check: `engine/children.go:168`, `:924`, `engine/durablecalls.go:1261`, `engine/wait_for_event.go:140`), **plus** no effect boundary reached **plus** no history row written by that dispatch |
| `no-refusal`, `D0.suspends` | `suspends: true` with X's reason, and `stop: false` |
| `no-refusal`, `D3.answers` | neither `stop` nor `refused: true`, and the step closed; for a handle-taking X, also the trace's `answer` for X's dispatch equals the case's stated answer (`answer@1`, section 3.3) |

**The `d0` harness's known-positive is not a case file.** S1b-2 writes the `d0` template and harness before any K1 case file exists, and a
`durable-call.json` holding only a D0 case would be a partial file (section 3.3). So the known-positive is a Go test in the runner package,
`TestD0KnownPositive`: one script (`0 defer` with body `0.0 service cleanup`, `1 call`, `2 service after`) built in Go, run through the
guest of the leg's SDK (the Go guest when no leg is selected), with X's flags taken from `durable-call`'s call-table row and compared by the
same function every `d0` tuple uses. Step `1` (`call`) and the drain's step `0.0` (`service cleanup`) dispatch the same identity, `durable-call`'s, and the
template reads `1 call refused stop` and `0.0 service` only because each token takes its own step's declared op (section 5.4, rule 2), so the test is also the in-tree positive
control for labelling; section 6.2 holds the fixture pair. It is not a tuple in E (section 7.4). Every guest has the three ops it uses, and every leg builds its
own guest, so it runs, and never skips, in every leg and in a local run. S3's
`durable-call.json` then carries the same credit as an ordinary case, and the test stays as the template's pinned known-positive.

**Its falsification, derived and not yet measured.** Give `durable-call`'s step spec (`engine/durablecalls.go:129-130`) the line
`Refuse: neverRefuse`. Its dispatch is then `refused: false`, `stop: false`, so the observed token is `1 call` where the template has
`1 call refused stop`: **the first difference is the dispatch token itself**, before any `close 1`. The mutation reaches further than the
one case, and the prediction has to say so: the scaffold's `service` marker is itself a durable call through the same `call` spec
(section 5.2), so every K3 `d0` tuple whose template refuses its step `2` (`2 service refused stop`, the `D3.answers` row) goes red too, at
that token, reading `2 service`. No `fresh` or `replay` tuple changes, and no `D0.refused` K3 tuple changes (X there is not a durable call,
and the drain's `0.0 service` is never refused). That exact set, and no other test, is S1b-2's falsification line (section 8). If the
red set differs from it, the derivation is wrong and is fixed before the slice merges.

**What the suite adds over the rule test** is X: the rule's fixture uses one sleep. The suite runs `g1`, `g2` and `h` with **every** K2 wait
(and `set-scope` on a busy object) as X, and `d0` with every K1-K4 call.

### 3.7 Limits that the table names rather than copies

A case names the limit it probes and the size it sets: `"limit": { "of": "payload", "bytes": 4096 }`. The runner (`runner/fill.go`, `setLimit`) sets the
named engine variable for the case's whole run (the fresh run, its replay and a scaffold's runs alike) and **restores it in a `defer`**, so a failing,
erroring or panicking run puts it back; the restore is tested by running a panic through it. The payload bound is
`engine.DefaultMaxWasmStringLen = 2097152` (`engine/memory.go:88`, 2 MiB), read through the configurable `engine.MaxWasmStringLen`
(`engine/memory.go:94`). Since `5f9aa4bf` (cleat#4130) it bounds every component dispatcher as well as the core-module paths, and `a71357ff`
(cleat#4132) raised the response side to the same ceiling. **Which variable bounds which side is not one answer.** Requests, on both ABIs:
`MaxWasmStringLen`. Responses: `engine.MaxHostCallResponseBytes` on the component, and on the core the SDK's own compiled output buffer, which no case
can lower: Go's starts at 64 KiB and doubles up to 2 MiB only on a later call (`wasm/adapter_component.go`), so a first answer over the ceiling is cut
at the floor and reported as code 7 all the same. "The same ceiling" is a shared **value** (2 MiB), not a shared variable. Both ceilings are read at call time, so setting one per run reaches
the guest. A case may only LOWER a limit (`limit.bytes` is at most the default), and a case at the default sets nothing different while still being
restored. The size IDs and what each asserts:

- `L.payload.at`: a payload of exactly the limit is accepted and **arrives whole**, asserted through the recorded event's own field in `want.history`
  against the same `$fill` (`fetch_body`, `request`, `child_input`, ...), compared byte for byte. A call whose event records no payload would assert
  `ok` alone; no call here is one.
- `L.payload.over`: one byte over is refused **before the host is asked**, so `want.effects` is empty and nothing is recorded. What the refusal looks like
  is per call, and the case file says which: a call whose component import returns `result<_, call-failure>` raises with code 4 and a sentence naming the
  limit on the component, and with errBadParam (no code, no message) on the core, which is a split; a call whose import returns a packed word answers
  errBadParam on both, which is one case that asserts a raise; the durable-call family answers code 4 on both. The payload filled is never a **name**:
  a name reader also bounds and validates, so an oversize name is refused as an invalid name and measures nothing about the payload.
- `L.response.over`: a host answer over the ceiling is not truncated silently; the call fails with code 7 (`OutputTruncated`), **after** the effect, so
  `want.effects` lists the call. It is measured for `durable-call`, `durable-call-retry` and `durable-call-heartbeat`, at the 2 MiB default on both ABIs, and costs about 8.4 MB of the Python leg's result artifact per case (cleat#5164 added the second and third, so about 16.8 MB more, derived). Each of the three is its own engine path to the truncation, so a case on one says nothing about the others; it is still not repeated on a call whose answer is not a host answer. A smaller ceiling is reachable: `call/response-over-64k` (`limit.bytes: 65536`, an answer one byte over)
  asks for code 7 on both ABIs (the component refuses at `limit.bytes`; on the Go core the first call is cut at its 64 KiB output-buffer floor,
  `wasm/adapter_component.go`; the other core SDKs have output buffers of their own), costs about 1/32 as much, and is measured by each leg. `plugin-call`, `plugin-call-streaming`, `fetch` and `durable-list-crons` have their own cases (`host.plugin`, `host.fetch`, `host.schedules` size the answer, section 3.7); cleat#5294.
- far over: not an id.

A call that takes no guest-supplied string beyond a name has `L.payload.*` `na` with that reason. The reason names no issue, because there is nothing left
to implement.

### 3.8 The call table: one row per call, independent of the case files

`tests/hostcalls/calls.json` is written whole in slice S1b-1. It answers the questions that must have an answer **before** a call's case
file exists, so no check has to read them from a file that may not be there yet:

```json
{
  "unclaimed_specs": {},
  "calls": [
    { "call": "durable-await-signals", "class": "K2",
      "identities": { "wit": "durable-await-signals", "core": "cleat_await_signals" },
      "ops": ["await_signals"],
      "step": "await_signals",
      "d_slot": { "id": "D0.refused", "by": "spec-default", "cite": "engine/step_dispatcher.go:645" },
      "cases": "pending: written in slice S4 #4193" },
    { "call": "durable-poll-update", "class": "K3",
      "identities": { "wit": "durable-poll-update", "core": "cleat_poll_update" },
      "ops": ["poll_update"],
      "step": "poll_update",
      "d_slot": { "id": "D0.refused", "by": "spec-refuse", "cite": "engine/updater.go:126", "when": { "store": "update" } },
      "cases": "required" },
    { "call": "durable-log", "class": "K3",
      "identities": { "wit": "durable-log", "core": "cleat_log" },
      "ops": ["log"],
      "step": null,
      "d_slot": { "id": "D3.answers", "by": "no-refusal", "cite": "engine/durablecalls.go:1150" },
      "cases": "required" },
    { "call": "cleat_poll_work", "class": "K5", "identities": { "core": "cleat_poll_work" },
      "cases": "permanent: the engine's handshake, not guest-reachable" }
  ]
}
```

(Abbreviated, and each row's values are illustrative of the shape: S1b-1 reads every row from the tree, and the core names are joined
from `engine/imports.go` then, not copied from here.)

| Field | Rule | Checked on the tree |
|---|---|---|
| `identities` | every identity in the universe U (section 6.1) is in exactly one row, and every identity a row names is in U. **This is what makes a case's targets safe to derive**: removing an identity from a row, which is the only way an op can lose a target, fails here by the identity's name | from S1b-1 |
| `ops` | every op in the runner's op vocabulary (section 5.2) is in exactly one row; every K1-K4 row has at least one; a K5 row has none. An op's target on ABI `a` is its row's identity on `a` (section 3.3). `service` is in `durable-call`'s row beside `call`, because the scaffold's marker is a durable call (section 5.2). Two ops in one row share a target, so a target never names an op: a dispatch is labelled by the op its own step declares (section 5.4, rule 2), and `call` and `service` in one trace stay two labels | from S1b-1 |
| `returns_word` | **required, a boolean, on every row whose WIT result is a `u64` or `s64`; absent on every other row** (present elsewhere is a guard error). `true` only where the **ABI result layout reserves the generic stop bit** (`callSuspendSentinel`, bit 31, `engine/memory.go:418`) as the stop flag, so the host never uses that bit as ordinary data in that layout: `durable-run-detached`'s bare `u64` returns the word untouched through `setResultU64`, and its stop originates as `callSuspendSentinel` inline in `runDetached` (`engine/children.go:924,926`), returned through `execSession.RunDetached` (`:838-840`, via assignment and local return) to `dispatchRunDetached` (`engine/component_callbacks.go:1322-1340`). `false` where the result is a plain value such as a timestamp or random number (`durable-now`, `durable-random`, `engine/component_callbacks.go:180-194`) **or a packed word whose bit 31 is ordinary data**: `durable-sleep` returns `packSleepResult(status, durationMs)` (`engine/helpers.go:64-68`, `engine/durablecalls.go:948-951`), whose duration occupies bits 0-55 and may legitimately set bit 31 (a sleep of `2^31` ms); its suspend signal is its status byte (`sleepStatusSuspend`), not the generic sentinel, so it has no generic stop source through the `setResultU64` hook and `returns_word` is `false`. There is no third state: `false` is written, never left absent, so the two derivations cannot disagree by one of them reading "absent" as "no". S1b-1 writes it for every `u64`/`s64` row; the real-tree agreement check runs in S1b-2, which has S1a's reusable layout classifier and S1b-1's rows (section 8); S1a has no call table and reads a testdata table of its own (section 8, S1a) | S1b-1 (values); S1b-2 (real-tree agreement) |
| `class` | K1-K5, as section 3.2's table; a case file's `class` equals its row's | from S1b-1 |
| `step` | a spec `Name:` or `null`; every spec is named by a row or listed in `unclaimed_specs` with a reason (section 3.2) | from S1b-1 |
| `d_slot` | every K1-K4 row has one, checked against its `by` path (section 3.2); a K5 row has none. The floor's D-slot ID for the call is the row's `d_slot.id`, so the case file, once written, must credit exactly that ID; the `d0` template is generated from the row, never from the case file. A `when` is required for a custom `Refuse:` condition and is checked against every case that credits the slot | from S1b-1 |
| `cases` | `"required"`, `"pending: <why> #<issue>"`, or, for a K5 row only, `"permanent: <why>"`. **The case file `cases/<call>.json` exists if and only if the row is `required`** | from S1b-1 |
| `cases` against coverage | a row that is not `required` may not have an identity that is `covered` for any SDK | the gated milestone (no row is `covered` before it) |
| case applicability | for each case in a `required` row's file, the ABIs it applies to are derived from `ops` and `identities` and must equal what the case declares (no `only_abi` means every ABI the row has); for each ABI the row has, every required outcome ID has a credit in a case that applies there (section 3.3) | every case file present |
| `cases` against E | for each ABI `a` the row has an identity on, a `required` row contributes, **for every required outcome ID**, at least one tuple to the expected set E of every SDK on `a`; a row with no identity on `a` (the four core-only rows, for Python or C#) contributes none and is not required of it. One function, `ExpectedSet`, applies this for the leg and for the aggregate alike (section 7.4 step 1) | whenever a leg is selected |

**Why this is not a data field that switches a check off.** The rule of section 6.4 is that no field may turn a check off. `cases` does
not turn the case-file checks off; it **states the set of files that must exist**, independently of the files, which is what lets the guard
notice one missing. Moving a row from `required` to `pending` is an edit to a reviewed table, it must carry an issue number, and it is
refused while any identity of the call is `covered`. Deleting a case file **without** that edit fails three ways, each by the call's name:
the guard ("case file required by `calls.json` is missing"), the leg's `TestMain` ("required call contributes no tuple to E"), and the
aggregate's recomputation of E. What remains possible is a PR that deletes the file **and** marks the row pending with an issue while the
call is still only `listed`; that is visible in the diff of `calls.json`, exactly as a `covered` row moved back to `listed pending` is
visible in the inventory's, and it is review's to refuse.

**Why the E check is per outcome and not per call.** A per-call check is satisfied by any one tuple. If a call has a success case and a
separate replay case, and the replay case stops applying on `core` (a helper step's op changed to one with no `core` target), the
success case still puts the call in Go's E and a per-call check passes, while `R.recorded` on `core` has silently left both completeness
checks. Checked per (required outcome ID, ABI), the same edit fails the guard (the undeclared case, or the per-ABI floor), the leg and the
aggregate, by the outcome's name. Section 6.2 has that control.

**The table at the end of each slice** (the whole incremental state is in section 6.4):

| After | Rows | `required` | `pending` |
|---|---|---|---|
| S0 | no table (its checks are written in S1b-1 with it) | | |
| S1b-1 | every call, with `ops`, `step` and `d_slot` read from the tree for every K1-K4 call | none | K1-K4, each `pending: written in slice S1b-2/S3/S4 #4193` |
| S1b-2, S2, S7a | the same | K3 | K1, K2, K4 |
| S3 | the same | K3, K1 | K2, K4 |
| S4 onward | the same | K1-K4 | none; K5 rows are `permanent:` throughout |

## 4. The coverage table, read from the tree

Columns: the WIT function and its line in `python-sdk/wit/cleat.wit`; the core export and its line in `engine/imports.go` (WIT `durable-x`
is core `cleat_x`; the exceptions are marked); the class from section 3.2; the C# entry that exercises it today
(`packages/cleat-csharp/conformance/`); whether the plugin-harness wave-1 list names it (`tests/plugin-harness/hostcall_harness_test.go:37-45`),
which is one status row per Go, Java and Rust and no more.

The C# column was derived by reading each entry's body for the `h.<Method>(` it calls. **none** means no entry calls it: a gap, not an
unknown. UNMEASURED is used only for what an entry asserts inside its body, and each such cell names what would measure it.

| WIT function (`python-sdk/wit/cleat.wit:line`) | Core export (`imports.go:line`) | Class | C# entry | wave 1 |
|---|---|---|---|---|
| `durable-call` :72 | `cleat_call` :188 | K1 | `i_call` (size), and the marker calls of most entries | yes |
| `durable-call-retry` :83 | `cleat_call_retry` :373 | K1 | `a_call_retry` | yes |
| `durable-call-heartbeat` :102 | `cleat_call_heartbeat` :490 | K1 | `a_call_heartbeat` | yes |
| `durable-sleep` :113 | `cleat_sleep` :193 | K2 | `defer_then_sleep`, `e_sleep_serves_updates` | no |
| `durable-now` :116 | `cleat_now` :198 | K3 | **none** (`grep -n 'h\.Now(' packages/cleat-csharp/conformance/*.cs` is empty) | no |
| `durable-random` :119 | `cleat_random` :203 | K3 | **none** (`h\.Random(`, empty) | no |
| `durable-log` :122 | `cleat_log` :213 | K3 | **none** (`h\.Log(`, empty) | no |
| `durable-version` :128 | `cleat_version` :218 | K3 | `a_min_version` (`GroupA.cs:75` reads `h.Version()`) | no |
| `durable-min-version` :131 | `cleat_min_version` :223 | K3 | `a_min_version` (`GroupA.cs:75`) | no |
| `durable-defer` :152 | `cleat_defer` :234 | K4 | `defer_cleanup_after_kill`, `defer_then_sleep`, `defer_then_continue_as_new` | yes |
| `durable-defer-phase` :165 | `cleat_defer_phase` :239 | K4 | **none** (`h\.DeferPhase(`, empty; the SDK's drain calls it, no entry does) | no |
| `durable-continue-as-new` :168 | `cleat_continue_as_new` :281 | K4 | `a_continue_as_new`, `a_continue_in_defer` | no |
| `durable-poll-cancellation` :172 | `cleat_poll_cancellation` :259 | K3 | **none** (`h\.PollCancellation(`, empty) | yes |
| `durable-await-signals` :209 | `cleat_await_signals` :386 | K2 | `b_await_signals` | yes |
| `durable-poll-signal` :216 | `cleat_poll_signal` :270 | K3 | `b_poll_signal` | yes |
| `durable-signal-workflow` :226 | `cleat_signal_workflow` :667 | K1 | `b_signal_workflow` | no |
| `durable-child-workflow` :239 | `cleat_child_workflow` :307 | K1 | `c_child_workflow` | yes |
| `durable-await-child` :246 | `cleat_await_child` :342 | K2 | `c_await_child` | yes |
| `durable-await-all-children` :250 | `cleat_await_all_children` :503 | K2 | `c_await_all_children` | yes |
| `durable-await-any-child` :258 | `cleat_await_any_child` :526 | K2 | `c_await_any_child` | yes |
| `durable-poll-child` :262 | `cleat_poll_child` :514 | K3 | `c_poll_child` | yes |
| `durable-child-workflow-with-options` :266 | `cleat_child_workflow_with_options` :331 | K1 | `c_child_with_options` | yes |
| `durable-create-promise` :305 | `cleat_create_promise` :624 | K1 | `b_create_promise` | yes |
| `durable-await-promise` :316 | `cleat_await_promise` :636 | K2 | `b_await_promise` | yes |
| `durable-resolve-promise` :322 | `cleat_resolve_promise` :775 | K1 | `b_resolve_promise` | no |
| `durable-reject-promise` :328 | `cleat_reject_promise` :791 | K1 | `b_reject_promise` | no |
| `durable-acquire-lock` :337 | `cleat_acquire_lock` :717 | K4 | `d_acquire`, `d_acquire_release` | yes |
| `durable-release-lock` :340 | `cleat_release_lock` :729 | K4 | `d_release` | no |
| `set-query-state` :346 | `set_query_state` :468 (unprefixed) | K4 | `e_set_query_state` | no |
| `durable-register-update-handler` :354 | `cleat_register_update_handler` :585 | K4 | `e_dispatch`, `e_update_caller` | no |
| `durable-poll-update` :373 | `cleat_poll_update` :595 | K3 | `e_poll_update` | no |
| `durable-complete-update` :380 | `cleat_complete_update` :614 | K4 | `e_complete_update` | no |
| `durable-send` :386 | `cleat_send` :811 | K1 | `f_send` | no |
| `durable-schedule-invoke` :393 | `cleat_schedule_invoke` :831 | K1 | `f_schedule_invoke` | no |
| `durable-workflow-id` :404 | `cleat_workflow_id` :753 | K3 | `smoke` (`Smoke.cs:18` reads `h.WorkflowId()`) | yes |
| `durable-run-id` :407 | `cleat_run_id` :759 | K3 | **none** (`h\.RunId(`, empty) | yes |
| `plugin-call` :416 | `plugin_call` :574 (unprefixed) | K1 | `h_plugin_call`, `h_plugin_call_undeclared` (V) | yes |
| `plugin-call-streaming` :424 | `plugin_call_streaming` :550 (unprefixed) | K1 | `h_plugin_stream` | yes |
| `set-scope` :447 | `cleat_set_scope` :686 | K4 | `d_scope_walk`, `d_scope_partial`, `d_scope_then_call` | no |
| `get-scope` :472 | `cleat_get_scope` :693 | K3 | `d_scope_walk` | no |
| `uuid` :476 | `cleat_uuid` :705 | K3 | `d_uuid` (`GroupD.cs:108-112`) | no |
| `continue-as-new-versioned` :485 | `cleat_continue_as_new_versioned` :292 | K4 | `a_continue_as_new_versioned` | no |
| `side-effect` :497 | `cleat_side_effect` :741 | K1 | `g_side_effect`, `g_side_effect_once` | yes |
| `side-effect-recorded` :511 | `cleat_side_effect_recorded` :747 | K3 | `g_side_effect`: UNMEASURED whether its Go test asserts the recorded read; measured by reading the `g_side_effect` test in `tests/csharp/group_g_test.go` in S6 | no |
| `durable-run-detached` :522 | `cleat_run_detached` :847 | K1 | `g_run_detached` | no |
| `fetch` :534 | `cleat_fetch` :892 | K1 | `g_fetch` | no |
| `durable-schedule-cron` :559 | `cleat_schedule_cron` :919 | K1 | `f_cron_create` | yes |
| `durable-delete-cron` :574 | `cleat_delete_cron` :930 | K1 | `f_cron_cycle` | no |
| `durable-list-crons` :585 | `cleat_list_crons` :937 | K1 | `f_list_crons` | yes |
| `durable-wait-for-event` :607 | `cleat_wait_for_event` :425 | K2 | Measured on Python (`wait_for_event_ms`), C# (`WaitForEventMs`, through its internal `inertDispatch` overload in `HostCalls.Wait.cs`) and Rust (`wait_for_event_ms`), by `tests/hostcalls/cases/durable-wait-for-event.json`, which drives two ops: `wait_for_event` is the inert route (the guest puts the binding in the state a running update handler leaves it in, so the plain import is dispatched with no handler and no poll) and `wait_for_event_in_handler` is the handler route (the poll that runs the handler, the registration and the completion are the binding's own; it is the only one of the two listed in `pollingOps`, `tests/hostcalls/runner/templates.go`). The inert route exists because the defer phase services no update: a poll there is refused (`engine/updater.go`, the `Refuse` of the update poll, `stopBeforeNewWork`), so the handler route cannot run in a drain and the inert route measures the plain import on its own. Permanent departures: Go (`permanent`, cleat#5181, section 3.4) and Java and TypeScript (cleat#4539 retired the import there: declared and no longer called, `HostCalls.java`, `packages/cleat-ts/groups/plugins.ts`); driven by `GroupW.cs` through `tests/csharp/wait_for_event_test.go` | no |
| `durable-wait-for-event-resumable` :617 | `cleat_wait_for_event_resumable` :453 | K2 (+ `I.*`) | Measured on Go `WaitForEvent` (cleat#5183; Go's op is composite-only, section 6.6), Python `wait_for_event_ms` and C# `WaitForEventMs`. `listed pending` on cleat#5437, not `covered`, for Rust, Java and TypeScript: the core halves `wfer/zero-timeout-core` and `wfer/negative-timeout-core` assert Go's refusal before the host, Rust and Java dispatch a zero or a negative timeout, and TypeScript refuses a negative one with its own text and dispatches a zero one. A known failure on a required credit keeps an identity pending (section 7.5): Rust and Java carry four each, and TypeScript's departure is produced by the SDK, so it cannot be a tier-1 known failure at all and stays in `expected_unsupported`; same driver | no |

Core exports with **no WIT function**. Each is its own identity in the inventory (section 6):

| Core export (`imports.go:line`) | Disposition |
|---|---|
| `cleat_start_detached` :867 | **K1, its own identity.** The comment above it (`engine/imports.go:849-853`) reads "cleat_run_detached with the run id written back. Both stay registered: the old name is what every deployed binary imports". It has its own row, its own case file `cases/cleat_start_detached.json` (section 3.3: one file per WIT function or core-only export) and its own op, `start_detached`, with one extra required ID, `S.run-id` (the run id written back equals the started run's). Its row has no `wit` identity, so its cases apply on `core` only by derivation and need no `only_abi` (section 3.3). Credit is per identity (section 5.4): a guest whose `run_detached` arm dispatches `cleat_run_detached` earns nothing for `cleat_start_detached`. Component SDKs reach the detached path through `durable-run-detached` (`engine/component_callbacks.go:1796`) and have no identity for this export |
| `cleat_interrupt_requested` :253 | K3 |
| `cleat_json_parse` :951, `cleat_json_stringify` :961 | K3 (pure): `S.value` and a malformed-input `F` row |
| `cleat_poll_work` :969, `cleat_complete` :991 | K5, `permanent:` (pinned by name as `handshakeExports` is, `tests/typescript/typescript_bindings_test.go:137`) |

The derivation is mechanical and is what the guard (section 6) recomputes on every run: the WIT side with the C# drift test's regexes
(`tests/csharp/unbound_drift_test.go:32-54`), the export side with the command in section 2. This document carries no count the guard does
not recompute.

**The SDK surfaces differ, and the baseline says by how much** (`scripts/sdk-host-call-coverage-baseline.json`, 2026-12-14):

| SDK | surface | covered | executed |
|---|---|---|---|
| go | 49 | 49 | 29 |
| python | 69 | 69 | 10 |
| rust | 77 | 60 | 29 |
| java | 76 | 68 | 30 |

Re-derive: `python3 -c "import json;d=json.load(open('scripts/sdk-host-call-coverage-baseline.json'));[print(k,v['surface'],v['covered'],v['executed']) for k,v in d.items()]"`.
The gap between `covered` and `executed` (Python 69 against 10) is the "a file exists, nothing ran" gap that the guard's result rows exist
to close.

## 5. Single source of truth, and the thin guest per SDK

### 5.1 What is the one source

| Fact | Lives in | Everything else |
|---|---|---|
| the host-call surface | `python-sdk/wit/cleat.wit` and `engine/imports.go` | recomputed by the guard, never copied |
| a call's expected behaviour and required outcome IDs | `tests/hostcalls/cases/<name>.json` | no SDK carries an expectation |
| each call's class, identities, step spec, D slot, and whether its case file must exist | `tests/hostcalls/calls.json` (section 3.8) | the guard checks it against the surface, the engine's specs and the case files present |
| which (identity, SDK) pairs are covered | `tests/hostcalls/inventory.json` | the guard checks it against both of the above and against this run's results |
| which tuples an SDK is known to fail (a tier-1 SDK: recorded departures only) | `tests/hostcalls/known-failures.json` | section 7.5 |

**Why `tests/hostcalls/` and not `tests/conformance/`.** `tests/conformance/` holds tables that several SDK runners consume
(`quorum_cases.json`). This table has one consumer, the Go runner, which is the point: `engine/defer_suspension_rule_test.go:28-34` describes
the alternative, six want-lists to be copied into packages that cannot import the engine's test files under a "keep in sync" comment.
(Those copies are not in the tree: `grep -rln newer_before --include='*.go' tests engine` returns only the rule test, read 2026-12-14. Section
3.6 says how the suite keeps its own copy honest without one.) `tests/hostcalls/` is in the root module (`git ls-files '*go.mod'` lists no `tests/go.mod`; the
nested modules under `tests/` are `tests/cross-language` and `tests/plugin-harness`), so it can import `engine` and `wasm` as `tests/csharp`
does. Guests live under `tests/hostcalls/testdata/guests/<sdk>/`, which keeps the Go guest out of `go build ./...` as chaosscript is kept
under `testdata/`. C# is the exception: its guest stays in `packages/cleat-csharp/conformance/`.

### 5.2 The script guest, and the ABI each leg exercises

The conformance guest copies the chaos guest's shape: one entry, a JSON op list, and a `switch` on the op name over the SDK's host-call
object (`testdata/chaosscript/workflow.go:75` and its arms from `:86`; the Python twin `testdata/chaosscript_py/chaosscript.py:20`). Its
principle is already written down: "Workflows are data" (`tests/chaos/README.md:8-9`). It is a **separate guest** for two reasons: the
chaos ops build harness-specific request bodies (`testdata/chaosscript/workflow.go:57-73`) and report only the run's result, while a
conformance guest returns one normalised outcome per step; and the chaos guest must stay stable as a fault-injection golden run. Op names
follow chaosscript's where one exists (`call`, `call_retry`, `side_effect`, `await_signal`, `await_promise`, `send`, `signal`, `cron_create`,
`cron_delete`, `cron_list`, `set_scope`, `continue_as_new`, `sleep`, `defer`), so the example in section 3.3 is spelled `await_signals`
only because chaosscript's `await_signal` waits on one name and the conformance op takes a list; the runner rejects an op name that is in
neither vocabulary.

    input:  { "steps": [ {"op": "<name>", "args": {...}}, ... ] }
    output: { "outcomes": [ <outcome>, ... ] }       // section 3.4, one per step, written only when the run completes

The guest does exactly three things per step: look the `op` up in a dispatch table (op to a call of the SDK's real public binding); run it;
map the native result onto section 3.4. It **never** catches the SDK's stop signal (`ABI.md:701`). It holds no argument checks and no
knowledge of expected values: its input is the step list only (section 3.4), so a refusal it reports came from the SDK it calls. The one
thing it does to an argument is resolve a `{"$from": "<path>"}` to the `value` of that earlier step's `ok` outcome (section 3.3); if that
outcome is not `ok`, the guest reports the step `raised` with text `cleat-hostcalls: $from <path> is not ok`, and the runner turns any
tuple carrying that text into UNMEASURED (a failed precondition), never a pass or a mismatch. Host seeds are substituted by the runner and
never reach the guest as references.
The runner's op table records, per SDK and op, the public `method` that arm calls, spelled as the SDK spells it; section 6.6 checks
it against the SDK's method surface. **The Go guest's arms call the adapter field names directly**, `h.DurableAwaitSignals(…)` and not a
wrapper or alias of it, because the method surface `scripts/sdk-host-call-coverage.py` computes for Go is the set of `FieldName` values in
`wasm/adapter_metadata.go` (`scripts/sdk-host-call-coverage.py:50-52`, the subtraction on `:52`) and its Go call pattern is `\bh\.{Field}\s*\(` (`scripts/sdk-host-call-coverage.py:113`); the method itself is `HostCallsImpl.DurableAwaitSignals` (`cleat/runtime_signals.go:282`): an arm that calls an alias is
invisible to that script and fails section 6.6's surface check.

**Closures from data are already solved twice.** chaosscript's `side_effect` (`:96`) and `defer` (`:256`) arms run a closure built from data
in Go, and so do the Python arms (`chaosscript.py:50`, `:57`). The conformance guest's `defer` op takes a `body`, itself a step list run by the
same dispatcher, which is what D0, D1 and D2 need (section 3.6). Whether the same works without masking a binding difference in Rust, Java,
TypeScript and C# is U6.

**The ABI each leg exercises.** Four of the six SDKs build core modules; only Python and C# build components. This decides the identity
universe each SDK is checked against (section 6.1):

| SDK | Guest ABI | Evidence | Build in the runner | Guest location |
|---|---|---|---|---|
| Go | core module (`wasip1`) | `cmd/cleat/main.go:572-595`; imports generated as `//go:wasmimport env …` (`wasm/generator.go:519`) | `cleat build --target go`, as `tests/chaos/env_test.go:184` | `tests/hostcalls/testdata/guests/go/` |
| Rust | core module (`wasm32-unknown-unknown`) | `cmd/cleat/build_rust.go:61-62`, with no component step after it | as `tests/plugin-harness/hostcall_rust_test.go:156-166` | `tests/hostcalls/testdata/guests/rust/` |
| Java | core module (TeaVM) | `cmd/cleat/build_java.go:13`; imports declared `@Import(module = "env", …)` (`crates/cleat-java/src/main/java/cleat/HostCalls.java:243`) | as `tests/plugin-harness/hostcall_java_test.go:141` | `tests/hostcalls/testdata/guests/java/` |
| TypeScript | core module (Javy, relinked) | `packages/cleat-ts/build.sh:160-162`; the host calls are made by the Rust SDK inside the JS plugin (`crates/cleat-js-plugin/src/groups/plugins.rs:114`) | as `tests/typescript/typescript_build_test.go` | `tests/hostcalls/testdata/guests/typescript/` |
| Python | component (componentize-py) | `cmd/cleat/build_python.go:98-107` | as `tests/chaos/env_test.go:213` (`buildPythonGuest`); needs a 3.12 venv | `tests/hostcalls/testdata/guests/python/` |
| C# | component | `cmd/cleat/build_csharp.go:3` | as `tests/csharp/conformance_harness_test.go:76` (`conformanceComponent`) | existing `packages/cleat-csharp/conformance/` gains `conformance_script` |

The TypeScript row has a consequence for credit: a TypeScript guest reaches the host through the JS plugin's Rust code, so a TypeScript pass
shows the plugin's binding works, and its dispatch trace (section 5.4) is what shows which export the plugin chose. The detached pair is
bound twice in every core SDK (Go `wasm/generator.go:289-290` and `:300-301`; Rust `crates/cleat-sdk/src/host_calls.rs:394` and `:406`;
Java `HostCalls.java:312` and `:319`; TypeScript `packages/cleat-ts/groups/detached.ts:19-20`), so each core SDK needs both ops; Python
binds only `durable-run-detached` (`python-sdk/wit/cleat.wit:522`), and has no identity for the core-only export.

**Each leg checks that the guest it deployed is the SDK it names.** A Python leg that silently ran the Go guest would measure Go twice.
`tests/chaos/the_script_guest_is_the_language_that_was_asked_for_test.go` is the model: it compares the deployed binary's version word
(core module against component) with the language requested. The runner does the same, plus the guest's own declared language, before
any case runs, and reports the leg UNMEASURED (not passed) if they disagree.

**Why a script guest and not an entry per case.** C# has 56 hand-written entries (section 2), each catching the exceptions it expects. Six SDKs
would be about six times that, which must agree with each other: the quorum defect (cleat#1132, one algorithm, five copies, no comparison)
at the scale of the whole ABI. With a script guest, **adding a case touches no guest**.

### 5.3 The host script

The runner supplies the host with the in-memory stores and a recording service caller exactly as `recordingCaller`
(`tests/csharp/conformance_harness_test.go:39`) and the group tests' fakes do. Those fakes are **moved into the new package once**, each
gaining the ordered write log section 3.5 needs, **except the promise and child stores, which are rewritten keyed.** The reference
promise fake cannot carry a handle: its `GetPromise` ignores both keys and answers one status for every promise, and `ResolvePromise` and
`RejectPromise` only append to a log (`tests/csharp/group_b_test.go:23-55`). Against it a guest that resolved the wrong id, or awaited one
it never created, reads the same answer as a correct one, and the seed read-back of section 3.3 passes for any id. The conformance fakes
follow the store contract (`engine/store_interface.go:491-504`; for children `engine/types.go:672-687`) and answer as the Postgres store
does:

- **promises**: a map from promise id to `{workflow id, name, status, result, error}`. `CreatePromise` inserts `pending`.
  `ResolvePromise` and `RejectPromise` settle **that id only**, return `engine.ErrPromiseNotFound` for an id with no row, and
  `engine.ErrPromiseAlreadySettled` for a promise already settled with a different value, a repeat of the same settlement being a no-op
  (`engine/store_promises.go:51`, `:212-231`; `engine/promise_settle_guard.go:19`, `:29-43`). `GetPromise(workflowID, promiseID)` matches
  **both** keys and answers `pending` for no match (`engine/store_promises.go:155-160`);
- **children**: a map from run id to `{completed, failed, result, error, completed_at}`. `GetChildResult` answers an id with no row with an
  empty outcome and no error (`engine/store_children.go:235-236`); `GetChildCompletedAtMs` answers `ok = false` for an id with no row or a
  running child (`engine/store_children.go:398-399`, `:407-408`), and the seeded instant for a terminal one (section 3.3).

Every write still lands in the fake's write log. The control is in the self-test (section 6.2): seed `p1` and `p2` pending, resolve `p1`,
and `p2`, an unseeded id and `p1` under another workflow id all still read `pending`. A case's `host` block selects stores and scripts responses and failures (the `entryRun`
fields `Fail`, `Responses`, `Options`, `Replay`: `conformance_harness_test.go:126-136`); nothing below the service boundary is mocked.

A `host.service` answer may be a `{"$fill": "over"}` directive (section 3.3): the runner expands the raw block to a literal **before** `parseHost`, whose strict decoder
would otherwise refuse the directive as an unknown field of a service answer, and `serviceAnswer` is unchanged. This is how a response over the ceiling reaches the caller
fake without a 2 MiB literal in the case file. `host.plugin`, `host.fetch` and `host.schedules` do the same for a plugin, a fetch and a cron list.

### 5.4 Which identity each step exercised: step brackets and the raw dispatch trace

Credit goes to an **identity** (section 6), for one **step** of one **mode**, and the runner must see which identity **that step's own
binding** entered. Two ways a step could be credited with a dispatch it did not make are ruled out, and the mechanism is chosen for them:

- a dispatch the SDK's **runtime** makes (a drain asking `durable-defer-phase`, a wait loop polling for updates) landing between two steps
  and being read as the step's own, when the step's binding made no dispatch at all;
- an SDK-side refusal "proved" by an empty segment from which runtime dispatches had been filtered, so the host may have been touched.

Both come from locating a step **by its neighbouring dispatches** and **filtering** the trace before comparing it. This section does
neither: a step's boundaries come from the guest, independently of any dispatch, and nothing inside a step is filtered.

**Step brackets.** Before each step the script guest calls its SDK's log binding with `cleat-hostcalls/<nonce>/open/<path>`, and after
the step returns, `cleat-hostcalls/<nonce>/close/<path>`. After its last top-level step it emits `cleat-hostcalls/<nonce>/return`. The nonce
is in the guest's input and changes per run, so a case's own log text cannot collide with a bracket. `durable-log` is chosen as the carrier
because, read from the tree:

- it records nothing and is not a step, so it is never refused by a defer segment and does not change a history a replay will read
  (`engine/durablecalls.go:1150-1158`; the doc comment above it, `:1146-1149`, gives the reason);
- both ABIs reach the one Go function: the core export at `engine/wasmtime_hostfuncs_core.go:57` and the component callback at
  `engine/component_callbacks.go:210` both call `handler.DurableLog`, so one hook sees every bracket;
- every SDK binds it (Go `cleat/runtime_workflow.go:44-48`, Python `python-sdk/cleat_sdk/host_calls.py:1723-1740`, Rust
  `crates/cleat-sdk/src/host_calls.rs:713-715`, TypeScript and C# by name in `packages/cleat-ts/index.ts` and
  `packages/cleat-csharp/src/Bindings/HostCalls.cs`; the last two are a name match, not a reading of the binding, so U12).

The bracket hook sits at the **top** of `DurableLog`, before its `if s.isReplay { return 0 }` (`:1151-1153`), so brackets are seen on replay
too. A bracket's own dispatch is labelled a bracket and never counts as a step's dispatch.

**Precondition, checked first in every leg.** Before any case, the runner runs a probe script, `[log "probe"]`, in `fresh` and `replay`, and
requires exactly `open 0`, `0 log`, `close 0`, `return`, `end completed` in both. If an SDK's log binding drops, buffers or reorders calls,
or skips the host on replay, the probe fails and the **leg** is UNMEASURED by name: no case can be attributed in it. The probe's
known-positive is run once in S1b-2's self-test: a guest built with brackets suppressed on replay must make the probe report UNMEASURED.

**The trace.** S1a adds a test-only engine option that records, in entry order:

| Field | Meaning | Source |
|---|---|---|
| `seq` | order of entry | the wrapper |
| `identity` | `core:<export>` or `wit:<function>` | `hostFunc` for core (`engine/wasmtime_hostbudget.go:175-186`), the callback map for components (`engine/component_callbacks.go:1731`, `:1855`) |
| `bracket` | `open <path>`, `close <path>` or `return`, for a `durable-log` dispatch carrying the prefix; absent otherwise | the hook in `DurableLog` |
| `refused` | the dispatcher's frontier decision; `null` for a host function with no step spec | `engine/step_dispatcher.go:640-652` |
| `stop` | the function returned `callSuspendSentinel`, which the dispatcher returns on a refusal (`engine/step_dispatcher.go:651`) and each inline refusal site returns on the line after its check (section 3.6) | the core wrapper sees the return values (`engine/wasmtime_hostbudget.go:181-183`). For a component callback: every stop handed to the guest is `callOutcome{suspended: true}` (`engine/component_cgo.go:1235`), produced either by `decodeCallOutcome`, which tests the sentinel first and by mask (`engine/component_cgo.go:1233-1236`), or by the five callbacks that test the mask on the packed word themselves (`engine/component_callbacks.go:354-357`, `:741`, `:820`, `:896`, `:1480`), and written by `setResultCallOutcome`'s `case out.suspended` (`engine/component_cgo.go:1287-1293`). The hook on that branch marks the dispatch in flight. **It is not the only way a component callback hands over a stop**: a callback whose WIT result is a bare `u64`/`s64` in a layout that **reserves the generic stop bit** (`callSuspendSentinel`, bit 31, `engine/memory.go:418`) returns the word through `setResultU64` (`engine/component_cgo.go:1097`), so the stop bit reaches the guest binding. `durable-run-detached` is the real path (`engine/component_callbacks.go:1322-1340`, `python-sdk/wit/cleat.wit:522`): `dispatchRunDetached` calls `handler.RunDetached`; `execSession.RunDetached` (`engine/children.go:838-840`) takes the code from `runDetached` (`:861`) through a multi-result assignment and a local return, and `runDetached` returns `callSuspendSentinel` inline at `:924` and `:926`; it never reaches `setResultCallOutcome` and makes no stop-dispatcher hop. So there is **a second hook, on `setResultU64` and its signed sibling, armed only for an identity whose ABI result layout reserves the generic stop bit** (the trace option's `ReturnsWord` set, derived from the layout and the returned-value analysis below; a packed layout whose bit 31 is ordinary data is **not** armed — `durable-sleep`'s `packSleepResult(status, durationMs)` (`engine/helpers.go:64-68`, `engine/durablecalls.go:948-951`) puts duration in bits 0-55, so `2^31` ms sets bit 31 as duration data; `durable-sleep` suspends through its status byte and the `suspends` observation and has no generic stop source): it marks the dispatch in flight as `stop` when the written word carries `callSuspendSentinel`. A callback that reaches neither path cannot hand over a stop, and its `stop` has no source (section 3.6). Reaching `setResultU64` is not enough: plain values (`durable-now`, `durable-random`) and packed words whose bit 31 is data (`durable-sleep`) reach it without being generic stop words. S1a derives each identity's stop source from the ABI result layout and follows the relevant returned value through assignments and tuple results (S1a's reusable classifier), and compares it with the row's `returns_word` on the real tree in S1b-2; S1b-2 also flips a stop-bit row to `false` and requires the agreement check to name the identity and both answers, so a hook armed only by `returns_word` cannot hide a false negative on the numeric return path. At run time the two hooks record which identities reached either path, and a dispatch with a stop on an identity classed "no source" fails by name (section 8, S1a, S1b-2) |
| `suspends` | the session's suspension was set or replaced during this dispatch | **observed at the dispatch, not at a setter.** Each of the two wrappers every host function already passes through, `hostFunc`'s closure for a core module (`engine/wasmtime_hostbudget.go:180-184`) and `goComponentCallback` for a component (`engine/component_cgo.go:1717`, around its dispatch switch at `:1741`), reads the session's `suspendErr` through the handler it already holds (`wasmtimeBackend.handler`, `engine/backend_wasmtime.go:62`), by a test-only accessor S1a adds and only when the option is set, before and after the call; the flag is set when the value after is non-nil and is not the same pointer as before. That covers every way the field is written, not only `suspendFor` (`engine/park.go:238-239`, the refused waits' path, `engine/durablecalls.go:1007` is a call site) but the direct assignments that bypass it: the child waits (`engine/children.go:360`, `:639`, `:800`), continue-as-new (`engine/lifecycle.go:52-79`, `:230`), scope (`engine/scope.go:217`, `:225`), the update writer (`engine/updater.go:301`, `:338`) and shutdown (`engine/durablecalls.go:355`); re-derive the set with `git grep -n 'suspendErr *= *&' -- 'engine/*.go' ':!*_test.go'`, whose known-positive is `engine/park.go:239`. Every one allocates a new `&SuspendError{…}` and no code writes a field of an existing one (`git grep -nE 'suspendErr\.[A-Za-z]+ *=[^=]' -- 'engine/*.go' ':!*_test.go'` prints nothing; the same pattern with `==` prints `engine/lifecycle.go:21`, its known-positive), so pointer inequality sees a replacement as well as a first set. A hook per setter would have to be found again for each new one, and the first design here, a hook in `suspendFor` alone, missed every child wait; the wrapper sees all of them, including setters added later. S1a's control separates a pending child wait from an answered one (section 8) |
| `answer` | the string the host handed the guest as this dispatch's result, for a host function whose result is a string; absent otherwise | recorded where each ABI writes it, marking the dispatch in flight: `writeResult` (`engine/flush.go:18`) and `writeOut` (`engine/flush.go:84`) for a core module; `setResultString` (`engine/component_cgo.go:1133`) and the payload of `setResultCallOutcome` (`engine/component_cgo.go:1287`) for a component (the component `durable-poll-child` reaches the first, `engine/component_callbacks.go:538`) |
| `handle_in` | for a dispatch of a handle-taking K2 or K4 identity (its call-table row's handle parameter): what the host received as that argument, **normalised to a list of literal id strings** (decoded, no length prefix or quoting; one element for a single-id parameter, so one comparison serves both ABIs and the seeded id is written once in the case). **`durable-await-all-children` and `durable-await-any-child` receive a JSON array of run ids** (`python-sdk/wit/cleat.wit:250,258`): the runner substitutes each `{"$handle": "c1"}` element of the `args` array with its seeded id, in order, and the trace parses the received JSON array into the same list, **in order and with its length**. It is compared to the list of seeded ids of the `$handle` names the step uses; a case credited `D2.continue` earns it only when the lists are equal, so a missing, extra, reordered or wrong member is a named difference at that index. A wait companion (`U.wait`, `D1.stop`) settles the same ordered seed list by name under section 3.3's list rules (all seeds for `await-all-children`, at least the settled member for `await-any-child`), and its wake's `handle_in` is compared the same way | the wrapper, on entry, as for `pair_in` |
| `pair_out`, `pair_in` | for `durable-wait-for-event-resumable` only: `pair_out` is the `D,K` pair (deadline, attempt) the host packed into the buffer when it answered code 9 (`engine/wait_for_event_interrupt.go:52-56`); `pair_in` is the deadline and attempt the **next** target dispatch received as arguments. Both are read at the ABI boundary by the same wrapper, never from the guest | the wrapper (the buffer on the answer, the arguments on entry) |
| `abi_code` | the code the function returned, decoded inside the engine with the step's declared `Result` layout (`engine/step_dispatcher.go:66-77,218-220`); for a component, the `code` of the returned `call-failure`, or, for the three callbacks that answer a status word on success (`cleat_poll_cancellation`, `cleat_poll_update`, `cleat_side_effect_recorded`), that word's code (`recordWordCode`, `engine/hostcalltrace_wasmtime.go`; ABI.md 2.26c); `null` for a host function with no step spec, whose F credits' ABI half is UNMEASURED (U10) | the dispatcher |

and two engine events, `drain host` where the host drain switches on (`setDeferDrain(true)`, `engine/durablecalls.go:114`) and `end`, the
execution's result (`completed`, `suspended` with `SuspendResult.Reason`, `failed`).

**From trace to tokens: nothing inside a step is dropped.** The runner turns the raw trace into a token list:

1. each bracket becomes its token (`open 1.1`, `close 1.1`, `return`), and `drain host` and `end` become theirs;
2. a non-bracket dispatch **inside an open bracket** (between `open p` and the next bracket token) is attributed to step `p`, and is
   labelled from **step `p`'s declared op**, never by looking its identity up among the case's ops. Two ops can share a target: `call` and
   `service` are both in `durable-call`'s row (section 3.8), and `TestD0KnownPositive` has both in one script (section 3.6), so a lookup by
   identity has two answers and whichever it picked would mislabel the other step. With `o` the op the script gives step `p`:
   - the dispatch's identity is `o`'s target on this ABI (its call-table row's identity, section 3.3): the token is
     `<p> <o> [refused] [stop] [suspends] [code=<n>]` for the first such dispatch inside step `p`, and `<p> <o>#<k> [flags]` for the
     `k`-th, `k >= 2`, so a repeated target is visible in the token itself and a case with no repeat reads exactly as before;
   - otherwise, it is an identity the op table declares in `o`'s in-step pattern for this SDK (below): the token is
     `<p> <o>/<identity> [flags]`, the identity spelled out, so a secondary dispatch is compared by what it entered and not by a label.
     **A case is written once for every leg, and the same logical secondary dispatch has a different identity per ABI** (the resumable wait's
     update poll is `core:cleat_poll_update`, `engine/imports.go:595`, on Go and `wit:durable-poll-update`,
     `python-sdk/cleat_sdk/host_calls.py:3187-3190`, `engine/component_callbacks.go:974`, on Python). So an expected sequence names a
     secondary dispatch by **role**, `<p> <o>/@<call>`, where `<call>` is the call-table name (`@durable-poll-update`), never by a raw
     identity. Before the comparison the runner **resolves each role to the identity of that call's row for the leg's ABI** (`identities.core`
     or `identities.wit`, section 3.8), a table the guard checks against the tree independently of any SDK, and the observed token is spelled
     with the real identity as above. The comparison is therefore exact per leg: an SDK that dispatches `@durable-poll-signal` where the
     case expects `@durable-poll-update` is in no element of the pattern, so it is a `!` token by the last bullet below, `<p> !wit:durable-poll-signal`, against the resolved
     `<p> <o>/wit:durable-poll-update`, and fails at that token. A role that names no call-table row, a role whose row has no identity for
     the leg's ABI (a `wit`-only row named by a pattern on a core leg), or an op-table pattern element that is not a role, is a guard error
     naming the role and the ABI, before any run. S1b-2 pins the fixture in section 6.2 (a resumable wait whose sequence passes on a core leg and on a component leg,
     and whose wrong-role control fails on both);
   - otherwise: `<p> !<identity>`, which no expected sequence contains, so it can never match.

   A step whose op is in no call-table row is refused by the guard before any run (section 3.8, `ops`), so `o` always has a target;
3. a dispatch **outside every bracket** is attributed to no step. It must be in the SDK's declared `ambient.outside` set (inventory, each
   entry with a reason), or the tuple fails naming it; if it is declared, it is listed in the result row and is **not** a token. It can earn
   nothing. One identity is taken out before rules 1 to 3 apply: a plain dispatch of an identity in the SDK's declared `ambient.anywhere` set
   (below) is listed and is no token wherever it lands, inside a step, between brackets, or after a step unwound.

The only dispatches that ever leave the token list are those of step 3, which are outside every step by construction, and those of an
`ambient.anywhere` identity. **Every other dispatch inside a step is a token.** `ambient.anywhere` is for an identity the SDK's own
runtime dispatches on its own account (the TypeScript guest's QuickJS interrupt handler polls the host's interrupt flag from the bytecode
loop, cleat#3922, so the poll lands wherever the count of executed bytecodes puts it, and a guest edit moves it, cleat#5207). It is
declared per SDK, with a reason, and three tree rules bound it: the identity must also be in that SDK's `expected_unsupported` (no op's target,
so no declared-gap tuple that ran can be credited for it), must not also be in `ambient.outside`, and a dispatch that handed the guest a
stop or a suspension is never dropped. The engine's trace is unchanged: it records the poll, and the guard declines to count it. If an SDK's binding legitimately makes more than one call inside a step, the **op table** in the runner
declares that op's in-step pattern once, per SDK, with a reason, and the expected sequence is written with the tokens rule 2 gives those
dispatches, so they are still compared, not dropped, and a secondary dispatch through any other identity is a `!` token. Both shapes the
tree has come from the resumable wait (section 10, U8): **secondary dispatches**, the update handlers the binding dispatches inside the
step, each element a role `@<call>` (above), so the pattern is written once per SDK and op and resolved per leg, never per ABI; and **a repeated target**, because every SDK's wait calls the host again when it answers
code 9 (Go at `cleat/runtime_signals.go:345-355`, Python at `python-sdk/cleat_sdk/host_calls.py:2915-2927`), so a case with one
interruption dispatches the op's own target twice inside one step. Both bindings also dispatch updates before their first call (Go
`cleat/runtime_signals.go:335`, Python `python-sdk/cleat_sdk/host_calls.py:2893`). The pattern for that loop is written

    wait_for_event_resumable  →  (@<call>)* (target code=9 (@<call>)*)* target

and S4 reads each SDK's secondary dispatches (U8) and writes each as the role of the call it enters, `@durable-poll-update`; the identity
it resolves to differs per ABI and is read from the call table, not written in the pattern.

**A repeated target is placed, and the placement, not the order, says which dispatch earns what.** A pattern that names its own target more
than once gives each position one of two kinds, and the loop has exactly these two:

- a **re-entry**, every target position but the last, written `target code=9`: the binding calls again only because the host answered
  code 9, so a re-entry is a dispatch whose `abi_code` is 9 and which can carry no `refused`, `stop` or `suspends`;
- the **final** target position, whose answer the binding hands back, and the only one that may carry `refused`, `stop` or `suspends`, since
  each of those ends the step.

So, with `n` target dispatches inside step `p` (`n = 1` when nothing interrupts):

- every credit of the op's classes other than `I` (S, F, L, V, N, U, R, D) is earned at the **final** token, `<p> <o>` when `n = 1` and
  `<p> <o>#<n>` otherwise;
- an `I.*` credit is earned at the **re-entry** tokens, `<p> <o> code=9` and each `<p> <o>#<k> code=9` for `k < n`, each followed by the
  secondary dispatches its pattern element places, together with the outcome's own assertions (section 3.2, dimension I: the handler's
  marker, then the event, at the first deadline);
- **the forwarded pair is compared exactly.** For every re-entry, the runner requires `pair_in` of the next target dispatch to equal `pair_out` of the re-entry before it, deadline **and** attempt (the binding forwards them at `cleat/runtime_signals.go:349-355` and `python-sdk/cleat_sdk/host_calls.py:2915-2930`). `I.deadline-unchanged` is earned only when that holds for every re-entry and the final answer arrives at the first deadline; a binding that forwards the right deadline with a changed attempt fails by name on `pair_in`. S1b-2 pins a control that changes only the attempt and loses the credit;
- a token whose position is not the kind a credit needs earns nothing: a final token carrying `code=9`, or a re-entry without it,
  differs from the expected sequence at that token, and the credit fails by name.
- **`EarnCredit` enforces the placement on the recorded dispatches** (`placementProblem`, `tests/hostcalls/guard/credit.go`, cleat#5183): an `I.*` credit needs a target dispatch answered code 9 with a later target dispatch after it, and every other credit needs the step's last target dispatch not to be a code-9 answer, so the rule does not depend on the tokens alone. The update poll the binding dispatches before its first call and after each re-entry is dropped by the runner's comparison (`pollingOps`, `tests/hostcalls/runner/templates.go`), so a case's `want.trace` names the other secondary dispatches (`@durable-complete-update`, the completion of a request no handler is registered for) and not the poll, while the declared pattern is `(target code=9 (@durable-complete-update)*)* target`. The static ambiguity check (`CheckPatterns`) skips an SDK that declares the row's identity an expected gap: it has no arm, so no tuple of the case can run on it and nothing can be credited to it, and the pattern is demanded, by the same message, the day its entry is deleted.

**Comparison.** The token list must **equal** the mode's expected `sequence` (section 3.3; for a scaffold mode, the template of section 3.6).
That is fixed before the run, so an early stop, a step that ran twice, a bracket that never closed, and a dispatch through the wrong export
are all a named difference at a named token.

**Credit, with explicit-call attribution.** A credit `(outcome, step p)` in mode `m` is earned only if all of these hold:

1. the token list equals `m`'s expected sequence;
2. that sequence holds `<p> <op>` with the flags the outcome needs, so the target identity was dispatched **inside step p's brackets**,
   by the call the step made, and not by anything between steps;
3. the (SDK, op) pair is not **ambiguous**: step `p` holds the op's **own** target no more times than that SDK's declared pattern
   **places** it (above), and every repeat the pattern names is marked as a re-entry (`code=9`) or the final position. A repeat the pattern does not place cannot have its dispatches told
   apart by order alone: an SDK that declares no repeat for the op and whose step holds the target twice (a binding that calls its target and
   then a helper that calls it again), or a pattern that names the target twice without those markers. The guard refuses every credit on such a
   pair, on the expected sequence before any run (`guard.CheckTree`: a case's `sequence` holding more target tokens for a step than the
   SDK's pattern places, or a pattern repeating its target without those markers) and on the observed tokens after (`guard.CheckResults`), and the
   identity is `listed pending: attribution ambiguous for <op> #<issue>` for that SDK. One repeat is known today, the resumable wait's
   code-9 loop (U8), and it is placed, so its credits are earned as above and S4's done-when holds for it. **No unplaced repeat is known**;
   the rule exists so that the first one is a named listing, not a credit;
4. the outcome's own assertions pass (outcome, effects, history, `abi_code`).

So `durable-defer-phase`, which is both a coverage row and a call SDK runtimes make around a drain, is credited only by a
`durable-defer-phase` dispatch between `open p` and `close p`. A runtime call of it before `open 1.0` is outside every bracket, so it is an
ambient entry and nothing else. A binding that answers from a cached value makes **no** dispatch inside its brackets; the tokens read
`open p`, `close p`, and the credit fails by name.

**SDK-side refusal.** A V credit, or an L credit whose answer on that ABI is an SDK refusal (cleat#5183: the evidence rule is unchanged, so an L credit with `layers` needs the same empty brackets, `raised` outcome and passing sibling), with `"layers": ["sdk"]`, or both layers, may be earned by a step whose bracket is **empty**. Two things
together are the evidence that the public binding ran and the host was untouched:

1. the step's outcome is `raised`, and in the **raw** trace there is **no dispatch of any kind** between `open p` and `close p`, ambient or
   not (nothing is filtered inside a step except an `ambient.anywhere` dispatch, which the runtime made on its own account and is dropped from
   the brackets wherever it landed, so an empty pair is an empty host apart from it);
2. in the same leg and run, **a passing credit for the same op** has a step whose brackets hold a dispatch of the target identity. That
   shows the guest's arm for this op calls a binding that reaches the host, and the adapter holds no argument logic (section 5.2) that could
   refuse on its own.

A step whose brackets are empty and whose op has no such passing sibling is reported as "no evidence the binding reaches the host", not
credited. **The result file records which rule earned each credit**: `"layer": "host"`, or `"layer": "sdk"` with the sibling's tuple
name and step. The aggregate does not take that field on trust; it re-applies the same rule to the recorded raw dispatches (section 6.1),
so the evidence for `covered` is the evidence for the layer that refused, in the leg and in the aggregate alike. A step whose brackets hold any dispatch is not an SDK-side refusal, whatever its outcome says. A V credit with `"layers":
["host"]` needs a dispatch of the target inside the brackets with the expected `abi_code`. With both layers allowed, the result row
records which layer refused, and the matrix shows it.

**Static and dynamic are one fact for an import the guest does not declare.** The backend registers only the imports a core module declares
(`skipIfNotNeeded`, `engine/wasmtime_hostfuncs.go:15-19`), and a component cannot call a function it does not import (its import list is
read with `wasm.StrictComponentImportList`, `wasm/component_imports.go:23`). So for an identity the guest does not import, "not in the import
list" and "never dispatched" are the same observation, not two independent ones. The import list is still read first, because it lets the
runner report such a case as `unsupported` (a missing binding, section 3.4) instead of as a trace mismatch. Only the dispatch trace is
evidence for an identity the guest **does** import. Reporting `unsupported` is not accepting it: the status passes the leg only for an
identity in the SDK's `expected_unsupported` (section 3.4).

## 6. The coverage guard

### 6.1 What it checks

`TestEveryHostCallIsCoveredOrListed`, in `tests/hostcalls/`. Inputs, recomputed on every run:

1. **U**, the universe of identities: `wit:<name>` for each WIT function (parsed with the regexes at `tests/csharp/unbound_drift_test.go:32-33`)
   and `core:<name>` for each export (`.Export("…")` over `engine/imports.go`).
2. **A**, each SDK's ABI (`core` or `component`, section 5.2). An SDK's universe is the identities of its ABI. Identities of the other ABI are
   not listed for it: they cannot be reached, and the leg's language check (section 5.2) is what proves which ABI ran.
3. **I**, `inventory.json`. Per SDK: `abi`; `leg`, either `"required"` or `"pending: <why> #<issue>"`; `failure_surface` and `failure_gaps`
   (section 3.4); `expected_unsupported` (section 3.4); the op table's `method` per op (section 6.6); `ambient.outside`, `ambient.anywhere` and the per-op
   in-step patterns (section 5.4), each entry with a reason. Per identity in the SDK's
   universe: `{ "status": "covered" }` or `{ "status": "listed", "reason": "pending: <why> #<issue>" | "permanent: <why>" }` (prefixes as
   `bindingReasonPrefix`, `tests/typescript/typescript_bindings_test.go:139`); a `permanent:` reason is accepted only for one of the four K5
   names or where that SDK's `permanentFor` allowlist (section 3.4) carries the identity, cited to the tree line that says why (amended by
   cleat#5125). Top level: `unclaimed_specs` (section 3.2).
4. **C**, the case files, with each call's `requires`, `na`, `codes`, credits, `only_abi` declarations, `host.seed` and per-mode traces
   (sections 3.2, 3.3), and **T**, the call table `calls.json`, with each call's class, identities, `ops`, `step`, `d_slot` and `cases`
   (section 3.8). Every op's target on each ABI is derived from T, never read from C.
5. **K**, `known-failures.json` (section 7.5).
6. **O**, the result files from **this run**, already reconciled by the aggregate (section 7.4), one per required leg. **O exists only in
   the aggregate job**, so the rows that read it run only there, through the guard's second entry point (section 6.5).
7. **M**, the milestone (section 6.4), derived from the tree and not declared.

Failures, each reported by name, never as a count. The last column is when the check applies to the **tree**; every row runs on fixtures in
the self-test from the slice that writes it (section 6.4). A row marked **aggregate** reads O and runs only in the aggregate's entry point;
every other row is a **tree** row and runs in both (section 6.5):

| Violation | Message names | On the tree |
|---|---|---|
| an identity in an SDK's universe with no inventory entry | the identity and the SDK | always |
| a floor outcome ID in neither `requires` nor `na`, or an `na` with no reason or a reason under 16 characters | the call and the outcome ID | every case file present |
| a code from `engine.GuestCallErrorCodes()` with no key in `codes`; a `produced_at` whose path is untracked or whose line does not exist; a `produced_at` line that carries none of that code's tokens, or carries one only as its declaration (section 3.2) | the call, the code, the accepted tokens, and the cited line's text | every case file present |
| a WIT parameter with no `V.<param>` in `requires` or `na` | the call and the parameter | every case file present |
| a `d_slot` whose `by` disagrees with the tree: `spec-refuse` citing a line that is not that spec's `Refuse:` field; `spec-default` whose spec literal has a `Refuse:` field, or whose cite is not the dispatcher's default line, or whose slot is not `D0.refused`; `inline` whose line has no `stopBeforeNewWork()`; a slot value the `by` row does not allow (section 3.2); a K1-K4 row with no `d_slot` | the call, the `by`, and the cited line's text | every call-table row, from S1b-1 |
| a step spec `Name:` in `engine/*.go` named by no call-table row's `step` and not in `unclaimed_specs`; a row whose core identity disagrees with its `step` by the `abiImportFor` convention | the spec name, or the call | from S1b-1 |
| an identity in U in no call-table row or in two; a row naming an identity not in U; a case file whose `call` has no row or whose `class` differs from its row's | the identity, or the call | from S1b-1 |
| **a row `required` with no case file, or a case file whose row is not `required`**; a `pending` with no issue number; a `permanent:` on a row that is not K5 | the call, and the expected path `tests/hostcalls/cases/<call>.json` | from S1b-1 |
| a call-table row that is not `required` while one of its identities is `covered` for some SDK | the call, the identity and the SDK | gated milestone |
| a required outcome ID with no credit in any case | the call and the outcome ID | every case file present |
| a credit whose step path is not in the script | the case and the step | every case file present |
| an op in no call-table row's `ops`, or in two; a K1-K4 row with no op | the op, or the call | from S1b-1 |
| **case applicability** (section 3.3): a case that uses, at any step (top level, defer body, helper or marker), an op with no target on an ABI its call has, without an `only_abi` naming exactly the ABIs it does apply to; an `only_abi` the call table does not bear out, or with a reason under 16 characters | the case, the step, the op and the ABI | every case file present |
| **per-ABI floor**: for an ABI the call has, a required outcome ID with no credit in a case that applies on that ABI (a component-only outcome on `core` excepted, section 3.3) | the call, the outcome ID and the ABI | every case file present |
| **handles** (section 3.3): a `$handle` naming no seed; a `$from` naming a step that is not earlier in the same body, or in a case whose credits derive a scaffold mode; a `$unknown` in a case crediting any `U.*` or `D*` ID; a `D3.answers` credit whose X's handle is seeded in a non-terminal state; a `U.wait`, `D1.*` or `D2.continue` credit whose X's handle is not settled by name in the case's `wake` block; a child seed carrying a `completed_at` field (the instant is the runner's); a `poll_child` step whose handle a `wake` block settles | the case, the step and the handle | every case file present |
| a `d_slot` with a `when` whose condition a case crediting that slot does not meet (for `durable-poll-update`, a case with no update store in `host`) | the call, the case and the `when` | every case file present |
| a credit whose derived modes need a block (`replay` for a `replay` mode; `wake` for a `wake` or a `g2` mode, section 3.3), in a case without it. `d0`, `d0reg`, `g1` and `h` need none: their scaffold is the runner's | the case and the mode | every case file present |
| a mode's expected trace in which a script step is in neither `sequence` nor `omitted`, or in both; a `sequence` not ending in `end`; an `open` after a stop token in the same body; **in one body** (the top level, or one defer body `p`), more than one unclosed `open`, or an unclosed step whose dispatch token carries no stop token (section 3.3: the rule is per body, so the `h` template's two unclosed steps, one per body, pass) | the case, the mode and the step path | every case file present |
| a credit on an (SDK, op) pair that is **ambiguous** (section 5.4, credit rule 3): a case's `sequence` holding a step's own target more times than that SDK's pattern places it, or a pattern repeating its target without re-entry markers. A placed repeat (the resumable wait's code-9 loop) is not ambiguous | the SDK, the op, the step and its in-step pattern | from S1b-2 |
| **aggregate**: a `covered` (identity, SDK) for which some required outcome ID has no credit **earned in O under the evidence rule of the layer that refused** (section 5.4). `host`: the tuple passed, and the target was dispatched inside that step's brackets. `sdk` (a V credit that allows it): the tuple passed, the step's **raw** brackets hold no dispatch of any kind (an `ambient.anywhere` dispatch is not one), its outcome is `raised`, and the named sibling tuple is in O, from the same leg, with status `pass`, and its step's brackets hold the target. The aggregate re-derives the layer from the recorded raw dispatches and fails a result whose `layer` field disagrees | the identity, SDK, outcome ID, the case ids whose credits ran, each step's tokens (or "none ran"), and for `sdk` the sibling's name and status | gated milestone |
| **tree**: any `covered` row before the gated milestone | "no results exist before the gated milestone" | inventory milestone |
| **aggregate**: a `covered` (identity, SDK) with a required credit whose tuple is `known` | the identity, SDK and the known-failure entry | gated milestone |
| a `listed` entry with no reason, a reason without `pending:`/`permanent:`, or a `pending:` with no issue number | the identity and SDK | always |
| an inventory entry whose identity is not in the universe (renamed or removed) | the entry | always |
| a `permanent:` entry for an identity that is neither one of the four K5 names nor recorded in its SDK's `permanentFor`, or whose cite is untracked, does not exist, or does not carry the export name; a `permanentFor` entry its SDK's inventory does not carry | the identity | always |
| a tier-1 SDK (`tiers.yaml` `tier1.languages`) whose `leg` is not `required` | the SDK | gated milestone |
| a `known-failures.json` entry for a tier-1 SDK that is not a recorded departure; any entry whose `departures` is empty or names `precondition` (section 7.5) | the SDK, case and mode | from S1b-2 (the ledger exists from then) |
| a `failure_gaps` entry without `pending:` and an issue; a field in both `failure_surface` and `failure_gaps` | the SDK and field | always |
| an `expected_unsupported` entry without `pending:` and an issue or a `permanent:` record under its SDK's `permanentFor`; one whose identity is not in the SDK's universe; one whose identity is not `listed` for that SDK with a `pending:` reason carrying the same issue number, or with the same `permanent:` text as the value | the SDK, the identity and both issue numbers | always |
| **leg and aggregate**: a tuple with status `unsupported` for an identity not in its SDK's `expected_unsupported`; an `unsupported` reported at a step no credit names (a helper, marker or uncredited defer-body step), whatever the SDK declares; an `expected_unsupported` identity with a tuple in E whose status is not `unsupported` (stale) | the SDK, the identity, and the tuple's name, op and step | whenever a leg is selected (the leg's `TestMain`), and in the aggregate over O |
| an op-table `method` that is not in the method surface `scripts/sdk-host-call-coverage.py` computes for that SDK (section 6.6); a `composite-only` declaration whose field is not in that script's `COMPOSITE_ONLY_ADAPTER_FIELDS`, read by import, or that is made for an SDK whose surface function does not subtract that set, or whose reason is under 16 characters | the SDK, the op, the method or the field | from each SDK's guest slice, for the SDKs that script measures |

The result-file rows are what is new relative to `TestEveryHostCallIsBoundOrListed`: a binding can agree with the tree and fail every call.

### 6.2 Its own controls

As `TestReconcileBindingsSelfTest` (`tests/typescript/typescript_bindings_test.go:289`) does, the guard, the runner's trace comparison, the
ledger matcher and the aggregate (section 7.4) are each a pure function over a struct, and a self-test feeds them fixtures **already broken**.
Each must produce its named violation, by text, and the clean fixture none:

The last column is the slice that writes the fixture, beside the check it exercises, and that must make it pass by text: a fixture is
written with its check, never before. A slice's done-when names its fixtures by this column (section 8), so "the self-test passes" is a
checkable set at the end of every slice. A row naming two or three slices is split between them as written: S1b-1 writes the guard's half, S1b-2 the
leg's, S7a the aggregate command's.

| Fixture | Violation it must name | Written in |
|---|---|---|
| an export in neither list | identity missing from the inventory | S0 |
| a K2 call whose `requires` omits `L.timeout.zero` and whose `na` does not mention it | floor ID not declared | S0 |
| an `na` entry `"L.timeout.zero": ""` | `na` without a reason | S0 |
| a `codes` object with no key `"4"` | code 4 not declared | S0 |
| `"7": { "produced_at": "engine/memory.go:327" }` | the cited line is the **declaration** of `errCodeOutputTruncated`, not a production site | S0 |
| `"7": { "produced_at": "engine/memory.go:1" }` | the cited line carries none of `callErrorOutputTruncated`, `errCodeOutputTruncated` (both names printed in full) | S0 |
| `"7": { "produced_at": "engine/memory.go:354" }` and, separately, `engine/callerrors.go:277` | none: each carries a token and is not a declaration | S0 |
| a line carrying `xOutputTruncatedSuffix` | no token: the match is a whole identifier, not a suffix | S0 |
| a call with WIT parameter `timeout-ms` and no `V.timeout-ms` in `requires` or `na` | parameter not declared | S0 |
| (the D-slot fixtures below are call-table rows, section 3.8) `side-effect-recorded` declaring `D3.answers` with `by: spec-default` | `spec-default` allows only `D0.refused`. The same call declaring `D0.refused`, `by: spec-default`, citing `engine/step_dispatcher.go:645`: none | S1b-1 |
| `side-effect-recorded` declaring `by: spec-refuse` citing `engine/lifecycle.go:543` | the cited line is not a `Refuse:` field of spec `side_effect_recorded` (it has none) | S1b-1 |
| `durable-child-workflow` declaring `D0.refused`, `by: inline`, citing `engine/children.go:167` | none; the same citing `engine/children.go:170`: the cited line does not contain `stopBeforeNewWork()` | S1b-1 |
| `durable-await-child` declaring `D3.answers`, `by: spec-refuse`, citing `engine/children.go:316` | none | S1b-1 |
| a spec `Name:` named by no call-table row and absent from `unclaimed_specs` | spec claimed by nothing | S1b-1 |
| **a required case file deleted while the others run**: a gated-milestone tree whose call table marks every K3 row `required`, with `cases/durable-log.json` removed and the other K3 files present, their tuples passing in O | guard: case file required by `calls.json` is missing, `tests/hostcalls/cases/durable-log.json`; leg: required call `durable-log` contributes no tuple to E; aggregate: the same, from its own E, exit 1. All three by name, while every other K3 tuple still passes | S1b-1 (guard); S1b-2 (leg); S7a (aggregate) |
| the same deletion with the row changed to `"cases": "pending: dropped"` | `pending` without an issue number | S1b-1 |
| the same deletion with the row changed to `"cases": "pending: dropped #1"` while `wit:durable-log` is `covered` for Go | case file pending for a covered identity, `wit:durable-log` (go) | S1b-1 |
| a case file `cases/durable-call.json` present while its row is `pending` (a partial file written early) | case file present for a call whose row is not `required` | S1b-1 |
| a `covered` entry whose case for a required ID was skipped | no passing credit for the ID | S1b-2 |
| **two exports, one dispatch**: `cleat_run_detached` and `cleat_start_detached` both `covered` for a core SDK, and every step's brackets hold `core:cleat_run_detached` | `core:cleat_start_detached` covered with no credit whose step dispatched it. The same fixture with `cleat_start_detached` `listed pending` produces no violation | S1b-2 |
| **a helper masks a wrong binding**: step `1`'s op is `start_detached`, its brackets hold `core:cleat_run_detached`, and a defer body later dispatches `core:cleat_start_detached` inside step `0.0`'s brackets | step `1`: token `1 !core:cleat_run_detached` where the sequence has `1 start_detached`; and step `0.0`: token `0.0 !core:cleat_start_detached` where the sequence has `0.0 service` | S1b-2 |
| **only the runtime supplies the target**: step `2`'s op is `defer_phase`; its brackets are empty (`open 2`, `close 2`); a `wit:durable-defer-phase` dispatch sits between `close 1` and `open 2`, and is declared `ambient.outside` | step `2` made no dispatch of `wit:durable-defer-phase`; the tokens read `open 2`, `close 2` where the sequence has `open 2`, `2 defer_phase`, `close 2`; the ambient dispatch at its `seq` is attributed to no step. | S1b-2 |
| the same fixture with the ambient dispatch **not** declared | additionally: undeclared dispatch outside every step, at its `seq` | S1b-2 |
| **a valid SDK-side refusal**: a `V.timeout-ms` credit with `layers: ["sdk"]`, raw brackets empty, outcome `raised`, and a passing credit for the same op whose brackets hold the target | none: credited, with the layer recorded as `sdk` | S1b-2 |
| **the same valid refusal, through reconciliation**: a gated-milestone tree in which the identity is `covered` and `V.timeout-ms` is one of its required IDs; O holds the refusal tuple (empty raw brackets, `layer: sdk`, sibling named) and the sibling tuple with status `pass`; every other required ID has a `host` credit | none: the aggregate's covered rule accepts the `sdk` credit, and the identity is `covered`. This is the fixture that proves an identity whose V outcome refuses in the SDK can be covered at all | S1b-2 |
| the same, with the sibling tuple `known` in O | aggregate: `sdk`-layer credit for `V.timeout-ms` has no passing sibling in O (sibling status `known`) | S1b-2 |
| the same, with the refusal tuple's recorded raw brackets holding a dispatch while its `layer` says `sdk` | aggregate: recorded layer `sdk` disagrees with the raw dispatches (one dispatch inside step `p`) | S1b-2 |
| **an SDK-side refusal with an ambient dispatch inside the step**: as above, but the raw trace has `wit:durable-poll-update` between `open p` and `close p`, an identity declared `ambient.outside` for that SDK | not an SDK-side refusal: step `p`'s brackets hold a dispatch (`wit:durable-poll-update` at its `seq`); the `ambient.outside` declaration does not apply inside a step | S1b-2 |
| the same refusal with no passing sibling for the op | no evidence the binding reaches the host | S1b-2 |
| **a placed repeat** (clean): SDK `x`'s op `wait_for_event_resumable` declared `(target code=9 (@durable-poll-update)*)* target`; a case crediting an `I.*` ID and an `S.*` ID at step `1`, its `sequence` holding `1 wait_for_event_resumable code=9`, `1 wait_for_event_resumable/@durable-poll-update`, `1 wait_for_event_resumable#2`; observed on a component leg with `wit:durable-poll-update` between the two target dispatches | none: the `I.*` credit is earned at the re-entry token, the `S.*` credit at `#2`, the final token | S1b-2 |
| the same placed repeat, where the SDK forwards the right deadline and attempt `K+1` instead of `K` | `pair_in` of `1 wait_for_event_resumable#2` is `(D, K+1)`, `pair_out` of the re-entry was `(D, K)`; `I.deadline-unchanged` is not earned | S1b-2 |
| the same placed-repeat fixture, observed with the two kinds swapped: `1 wait_for_event_resumable`, `1 wait_for_event_resumable/wit:durable-poll-update`, `1 wait_for_event_resumable#2 code=9` (observed tokens, the real identity) | `1 wait_for_event_resumable` where the sequence has `1 wait_for_event_resumable code=9`: a re-entry without code 9; neither credit is earned | S1b-2 |
| **an unplaced repeat** (ambiguous): SDK `x`'s op `call` declares no pattern, and a case's `sequence` holds `1 call` and `1 call#2`; and a pattern for `call` written `target (@send)* target`, with no re-entry marker | credit on ambiguous pair `x`/`call`: step `1` holds target `core:cleat_call` 2 times, the declared pattern places it once; and: the pattern for `x`/`call` repeats its target without re-entry markers | S1b-2 |
| **an early stop in `g1`**: the observed tokens end `open 1.0`, `1.0 service`, `close 1.0`, `end suspended` (X never entered) | the first difference: `end suspended` where the template has `open 1.1`; and the precondition: the tuple is UNMEASURED, not passed | S4 |
| **`d0` running past the stop**: X refused, but the guest went on. Observed `1 call refused stop`, `close 1`, `open 2`, `2 service` | `close 1` where the template has `drain host` (the flags agree, so the dispatch token is equal and the first difference is the next one); step `2` is in `omitted` and was opened | S1b-2 |
| **`d0` with a refusal that did not happen**: observed `1 call`, `close 1`, … against the `durable-call` template | `1 call` where the template has `1 call refused stop`: the first difference is the dispatch token, before any `close 1` (the shape of S1b's falsification, section 3.6) | S1b-2 |
| **an omitted step missing from both lists**: a `fresh` trace whose script has steps `0`-`2` and whose `sequence` and `omitted` mention only `0` and `1` | step `2` in neither `sequence` nor `omitted` | S0 |
| **the bracket rule is per body** (section 3.3): the literal `h` sequence `open 0`, `0 defer`, `close 0`, `open 1`, `1 defer`, `close 1`, `open 2`, `2 service refused stop`, `drain host`, `open 1.0`, `1.0 service`, `close 1.0`, `open 1.1`, `1.1 X suspends`, `open 0.0`, `0.0 service`, `close 0.0`, `end suspended <reason>`, with `omitted` `1.2` | none: two steps are unclosed, `2` in the top-level body and `1.1` in defer body `1`, one per body, and each carries a stop token | S0 |
| the same sequence with `close 0.0` removed (an unrelated missing close) | step `0.0` (defer body `0`) has `open` and no `close`, and its dispatch carries no stop token | S0 |
| the same sequence with `close 1.0` removed | defer body `1` has two unclosed steps, `1.0` and `1.1` | S0 |
| **`g2` with no `wake` block**: a case crediting `D1.wake` without `wake` | credit `D1.wake` needs mode `g2`, which needs a `wake` block | S0 |
| **the bracket probe with brackets dropped on replay** | leg UNMEASURED: the probe's `replay` tokens lack `open 0` | S1b-2 |
| an outcome `raised` carrying `code: 4` for an SDK whose failure surface is `text` (a fixture surface set on the test's own tree: `TestUnsupportedAndFailureSurface`, `TestLegFailureSurface`) | field `code` outside that SDK's failure surface | S1b-2 |
| a `covered` identity whose required credit's tuple is `known` | covered with a known failure | S1b-2 |
| **ledger, exact match**: entry departures `{trace: …, suspended: false}`, observed failed set the same | none: `known` | S1b-2 |
| **ledger, a different failure in the same tuple**: entry lists `outcome@x.kind` observed `{"kind":"ok","empty":true}`; the run fails instead at `trace` with `1.1 !core:cleat_await_promise` (a dispatch through the wrong export) and its `outcome@x.kind` passes | `fail`, not `known`: listed departure `outcome@x.kind` did not occur; unlisted failure `trace` occurred, with both values printed | S1b-2 |
| **ledger, same assertion, different value**: entry `suspended: false`, observed `suspended: {"reason": "…"}` | `fail`: `suspended` observed a different value than the entry | S1b-2 |
| **ledger, one extra failure**: the listed departures plus a failing `effects.service` | `fail`: unlisted failure `effects.service` | S1b-2 |
| **ledger, stale** | the listed tuple passed: delete the entry | S1b-2 |
| a tier-1 `known-failures.json` entry with no `abi_cite`; the same with `abi_cite: "ABI.md:714"` and issue 5185; issue 4537 against the same line is refused | not a recorded departure; the second produces no violation | S1b-2 |
| **a required replay mode is deleted**: a case whose `S.value` credit derives `replay`, with its `replay` block removed | credit `S.value` needs mode `replay`; the case has no `replay` block | S0 |
| **a replay tuple is missing**: the case is intact, and the result file has its `fresh` tuple and no `replay` tuple | aggregate: tuple `<sdk>/<call>/<case>/replay` missing from the artifact | S7a |
| **a failed leg uploads a current artifact with tuples missing**: a header that matches the run, one tuple absent, and the job's conclusion `failure` | aggregate: leg `<sdk>` concluded `failure`, **and** the missing tuple by name; exit 1 | S7a |
| the same leg with conclusion `cancelled`, and no artifact | aggregate: leg `<sdk>` `cancelled`, UNMEASURED; exit 2 | S7a |
| **milestone, inventory**: a `covered` row and no O | `covered` before the gated milestone | S0 |
| **milestone, inventory**: Python's `leg` pending | none (the tier-1 rule is not on the tree yet). The same fixture at the **gated** milestone: tier-1 SDK `python` leg not required | S0 |
| **milestone, gated**: a selected leg whose E is empty | empty expected set for `<sdk>` | S1b-2 |
| **entry points, leg side**: a gated-milestone tree with one `covered` row and **no** O, given to the tree entry the leg's test calls | none: the tree entry does not read O, so no "no passing credit" violation appears in a leg. The same tree at the **inventory** milestone: `covered` before the gated milestone | S1b-2 |
| **entry points, aggregate side**: the aggregate command run with no `-results` | exit 2, UNMEASURED: `-results` not given; never exit 0 | S7a |
| **entry points, aggregate side**: a tree with two `covered` rows and an O in which both pass | none, and the output line `checked 2 of 2 covered (identity, SDK) pairs against O`; a run that checked fewer prints fewer, and the self-test asserts the line's text, so the O rows cannot be skipped silently | S7a |
| **a working binding removed, its case file kept**: a gated-milestone tree in which every identity is `listed` (Go's six are `permanent:`), and Go's `expected_unsupported` is emptied by the fixture for its `ApplyUnsupported` call only (that path does not run `CheckTree`); the Go guest has no `version` arm, while `cases/durable-version.json` and its tuples are present and every one reports `unsupported` | leg: unexpected unsupported: `go` has no binding for `core:cleat_version` (op, step and case named); aggregate: the same from O, exit 1. The same tree with `core:cleat_version` in `expected_unsupported` as `pending: … #1` and `listed` as `pending: … #1`: none | S1b-2 (leg); S7a (aggregate) |
| **a stale expected gap**: Go's `expected_unsupported` declares `core:cleat_version`, and its tuples pass | stale: `go` binds `core:cleat_version`; delete the entry | S1b-2 |
| an `expected_unsupported` entry whose identity is `listed` with a different issue number, and the same entry for an identity that is `covered` | expected gap does not match the inventory: `core:cleat_version` (go), issues `#1` and `#2`; and: expected gap for a covered identity | S0 |
| **one core-only row, two ABIs**: `cleat_json_parse` `required`, its case file present and every op its cases use in a row with a `core` identity only, `ExpectedSet` run for `go` and for `python` | none: go's E holds the file's tuples, python's holds none and reports nothing. The same tree with the file deleted: go: required call `cleat_json_parse` contributes no tuple to E; python: no such violation (only the guard's missing-file row), in the leg and in the aggregate alike | S1b-2 (leg); S7a (aggregate) |
| **a helper loses its target while another case of the same required call still runs** (the control for section 3.3's applicability rule): `durable-version` `required`, both ABIs; case `version/value` credits `S.value` with ops `version` and `service`, and passes on both; case `version/replay-helper` credits `R.recorded`, and its step `1` (a helper, not the step under test) uses a fixture op `x` whose fixture row has a `wit` identity only | guard: case `version/replay-helper` step `1` op `x` has no target on `core`, and the case declares no `only_abi`. With `"only_abi": {"abis": ["component"], …}` added: guard: `R.recorded` of `durable-version` has no credit in a case that applies on `core`; leg (go): required outcome `R.recorded` of `durable-version` contributes no tuple to E on `core`, while `version/value` passes; aggregate: the same from its own E, exit 1. **No form of the edit leaves both checks green** | S1b-1 (guard); S1b-2 (leg); S7a (aggregate) |
| the same, with the helper given a target by adding `"core": "x_helper"` to its fixture row | identity `core:x_helper` is not in the universe (the only way to give a helper a target is the universe check, section 3.8) | S1b-1 |
| `"only_abi": {"abis": ["core"], …}` on a case whose every op has both targets | `only_abi` not borne out by the call table: every op of the case has a `component` target | S1b-1 |
| **S1-S5, one broken split each** (`guard/splits_test.go`): a split whose ops the call table already bears out; a sibling that does not name it back, is absent, or overlaps its ABIs; halves that run different probes; halves that want the same answer; halves that credit different outcomes | each rule's own text, and for the rejected ones also "required outcome L.payload.over has no credit in a case that applies on core", so a rejected half is shown to earn no credit | cleat#5166 |
| the real fetch file, unedited | clean, and each half is in E of the ABI it names and not the other's | cleat#5166 |
| **P-agg**: `checkCovered` over a covered identity whose file carries a split | each SDK's missing-tuple report names its own half and not the other's | cleat#5166 |
| **G1-G5, one broken limit each** (`guard/limits_test.go`): an unknown `limit.of`; zero bytes; a limit above its default; a `$fill` with no limit; a limit no `$fill` in what the case sends reads (a fill only in `want.history` or `want.answer` sizes nothing it sends); a one-byte limit with an `at-json` fill (its quotes alone are 2 bytes; an `over-json` fill at one byte is the 2-byte empty JSON string `""` and is accepted); a `$fill` naming no size; an `over` credit whose fill is the `at` size; an `at` credit with no fill in `want.history` (it would assert only that the call was accepted); a response credit whose fill is in the step and not in the block its op is answered from (`guard/limits.go` responseSource: `host.service`, `host.plugin`, `host.fetch` or `host.schedules`), and an op with no known answer source | each rule's own text | cleat#5164 |
| `limit` or `only_abi.split` with an unknown key inside | `unknown field` (the strict decoder) | cleat#5164 |
| **U1, U2, U4, one broken `effects_unordered` each** (`guard/unordered_test.go`): a key that is not in the block's `effects` (under `want` and under `replay`); a one-entry list; a repeated key. **U3**: the list on `durable-await-any-child`, whose reads are sequential | each rule's own text, asserted on the message and not the status; the real two-child cases are the known-negative | cleat#5187 |
| `effects_unordered` misspelled under `want` or `replay` | `unknown field` (the strict decoder) | cleat#5187 |
| the runner's `checkEffectsWith` (`runner/extension_test.go`, `TestCheckEffectsUnordered`): `[b,a]` against `[a,b]` unordered and ordered; `[a,a]` against `[a,b]` unordered; a missing and an extra read; a sibling key in the same block keeps its order | no departure only for the unordered `[b,a]`; every other row departs | cleat#5187 |
| the runner: a `limit` restored after a normal return, a panic and an unknown `of`; `$fill` sizes at, over and the `-json` forms; a `$fill` in args, the replay variant, `host.service`, `host.plugin`, `host.fetch`, `host.schedules`, `wake`, `want.history` and `want.answer`; the real durable-call at and over cases run on the engine and leave both ceilings at their defaults | `runner/limit_test.go` | cleat#5164 |
| an op named in two rows' `ops` (`service` in `durable-call` and in `durable-send`) | op `service` is in two rows | S1b-1 |
| **handles**: a `d0` case for `durable-poll-child` whose X takes `{"$from": "0"}` | `$from` in a case whose credits derive scaffold mode `d0`; use a host seed | S1b-1 |
| a `D3.answers` case for `durable-poll-child` seeding `child:c1` as `running` | `D3.answers` on handle `c1` seeded non-terminal: an unknown run id reads `running` too (`engine/children.go:450`) | S1b-1 |
| a `g1`/`g2` case for `durable-await-promise` seeding `promise:p1` as `pending`, whose `wake` resolves `promise:p2` | `D1.*` on handle `p1`, which the `wake` block does not settle | S1b-1 |
| a `U.wait` case whose X takes `{"$unknown": "x"}` | `$unknown` in a case crediting `U.wait` | S1b-1 |
| a `durable-poll-update` case crediting `D0.refused` whose `host` selects no update store | slot `D0.refused` of `durable-poll-update` needs `when: {store: update}`; the case has none | S1b-1 |
| **the fake stores answer an unknown id as Postgres does**: the fake child store asked for an unseeded run id, the fake promise store for an unseeded promise id | empty outcome with no error (`engine/store_children.go:235-236`), and `pending` (`engine/store_promises.go:159-160`); a fake that answers "not found" fails here by name | S1b-2 |
| a seed the runner cannot read back in its declared state (a fake that drops the write) | tuple UNMEASURED: seed `c1` read back `running`, declared `completed`; never a pass | S1b-2 |
| a `$from` whose producing step's outcome is `raised` | tuple UNMEASURED: `$from 0` is not ok | S1b-2 |
| **composite-only**: Go op `side_effect_recorded` declared with `method: SideEffectRecorded` and no `composite-only` | `method SideEffectRecorded (go, op side_effect_recorded) is not in the surface`; it is in `COMPOSITE_ONLY_ADAPTER_FIELDS`: declare `composite-only` and the composite method the arm calls. The same op with `method: SideEffect`, `composite-only: SideEffectRecorded` and a reason: none | S1b-2 |
| the same op with `composite-only: SideEffectRecordd`; and a Python op declaring `composite-only: SideEffectRecorded` | `SideEffectRecordd` is not in `COMPOSITE_ONLY_ADAPTER_FIELDS`; and: `composite-only` applies only to an SDK whose surface subtracts that set (`go`) | S1b-2 |
| **a flag with no source**: a `d0` tuple whose template is `1 X refused stop` on an identity whose `flag_sources` lack `stop`, observed `1 X refused` and every other token equal | tuple UNMEASURED: `stop` has no source on `wit:<name>` at step `1`; neither a pass nor a token mismatch; and the leg **fails** on it as an `unmeasured` tuple (section 7.4 step 3), so it is red, not excluded | S1b-2 |
| **a marker with no source**: a `D3.answers` `d0` tuple against a fixture `flag_sources` in which `wit:durable-call` lacks `stop`, observed `…`, `open 2`, `2 service refused`, `drain host`, `…`, `end suspended`; and the same observed `…`, `2 service refused`, `close 2`, `return`, `end completed` | UNMEASURED: `stop` has no source on `wit:durable-call` at step `2`; and, for the second: `close 2` where the template has `drain host`, a **failure**, not UNMEASURED, because running past the refusal is shown by structural tokens the missing flag does not touch | S1b-2 |
| **a stop where `flag_sources` says none**: a component trace whose `case out.suspended` hook fired for `wit:durable-poll-update` while the fixture `flag_sources` classes it "no source" | `flag_sources` says no `stop` source for `wit:durable-poll-update`, and the hook recorded one at `seq` `<n>` | S1b-2 |
| **two ops, one target, one trace** (the label control): a `fresh` script `0 call`, `1 service`, both brackets holding `core:cleat_call`, expected `open 0`, `0 call`, `close 0`, `open 1`, `1 service`, `close 1`, `return`, `end completed` | none: each dispatch takes its own step's declared op. The self-test asserts both tokens literally, so a labeller that looked the identity up among the case's ops (`1 call` at step `1`, or `0 service` at step `0`) fails it | S1b-2 |
| the same script with step `1`'s brackets holding `core:cleat_send` | `1 !core:cleat_send` where the sequence has `1 service` | S1b-2 |
| **a secondary dispatch, one case on both ABIs**: op `x` with the in-step pattern `(target code=9 (@durable-poll-update)*)* target`, and the one expected sequence `p x code=9`, `p x/@durable-poll-update`, `p x#2`. On a component leg the brackets hold `wit:x` (code 9), `wit:durable-poll-update`, `wit:x`; on a core leg `core:cleat_x` (code 9), `core:cleat_poll_update`, `core:cleat_x` | none on either leg: the role resolves through `durable-poll-update`'s row to `wit:durable-poll-update` and `core:cleat_poll_update`, tokens `p x code=9`, `p x/wit:durable-poll-update` (component) or `p x/core:cleat_poll_update` (core), `p x#2` | S1b-2 |
| the same case with the middle dispatch `wit:durable-poll-signal` (component) or `core:cleat_poll_signal` (core) | component leg: `p x !wit:durable-poll-signal` where the resolved sequence has `p x/wit:durable-poll-update`; core leg: `p x !core:cleat_poll_signal` where it has `p x/core:cleat_poll_update` (the identity is in no pattern element, so rule 2's last bullet gives the `!` token); a case or pattern written with a raw identity, `p x/wit:durable-poll-update`, is a guard error on both legs before any run, naming the raw identity (not a role); a pattern naming `@durable-poll-update` on an ABI whose row has no identity is a guard error naming the role and the ABI | S1b-2 |
| **a packed stop**: a component fixture whose `returns_word: true` callback returns the word with `callSuspendSentinel` set through `setResultU64`, and a guest that stops; and the same with the word clear | `stop` on its dispatch, the tuple passes and is not UNMEASURED; the identity is classed "has source" by the classifier and the layout derivation. The control with the identity's `returns_word` set `false`: its `stop` is classed "no source" and the tuple is UNMEASURED, naming the flag. **A plain u64 with bit 31 set** on a `returns_word: false` identity (a `durable-now`-shaped value): no `stop` is recorded, the value is passed to the guest unchanged, and no tuple is UNMEASURED by it. **A packed sleep word with duration `2^31` ms** (bit 31 set as ordinary duration data) returned by `durable-sleep` through `setResultU64`: classed no generic stop source (`returns_word: false`), no `stop` is recorded, and the call's suspension is observed through its status byte and the `suspends` observation; a stop-bit-layout row flipped to `false` fails the agreement check naming the identity and both answers | S1b-2 |
| **a wrong list member**: an `h`-mode case whose `durable-await-all-children` X takes `[{"$handle":"c1"},{"$handle":"c2"}]`, both children seeded `running`, and a binding that forwards `[c1, c1]`, or `[c1]`, or `[c2, c1]` | `handle_in` of the dispatch at `1.1` is `[c1, c1]` where `[c1, c2]` was expected, at index 1 (and length 1 where 2, and the reordered pair, each its own run); `D2.continue` is not earned, naming `handle_in`; the correct forwarder passes | S4 |
| **a wrong handle**: a `h`-mode case whose handle-taking `D2.continue` X is handed an id seeded nowhere, the run otherwise as `h` expects | `handle_in` of the dispatch at `1.1` is the unseeded id where the case's seeded id was expected; `D2.continue` is not earned, naming `handle_in`. A binding that forwards the seeded id passes | S4 |
| **the two-child wake and wrong member**: an `await-all-children` case with `[{"$handle":"c1"},{"$handle":"c2"}]`, both seeded `running`, whose wake settles both; an `await-any-child` case with the same inputs whose wake settles `c1`; and a wrong-member control whose binding forwards `[c2, c1]` under a companion wake | all-children answers with both outcomes in input order after both seeds settle; any-child answers with `c1`'s outcome after `c1` settles; the wrong-member case loses the companion credit at `handle_in` index 0 even though `c2` is a seeded child, proving the comparison itself rather than rejection of an unknown id; a forwarder of the exact ordered list passes | S4 |
| **a declared gap in a helper**: Go's `expected_unsupported` holds `core:cleat_json_parse`; case `version/replay-helper` credits `R.recorded` at step `0` (`version`) and uses `json_parse` at step `1`; the Go guest reports step `1` `unsupported` and step `0` `ok` | leg (go): helper op `json_parse` is declared unsupported on `go` (`core:cleat_json_parse`) and is used by case `version/replay-helper` step `1`, which no credit names; the tuple is `fail`, not `unsupported`; aggregate: the same from O's recorded outcome kinds, exit 1. The same tuple with only step `0` reporting `unsupported` and `core:cleat_version` declared: none, status `unsupported` | S1b-2 (leg); S7a (aggregate) |
| **the keyed promise fake**: `p1` and `p2` seeded `pending` under workflow `w`, then `ResolvePromise(p1, "1")` | `GetPromise(w, p1)` reads `resolved` `1`; `GetPromise(w, p2)`, `GetPromise(w, <unseeded>)` and `GetPromise(other, p1)` read `pending`; `ResolvePromise(<unseeded>)` returns `ErrPromiseNotFound`; `ResolvePromise(p1, "2")` returns `ErrPromiseAlreadySettled`. A fake with the reference fake's shape (one status for every id) fails here, naming `p2` | S1b-2 |
| **the keyed child fake**: `c1` seeded `running`, `c2` `completed` with result `"r"` | `GetChildResult(c2)` completed `"r"` and `GetChildCompletedAtMs(c2)` `ok = true`, `S0 - 1000`; `c1` and an unseeded id: not terminal, `ok = false` | S1b-2 |
| **the completion instant is load-bearing**: `durable-poll-child`'s `d0` case with the fake child store's `completed_at` write removed | tuple UNMEASURED: seed `c2`: `GetChildCompletedAtMs` ok=false, want `S0-1000`; and, with the read-back's instant check disabled by the self-test's switch so the run proceeds: `answer@1` observed `{"status":"failed","error":"child is complete but has no completion timestamp…"}` where the case states `{"status":"completed","result":"r"}`. Never a pass in either form | S1b-2 |
| the same case with the seed's instant at `S0 + 3600000` (after the run's start) | tuple UNMEASURED: seed `c2` completes after `S0`; with the instant check disabled: `answer@1` observed `{"status":"running"}` | S1b-2 |
| a child seed carrying a `completed_at` field; and a `poll_child` step on handle `c1` whose `wake` block completes `c1` | `completed_at` is the runner's, not the case's; and: `poll_child` on `c1`, which a `wake` block settles: poll a terminal seed, or await this one | S1b-1 |
| an op-table `method` absent from the script's surface: Go op `call` declared as `DurableCal`; and a TypeScript op table | `method DurableCal (go, op call) is not in the surface scripts/sdk-host-call-coverage.py computes`; for TypeScript the line `n/a: not measured by scripts/sdk-host-call-coverage.py`, by name | S1b-2 |
| a `replay` that emits a log line without the bracket prefix, in a case whose `replay` block names no `log` access | boundary `log` has 1 access the case did not name | S1b-2 |
| the mode table (section 3.3) | one row per outcome-ID prefix pinning its modes, its trace source and its required block, so an edit to the table fails here first | S0 |
| each scaffold template (section 3.6) | the template's tokens and its effects column, pinned literally, and the guard's trace checks (section 3.3, the bracket rule per body included) passing on each generated template; the `g1`+`g2` effects equal `[body, newer_before, newer_after, older]` | S1b-2 (`d0`); S4 (`d0reg`, `g1`, `g2`, `h`) |
| a `listed` entry with no reason | listed without reason | S0 |
| an identity that exists only in the inventory | not in the universe | S0 |
| a `permanent:` reason on an identity no allowlist records (Go's `core:cleat_version`) | `permanent is not a recorded departure for this SDK` | S1b-1 (amended by cleat#5125) |
| an allowlisted `permanent:` whose cite line does not carry the export name (Go's `core:cleat_uuid`, cited at `wasm/hostfunctions_completeness_test.go:1`), and one whose cite path is untracked | `permanent cite … does not carry cleat_uuid`; `permanent cite … is untracked` | S1b-1 (amended by cleat#5125) |
| a `permanent:` reason under 16 characters | `permanent reason is under 16 characters` | S1b-1 (amended by cleat#5125) |
| a `permanent:` listing with a `pending:` expected value, the reverse, and two permanent halves whose texts differ | `expected gap does not match the inventory`, naming the identity and which half disagrees | S1b-1 (amended by cleat#5125) |
| a `permanent:` expected value whose tuples pass | `stale: go binds <identity>` | S1b-1 (amended by cleat#5125) |
| a K5 identity (`core:cleat_poll_work`) `listed` and declared with the same substantive `permanent:` text and no allowlist entry | none: the K5 half of the rule, which needs no cite | S1b-1 (amended by cleat#5125) |
| an allowlist entry its SDK's inventory does not carry; one naming an identity not in the universe; one naming a component identity | `permanentFor records a departure the inventory does not list permanently`; `permanentFor names an identity not in the universe`; `permanentFor requires a core identity` | S1b-1 (amended by cleat#5125) |

**Assert on the text, not the status**: a self-test that checks only "fails" is satisfied by a guard that fails for another reason.

### 6.3 Where "covered" is allowed to come from

**No row starts `covered`.** The S0 inventory lists every (identity, SDK) as `listed pending`, and a row moves to `covered` only in a PR at
the gated milestone whose leg passes all its required IDs (section 6.4). C#'s existing entries are not credited until S6 moves them into the
table.

### 6.4 When each check applies: two milestones, derived from the tree

The suite is built incrementally, and a check that needs results cannot hold before results exist. So the checks are split by **milestone**,
and the milestone is **derived**, not declared:

- **inventory**: the workflow `.github/workflows/hostcalls.yml` is not tracked;
- **gated**: it is tracked. The guard asks `git ls-files --error-unmatch .github/workflows/hostcalls.yml`. If `git` cannot answer (no
  repository, no binary), the guard fails naming that, rather than falling back to either milestone.

S7a's PR adds the workflow, so the milestone flips in the same PR that makes the legs run on CI, and it cannot be flipped back while the
workflow exists. No field in a data file can switch a check off.

| Check | inventory milestone (S0 to S7a) | gated milestone (S7a on) |
|---|---|---|
| surface accounting (universe against inventory, both directions) | on the tree | on the tree |
| inventory form (reasons, prefixes, issue numbers, `permanent:` for K5 and per-SDK allowlists, `failure_gaps`, ambient reasons) | on the tree | on the tree |
| call-table checks (every identity in one row, every op in one row, `step` and `d_slot` against the tree, every spec claimed, **a case file exists if and only if its row is `required`**) | from S1b-1, which writes the table and the checks together; at S0 neither exists | on the tree |
| case-file checks (floors, `codes` and `produced_at`, V, credits, per-mode traces, blocks; from S1b-1, case applicability, the per-ABI floor, handles and `when`) | on every case file present. A file is present only when its row is `required`, so it is whole: none at S0 or S1b-1, K3's from S1b-2 | on every case file, which is every `required` row's |
| a row that is not `required` for a call with a `covered` identity | cannot occur: no row is `covered` | on the tree |
| `covered` needs a credit in O under its layer's evidence rule | **any** `covered` row fails, on the tree: there is no O | **aggregate entry only**, against O (section 6.5); the leg's tree entry does not run it |
| a tier-1 SDK's `leg` is `required` | fixtures only; on the tree every leg is `pending` | on the tree |
| an empty expected set fails; a `required` row with no tuple in E for one of its required outcome IDs on the SDK's ABI fails | whenever a leg is selected (`CLEAT_HOSTCALLS_SDK` set), from S1b-2 when the runner exists; no leg is selected at S0 or S1b-1, so fixtures only | the same, and the aggregate recomputes both |
| known-failure matching and the tier-1 ledger rule | from S1b-2, for any leg that runs | the same |
| `expected_unsupported` against the inventory (form, universe, same issue as a `listed pending` entry, or a `permanent:` record the SDK's allowlist carries) | on the tree, from S0 | on the tree |
| an undeclared `unsupported` tuple, and a stale `expected_unsupported` entry (section 3.4) | whenever a leg is selected, from S1b-2 | the same, and the aggregate re-applies both over O |
| aggregate reconciliation and job conclusions | does not exist | on CI |
| every self-test fixture of section 6.2 | always, for every check written so far, **including** the gated-milestone rows run at the gated milestone on fixtures | always |

So S0 passes on the real tree with every row `listed pending`, every leg `pending` and no guest, because the two checks that would refuse
that are gated-milestone checks. Both are still exercised from S0, on fixtures, at both milestones.

**What the tree holds at the end of each slice**, so that each slice's "the guard passes on the tree" can be checked against a stated
state rather than inferred. Every column is a property the guard reads; none is a switch.

| After | Call table (section 3.8) | Case files on the tree | `unclaimed_specs` | Inventory | Milestone |
|---|---|---|---|---|---|
| S0 | none | none | n/a (the check is written in S1b-1) | every (identity, SDK) `listed pending`; every `leg` pending | inventory |
| S1a | none | none | n/a | unchanged | inventory |
| S1b-1 | every call; every K1-K4 row's `ops`, `step` and `d_slot` read from the tree; K1-K4 `pending … #4193`, K5 `permanent:` | none | `{}` (every spec is a call's, read at `199f0636`, section 3.2) | Go's `expected_unsupported` declared, the six identities of section 3.4, each `listed` with a `permanent:` record under Go's `permanentFor` (amended by cleat#5125); otherwise unchanged | inventory |
| S1b-2 | K3 rows `required` | K3's, each whole (17 files: 14 WIT, 3 core-only) | `{}` | unchanged | inventory |
| S2 | unchanged | unchanged | `{}` | Python's `expected_unsupported` declared; otherwise unchanged | inventory |
| S7a | unchanged | unchanged | `{}` | Go and Python `leg: required`; every row still `listed` — `pending:`, or Go's six permanent records | **gated** |
| S3 | K1 rows `required` | + K1's 20 | `{}` | K1 and K3 rows `covered` for Go and Python, except identities each SDK declares unsupported (`listed`: `pending:` or a permanent record, section 3.4) | gated |
| S4 | K2, K4 rows `required` | + K2's 8 and K4's 10 | `{}` | K2 and K4 rows `covered` for Go and Python, except identities each SDK declares unsupported (`listed`: `pending:` or a permanent record, section 3.4) and Python's three await identities `wit:durable-await-child`, `-all-children` and `-any-child` (section 7.5) | gated |

Two things follow from the table. **At S1b-1 the spec-claimed check passes on the real tree**, because it reads the call table, which names a
spec for every call that has one, and not the case files, which name only K3's. And **at S7a a deleted K3 case file fails**, although every
identity is still `listed` (Go's six `permanent:`; none is `covered`), because the call table still says `required` (section 3.8 and the deletion fixture in section 6.2).

### 6.5 Where each row runs: two entry points

The guard's logic is a library, `tests/hostcalls/guard`, with two functions and no environment reads of its own:

    guard.CheckTree(tree Tree) []Violation                // every row of section 6.1 not marked "aggregate"
    guard.CheckResults(tree Tree, o Results) []Violation  // the rows marked "aggregate"; requires a non-nil O

| Entry point | Who runs it | What it calls | Selected by |
|---|---|---|---|
| `TestEveryHostCallIsCoveredOrListed` in `tests/hostcalls/` | every leg (`go test ./tests/hostcalls/...`), every local run, and the generic test jobs | `CheckTree` only | being in the package; it has no O and never asks for one |
| `tests/hostcalls/cmd/hostcalls-aggregate` (a `main`) | the aggregate job only (section 7.4 step 5), as `go run ./tests/hostcalls/cmd/hostcalls-aggregate -results <dir> -jobs <file>` | the reconciliation of section 7.4, then `CheckTree`, then `CheckResults` | its own invocation with an explicit `-results`; not `-run`, which section 7.1 treats as a partial run |

So at the gated milestone a leg with `covered` rows passes its guard test without O, which is correct, because it has none, and the rows
that need O run where O exists. Two properties keep that split from going quiet, and the self-test pins both (section 6.2, the three
"entry points" fixtures):

- **an aggregate row cannot run in a leg**: the leg-side fixture gives `CheckTree` a gated tree with a `covered` row and no O, and asserts
  no O violation appears;
- **an aggregate row cannot be skipped in the aggregate**: the command with no `-results` exits 2 (UNMEASURED), never 0; and it prints
  `checked <n> of <m> covered (identity, SDK) pairs against O`, where `m` is counted from the inventory independently of the loop that
  checks them, so a loop that returned early prints `n < m` and fails.

### 6.6 Beside `scripts/sdk-host-call-coverage.py`: two questions, one place they meet

The tree already has a per-SDK coverage guard, `scripts/sdk-host-call-coverage.py`, with a baseline
(`scripts/sdk-host-call-coverage-baseline.json`) that CI checks in both directions (`.github/workflows/ci.yml:700-706` and `.github/workflows/ci.yml:743`).
`inventory.json` does not replace it, is not derived from it, and is not derived into it, because the two count different things:

| | `scripts/sdk-host-call-coverage.py` | `tests/hostcalls/inventory.json` |
|---|---|---|
| unit | an SDK's **public method** (Go `HostCallsOptions` fields from `wasm/adapter_metadata.go`, `scripts/sdk-host-call-coverage.py:50`; Python's `HostCalls` methods; Rust and Java public methods) | a **host-call identity**, `wit:<function>` or `core:<export>` (section 6.1) |
| SDKs | Go, Python, Rust, Java (`SDKS`, `scripts/sdk-host-call-coverage.py:108`) | all six |
| question | does some fixture compile a call to the method (`covered`), and does a test CI runs build and run that fixture (`executed`) | does the shared case table pass every required outcome through the identity, per SDK |

The units do not map one to one. A method can reach several identities, an identity can be reached by several methods, and the script
deliberately drops adapter fields a workflow never calls directly: `COMPOSITE_ONLY_ADAPTER_FIELDS` (`scripts/sdk-host-call-coverage.py:47`)
is `{"SideEffectRecorded", "WaitForEventResumable"}`, and `go_surface()` subtracts both (`scripts/sdk-host-call-coverage.py:52`), as it will anything added to that set
later. Yet `core:cleat_side_effect_recorded` (K3) and `core:cleat_wait_for_event_resumable` (K2) are identities this suite must account
for (section 3.2). So neither file's numbers can be computed from
the other's, and copying a number across would be a census of a different population.

**Which is authoritative, at every milestone:** the script, for "every public method of the four SDKs it measures is compiled, and
executed, by some fixture"; `inventory.json`, for "every host-call identity is conformance-tested, or listed with a reason, per SDK". S8's
promotion predicate reads the inventory and the results only. **S8 keeps the script**, and no slice retires it: it is the only check on
the public method surface, which this suite does not enumerate, and retiring it would need a method-to-identity map that no slice writes.

**Where they meet is the script guest, and that is checked.** Each guest arm calls one public method (section 5.2), and the runner's op
table declares, per SDK and op, the `method` that arm calls. Two checks keep the two accounts from drifting where they touch:

- **every declared `method` is in the method surface the script computes for that SDK, and an op reached only through an excluded field
  says so.** An op whose target the SDK reaches only through an adapter field the script deliberately excludes declares
  `"composite-only": "<field>"` with a reason, and its `method` is the composite public method the arm calls: on Go,
  `side_effect_recorded` declares `composite-only: SideEffectRecorded` with `method: SideEffect` (the lookup `HostCallsImpl.SideEffect` makes
  first, `scripts/sdk-host-call-coverage.py:45`), written in S1b-2, and `wait_for_event_resumable` declares
  `composite-only: WaitForEventResumable` with `method: WaitForEvent` (`:46`), written in S4 (cleat#5183; Python's row is `wait_for_event_ms`, a public method that dispatches the resumable import outside an update handler, with no composite declaration). The field is unexported on `HostCallsImpl`
  (`cleat/runtime.go:930`, `cleat/runtime.go:982`), so no arm could call it by name. The op's in-step pattern (section 5.4) declares the dispatches the
  composite makes. The guard checks the field against `COMPOSITE_ONLY_ADAPTER_FIELDS` **by import**, as it imports `<sdk>_surface()`, so a
  field the script stops excluding, or one added to the set later, is a named violation rather than a stale copy, and it rejects the
  declaration for an SDK whose surface function does not subtract that set (today every SDK but Go). The `method` must still be in the
  surface. The guard imports the script's `<sdk>_surface()`
  functions rather than copying their regexes (a tree row of section 6.1, for Go, Python, Rust and Java; for TypeScript and C#, which the
  script does not measure, the row reports `n/a: not measured by scripts/sdk-host-call-coverage.py`, by name, not silently). A method the
  guest calls that the script's surface lacks means one of the two extractions is stale, which is the drift the script's own history
  records (generic methods, `scripts/sdk-host-call-coverage.py:74-80`);
- **the guest source is a fixture the script counts.** Each guest's handle is named `h`, so the script's call patterns (`SDKS`, `scripts/sdk-host-call-coverage.py:108`)
  match its arms; the Go arms call the adapter field names themselves (section 5.2). The script's fixture globs do not reach
  `tests/hostcalls/` today (Go's are `scripts/sdk-host-call-coverage.py:112`), so the slice that adds a guest to `EXECUTED` also adds its
  path to that SDK's globs, or the `covered` column would not see it. From the slice that first runs a guest on CI (S7a for Go and Python, S5 for Rust and Java), that slice adds the guest's
  path to the script's `EXECUTED` declaration (`scripts/sdk-host-call-coverage.py:468`) with `TestHostCallConformance` as its test, and updates the baseline with
  `--update-executed` in the same PR, so the `executed` column and this suite's results describe the same runs.

## 7. CI: every tier-1 and tier-2 SDK, failures by name

### 7.1 Placement and selection

One Go package, `tests/hostcalls/`, `//go:build cgo` (without cgo `NewWasmtimeBackend` is a stub that errors). One subtest tree per SDK:

    TestHostCallConformance/<sdk>/<call>/<case-id>/<mode>     e.g. .../python/durable-await-signals/zero-timeout-does-not-wait/replay

A leg selects its SDK with `CLEAT_HOSTCALLS_SDK=<sdk>`, not with `-run`. `-run` is still honoured, but a narrowed run is reported
incomplete (section 7.4).

### 7.2 Jobs

All six legs are jobs of **one** workflow, with the aggregate in the same workflow, because `needs:` cannot reach a job in another
workflow. The TypeScript and C# legs reuse the toolchain setup of `typescript-tier2.yml` and `csharp-tier2.yml`, but they run in the new
workflow, and those workflows keep their own suites. The workflow has no `paths:` filter: a required context that never reports leaves a PR
blocked. S7a writes it; this document adds no workflow file. Its triggers, concurrency and body-edit behaviour are fixed below, after the
table, because each is a rule the tree already enforces.

| SDK | tier (`tiers.yaml`) | Leg | Gate |
|---|---|---|---|
| Go | tier 1 (`tier1.languages`) | `hostcalls (go)` | blocking; a skip is a failure; a known failure only as a recorded departure (section 7.5) |
| Python | tier 1 (`tier1.languages`) | `hostcalls (python)`, `CLEAT_REQUIRE_TOOLCHAINS=python` (as `chaos.yml:331`) | same |
| Rust | tier 2 (`sdk-rust`) | `hostcalls (rust)` | blocking, but every failing tuple may be listed in `known-failures.json`, so a **new** failure blocks and a known one does not |
| Java | tier 2 (`sdk-java`) | `hostcalls (java)` | same |
| TypeScript | tier 1 (`tier1.languages`, since cleat#4185; it was the `sdk-typescript` tier-2 component when this table was written) | `hostcalls (typescript)`, setup as `typescript-tier2.yml` | as Go: a known failure only as a recorded departure (section 7.5); `tests/hostcalls/known-failures.json` holds none for it |
| C# | tier 2 (`sdk-csharp`) | `hostcalls (csharp)`, setup as `csharp-tier2.yml` (`CLEAT_REQUIRE_TOOLCHAINS=csharp`, `:73`) | same |

Each leg is `go test -count=1 -json ./tests/hostcalls/...` (the runner and the guard library; the
aggregate command has no tests, and nothing a leg runs reads O, section 6.5) with `CLEAT_HOSTCALLS_SDK` and the toolchain **declared** in
`CLEAT_REQUIRE_TOOLCHAINS`, the convention each suite's own helper reads (`tests/csharp/csharp_build_test.go`), so a missing toolchain is a
failure on CI and a skip on a laptop. **Skip-ledger rule (CLAUDE.md rule 1):** in a leg with the toolchain declared nothing skips, and a
known failure is reported as a pass with a log line rather than a skip (section 7.5), so a leg needs no ledger line. Any other job that
selects `./tests/hostcalls/` without declaring a toolchain (a generic `go test ./tests/...` matrix leg) skips every SDK subtree it cannot
build. S7a must either exclude the package from that job or add a `scripts/skip-ledger.d/` fragment for each skipping test name and job key.
S7a finds those jobs with `scripts/check-workflow-guards.py`.

**Triggers, concurrency and body edits.** `tier2-gate.yml` is the model, because it already has the shape this workflow needs: worker
jobs, an aggregator with `if: always()`, and an edit gate.

- **`on:`** copies `tier2-gate.yml:57-92`: `push` to `main`; `pull_request` with `branches: [main, develop, "release/**"]` and
  `types: [opened, synchronize, reopened, edited]`; and `merge_group`. `edited` is required by the first rule of
  `scripts/check-workflow-pr-triggers.sh` for any workflow that filters `pull_request` by branch, because a retarget fires only `edited`.
  `merge_group` is required because the merge queue tests a required check on a queue ref that fires no `pull_request`, and a required
  context that never starts there stops every merge (the comment at `tier2-gate.yml:84-91`).
- **`concurrency:`** is the one-line group at `tier2-gate.yml:141-142`: per SHA for a push, per ref for a pull request, and per run for an
  `edited` whose base did not change, with `cancel-in-progress` for pull requests only. That satisfies the second rule of
  `scripts/check-workflow-pr-triggers.sh` (a body edit must not cancel the run it follows) and `scripts/check-workflow-concurrency.sh`.
- **`edit-gate`**, copied from `tier2-gate.yml:175-218` with `--workflow hostcalls.yml`, runs only for an `edited` whose base did not
  change. On every other event it is skipped, its output is empty, and every job below runs. **What the helper guarantees today is
  narrower than "every job succeeded", and this workflow needs the stronger form.** `verdict()` in `scripts/pr-edit-already-green.py`
  skips when every job that **has** a non-skipped conclusion on this head concluded `success`; the set of jobs the workflow defines is
  "used only for reporting" (`scripts/pr-edit-already-green.py:58-59`), and a job that never ran adds a note and still returns `skip=true` (`scripts/pr-edit-already-green.py:104-106`). So a head on
  which the aggregate, or a required leg, never reported (a job added after the last run, a run cancelled before that job was queued)
  would be skipped as green. **S7a therefore adds a `--require <job name>` option** (repeatable) to the helper: for each name given,
  `verdict()` returns `skip=false`, naming the job, unless that job has a latest non-skipped conclusion and it is `success`. Without the
  option the helper behaves as today, so `tier2-gate.yml`'s use of it is unchanged. The `hostcalls.yml` gate passes `--require` for the
  aggregate and for each `hostcalls (<sdk>)` leg whose SDK's `leg` is `required` in `tests/hostcalls/inventory.json`, read in the gate
  step, so a leg made required later is required by the gate in the same PR without a second list to keep equal. **Its control** is a
  case in the helper's `--self-test`, which is pure (`verdict()` takes the runs as data): every job that ran concluded `success`, and
  `hostcalls (python)` is absent from every run; without `--require` it says `skip=true` (today's behaviour, pinned so the difference is
  visible); with `--require 'hostcalls (python)'` it says `skip=false` naming `hostcalls (python)`. A second case has the required job's
  only conclusion `skipped`, which must also say `skip=false`. A gate that cannot read the API says `skip=false`, as today.
- **Each leg, as it is added** (Go and Python in S7a, the other four in S5 and S6), has `needs: [edit-gate]` and `if: ${{ !cancelled() && needs.edit-gate.outputs.skip != 'true' }}`. A body edit on
  an already-green head therefore skips them at job level. A body edit on a head that is not green, or whose gate could not look, runs
  them in full, so an edit cannot turn a red leg into a green skip.
- **The aggregate** has `needs: [edit-gate, <every leg>]` and `if: ${{ always() }}`, and it never skips. Its first step,
  "Nothing to do -- this head already passed", runs only when `skip == 'true'`; every other step carries
  `if: needs.edit-gate.outputs.skip != 'true'`. So on a body edit to a green head it reports **`success`, not `skipped`**, as the `tier2`
  job does (`tier2-gate.yml:438-461`). That is the rule cleat#3958 measured: a required context may report `success` on a body edit, but a
  `skipped` one beside its earlier `success` leaves the PR un-mergeable. In that case it does not read the legs' conclusions, which are
  `skipped` by design; that is safe only because the gate said `skip` after reading that the aggregate and every required leg, each by
  name (`--require`), already concluded `success` on this head.
- **Only the aggregate is to be a required context.** It fails unless every leg whose `leg` is `required` concluded `success` (section
  7.4 step 5.1), so requiring the Go and Python legs as well would add no protection, and would force each leg to run with guarded steps on
  every body edit instead of skipping. The request in section 8 names the aggregate alone.
- Every job carries `timeout-minutes` (`scripts/check-workflow-job-timeouts.py`); every job that runs `go` prepares the wasmtime archive
  first, the aggregate included (CLAUDE.md rule 8, `scripts/check-workflow-guards.py`); and the aggregate has no `continue-on-error`
  step, which `guard_no_continue_on_error` (`scripts/check-workflow-guards.py:371`) refuses in a required context's job. `permissions:` is
  `contents: read` and `actions: read`, for the edit gate and the jobs API (section 7.4 step 5.1).

### 7.3 Reporting by name

- Each leg saves its `-json` stream and its result file (section 7.4) as artifacts, as `csharp-tier2.yml:107-113` does. The upload step runs
  `if: always()`, so a failing leg still uploads what it saw.
- A failure message carries `sdk`, `call`, `case`, the credit (`outcome`, `step`), `mode`, want, got, the step's dispatches with their
  `abi_code`, the case's `why` and its issue. It never says "mismatch".
- The aggregate job writes a **summary matrix** (rows: identities; columns: SDKs; cell: `pass n/n | FAIL n/n | known n | unsupported |
  UNMEASURED`, plus the markers `D3 (not-refused only)` and `sdk-layer` from sections 3.2 and 5.4) to the job summary. Counts sit
  beside each verdict, because a verdict alone cannot say "did not run".
- A leg whose toolchain or language check cannot be established, or a tuple whose precondition failed (section 3.6), writes `unmeasured`
  with the reason into the result file. `go test`'s exit status cannot carry a third value (any failing package exits 1), so the
  distinction lives in the file, and the aggregate exits **2** for anything unmeasured, **1** for a failure, 0 otherwise.

### 7.4 Completeness: what ran in this invocation, checked twice

`go test -list` cannot answer this: it lists top-level tests and does not enumerate the SDK, case and mode subtests the runner registers at
run time. So the runner answers it itself, in the same process, and the aggregate answers it again without trusting the runner's answer.

1. **Expected set.** Before any subtest, `TestMain` computes E, the set of (SDK, call, case-id, mode) tuples, with one function,
   `ExpectedSet(tree, sdk)`, which the aggregate calls too (step 5.2). With `a` the SDK's ABI from the inventory:
   - a call contributes only if its call-table row is `required` **and** the row has an identity on `a`; so `cleat_start_detached`'s
     file is in Go's E and not in Python's, because its row has no `wit` identity;
   - within its case file, **every** case contributes whose applicability (section 3.3) includes `a`. Applicability is derived from the
     call table and must equal the case's `only_abi` declaration, or its absence; a case whose derivation and declaration disagree is not
     filtered out, it **fails** `ExpectedSet`, by case, step, op and ABI. Within an applicable case, every op of every step, defer-body steps,
     helpers and markers included, has a target on `a` by construction, because applicability is the set of ABIs on which they all do;
     a step whose target cannot be resolved there is therefore an error ("no target for op `x` at step `1` on `core`"), never a reason
     to leave the case out;
   - each contributing case adds one tuple per mode **derived from its credits** through the mode table in section 3.3. A case file cannot
     shorten its own modes, because it does not list them.

   **An empty E fails** whenever a leg is selected (section 6.4). **So does a `required` row with an identity on `a` and no tuple in E (its file
   deleted), or, for any of its required outcome IDs, no tuple in E that carries a credit for it** (a component-only outcome on `core` excepted, section 3.3):
   E is built from the case files, so a deleted file, or a case that stopped applying on `a`, would otherwise shrink E silently, and the
   call table (section 3.8) with the case's own `requires` is the list it is checked against. Checking per outcome and not per call is what
   stops a call's success case from vouching for its replay case (section 3.8). The check is over exactly the rows the first bullet admits,
   so a core-only row is required of Go and of no component SDK, in the leg and in the aggregate alike.
2. **Terminal results.** Each tuple's subtest records exactly one terminal status in a package-level table from its `t.Cleanup`: `pass`,
   `fail`, `known` (failed as `known-failures.json` says, section 7.5), `unsupported`, `unmeasured` (a precondition failed), or `skipped`.
3. **The leg's own check.** After `m.Run`, `TestMain` diffs E against the table by name. A tuple with no terminal status (filtered by
   `-run`, never reached, lost to a panic), a tuple recorded twice, a `skipped` tuple in a CI leg, an `unmeasured` tuple, an `unsupported`
   tuple whose identity is not in the SDK's `expected_unsupported`, an `unsupported` reported at a step no credit names (section 3.4), and an `expected_unsupported` identity with a tuple that did not report
   `unsupported` (stale, section 3.4) each fail the leg, by the tuple's name. It then writes `results-<sdk>.json`, failing or not. The file holds every tuple with its status, each step's
   outcome kind and dispatches, and a header.
4. **Freshness.** The header carries `sdk`, `head_sha` (`git rev-parse HEAD`), `cases_digest` (SHA-256 over the case files, the call
   table, the inventory and known-failures, in sorted path order), the run identity (`GITHUB_RUN_ID` and `GITHUB_RUN_ATTEMPT` on CI; a random nonce printed at start
   locally), and `partial: true` if `-run` was set.
5. **The aggregate**, a job with `needs:` on the legs and **`if: always()`**, so it runs after a leg fails or is cancelled, not only after all
   succeed. In order:
   1. **Each leg's job conclusion.** It reads them from this run attempt's jobs
      (`gh api --paginate repos/<o>/<r>/actions/runs/$GITHUB_RUN_ID/attempts/$GITHUB_RUN_ATTEMPT/jobs`, with `actions: read`) by job name. It
      does not use `needs.<job>.result`, which reports one value for a whole matrix. For every SDK whose `leg` is `required`: `success` is
      required. `failure` fails the aggregate (exit 1), naming the leg. `cancelled`, `skipped`, or no such job, is UNMEASURED (exit 2). **A
      leg that did not conclude `success` contributes no credit, whatever its artifact says.** Its artifact is still parsed so the summary
      can show which tuples failed.
   2. **The expected set, recomputed.** From the checked-out case files, with `ExpectedSet` (step 1) run here, it computes E for each
      required SDK, checks that every `required` call-table row with an identity on that SDK's ABI contributes a tuple for each of its
      required outcome IDs (the same function as the leg's), and checks that its own `cases_digest` equals each header's.
   3. **Each artifact, reconciled tuple by tuple.** It checks the header (`head_sha`, run identity and `cases_digest` equal its own, `partial`
      false, `sdk` once). The artifact's tuple set must **equal** E for that SDK: a missing tuple, an extra tuple or a duplicate is named.
      Every status must be `pass`, `known`, or `unsupported` **for an identity in that SDK's `expected_unsupported`**; an `unsupported`
      for any other identity fails by name, and so do a stale entry and an `unsupported` at a step no credit names, which the aggregate
      re-derives from each step's recorded outcome kind (section 3.4). Every `known` must match an entry in
      `known-failures.json` exactly: the tuple's failed set equals the entry's `departures` (section 7.5). A leg's own
      completeness check (step 3) is not taken on trust: an artifact from a leg whose `TestMain` was edited, or one that died after writing
      a partial file, is caught here.
   4. **Only then** the guard runs, `CheckTree` and then `CheckResults` over O (section 6.5), and the matrix is written. This is the
      only place `CheckResults` runs.

A leg that panicked or timed out writes no result file. The aggregate reports that leg by name, missing, alongside its job conclusion.

### 7.5 The known-failures ledger only shrinks, and an entry names the failure, not just the tuple

An entry that carried only a tuple key and an issue would absorb **any** failure of that tuple: a new regression in the same case and mode (a
dispatch through the wrong export, say) would be logged as the old departure and leave CI green. So an entry names the exact failed
assertions and the exact values observed:

```json
{ "sdk": "rust", "call": "durable-await-promise", "case": "await-promise/defer-scaffold", "mode": "h",
  "issue": 0,
  "departures": [
    { "assertion": "trace",     "observed": ["open 0", "0 defer", "close 0", "…", "end suspended cleat_await_promise"] },
    { "assertion": "suspended", "observed": { "reason_contains": "cleat_await_promise" } }
  ] }
```

(Illustrative: the issue number and the observed values are placeholders, not a recorded departure.)

- **The assertion vocabulary is closed** and lives in the runner: `trace`, `end`, `suspended`, `result`, `outcome@<path>.<field>`,
  `abi_code@<path>`, `answer@<path>`, `handle_in@<path>`, `pair_in@<path>`, `effects.<boundary>`, `history.<n>.<field>`. `precondition` is **not** in it: an UNMEASURED tuple can never be a known
  failure, and the guard rejects an entry that names it.
- **The runner evaluates every assertion of a tuple**, not up to the first failure, and builds the failed set
  `F = {(assertion, observed)}`, each `observed` canonicalised (JSON with sorted keys; a token list as a list).
- **A tuple is `known` if and only if `F` equals the entry's `departures` exactly**: every listed assertion failed with exactly the listed
  value, and nothing else failed. Otherwise it is `fail`, and the message names the difference both ways: listed departures that did not
  occur, unlisted failures that did, and for each the expected, listed and observed values. An entry whose tuple passes is stale and fails.
- **How a known tuple reaches `go test`.** The tuple's subtest **passes**, and logs `KNOWN FAILURE #<issue>: <F>`. It is not a `t.Skip`, so
  the skip rules (section 7.2, and "a skipped tuple in a CI leg fails" in section 7.4) do not apply to it, and it is recorded as `known`, not
  `pass`.
- **What it does to coverage.** A `known` tuple does not satisfy a credit. An identity with a known failure in any of its required credits
  is `listed pending` with that issue (section 6.1), so `covered` always means every required credit passed.
- **How an entry is written.** From one observed run, by copying that tuple's `F` from the result file, in the PR that lists it; the PR body
  says why. That a different failure cannot hide behind the entry is what section 6.2's four ledger fixtures prove: an exact match, a
  different failure in the same tuple, the same assertion with a different value, and one extra failure.
- **Tier 1.** A tier-1 SDK may carry an entry only for a **recorded departure**: the entry's `abi_cite` names a line of `ABI.md` that
  contains `#<issue>`, in a passage that records the behaviour as an open departure produced by the engine. The guard checks the token.
  **The ledger has no entry now (2027-01-01, cleat#5185).** Its last twelve were the `g1` and `h` tuples of the three await identities, six for
  Python and six for C#, cited `ABI.md:714` (O1); cleat#5185 typed the three WIT imports `result<string, call-failure>` so a pending child is
  `err(suspended)` in every context, the tuples passed, and the entries were deleted with the `listed pending … #5185` rows (the three `wit:`
  identities are `covered` for both SDKs). The guard still accepts a recorded engine departure on a tier-1 SDK, and this PR did not change
  that rule; it only removed the one use of it. Earlier uses: `durable-poll-update` on a component, recorded in `ABI.md` (section 3.6) until
  cleat#5145 typed its WIT result and deleted the entry; the two candidates that were never departures, `durable-create-promise` (cleat#5170)
  and `set-scope`, whose refusals arrive as `err(call-failure)`. cleat#4537 (closed 2026-12-08) is the engine test that measured the O1
  mechanism, not its tracker.
  *Read 2026-12-24, when the six Python entries stood:* #4185 was closed by cleat#5252 with them in the tree and no written acceptance of the
  carve-out (`tiers.yaml` gives tier 1 `known_failures_allowed: false`). The question is moot for these entries, and is not decided for a
  future one: a closure is not the written acceptance section 3.4 asks for.
  **Why O1 needed a WIT change, read 2026-12-31 and closed 2027-01-01.** The three awaits were `-> string`, so the suspend word had nowhere to travel;
  `stopAtPendingChildAwait` stopped the guest outside a drain by trapping and answered "" inside a host-run defer segment or the guest's own
  drain, where a trap is fatal (the instance dies and the host cannot run `run-deferred`, or every defer queued after it is lost). Of the two
  routes that gave the drain a stop, a **WIT result change** (chosen by the owner, 2027-01-01) and a **host-readable suspended flag** (rejected),
  the first broke the linking of every component built against the old signature, and the engine now refuses such a component at the call,
  by name, before the host runs (`preChildAwaitResult…Message`, `engine/component_cgo.go`).
- **It only shrinks.** The guard fails if an entry's tuple passed in this run (stale: delete it) and if a failing tuple is not listed. A PR
  that adds an entry says why in its body; that is a review rule, because no guard can see a PR body.

## 8. Slice table

Sizes are rough and **UNMEASURED**. A size in **case files** means one file per identity (section 3.3); the number of cases inside them is
stated separately and is also an estimate. "Defects expected" are hypotheses drawn from the tree, none claimed as found.

| Slice | What | Depends on | Size (rough) | Done when | Known defects it is expected to surface |
|---|---|---|---|---|---|
| **S0** | Case schema (credits with step paths, no targets (derived from the call table, section 3.3), `codes` with the per-code tokens, per-mode traces with `omitted`, no `modes`; the step spec and D slot are not in it, they are call-table fields written in S1b-1, section 3.8), the mode table, the outcome vocabulary, the identity universe, `inventory.json` (all `listed pending`, every `leg` pending, `expected_unsupported` empty for every SDK), the milestone derivation (section 6.4), the guard's tree rows that read only the surface, the inventory, case files and the milestone, and their self-test: **the section 6.2 fixtures whose Written-in column is S0**, at both milestones. A Go package with **no guest** and no case file on the tree | none | ~900 lines Go, 1 JSON file | at the inventory milestone the guard passes on the tree; it fails on an export added to a copy of `engine/imports.go`; every section 6.2 fixture marked S0 produces its named violation by text (and its clean twin none), including the gated-milestone rows run on fixtures (`covered` with no O, a tier-1 leg pending, an `expected_unsupported` entry that disagrees with the inventory) | the surface differences of section 4 (C# `wait.txt`; surfaces Rust 77, Python 69, Go 49) become inventory rows with reasons |
| **S1a** | The engine's **test-only trace option** (section 5.4), its own PR: an option carrying a callback that receives, in entry order, each host-function dispatch with `identity`, `bracket`, `refused`, `stop`, `suspends`, `answer`, `abi_code`, `handle_in` and `pair_out`/`pair_in`, and the two engine events `drain host` and `end`; the hooks at the top of `DurableLog`, in `setDeferDrain`, in the core wrapper (identity, and the `suspends` observation: `suspendErr` before and after the call, section 5.4), in the dispatcher's decision and result decode, in `writeResult` and `writeOut` (`answer`), and, for components, in `setResultString` and `setResultCallOutcome`'s payload (`answer`), in the component callback wrapper `goComponentCallback` (identity, and the same `suspends` observation around its dispatch switch, `engine/component_cgo.go:1768`) and in `setResultCallOutcome`'s `case out.suspended` branch (`engine/component_cgo.go:1293`), which is the `stop` source for every component callback that returns a call outcome, **and in `setResultU64` and its signed sibling for identities whose ABI result layout reserves the generic stop bit (the option's `ReturnsWord` set, derived by S1a's classifier)** (`durable-run-detached` returns the stop sentinel through `setResultU64`, `engine/component_callbacks.go:1322-1340`, via `execSession.RunDetached`/`runDetached`, `engine/children.go:838-840,861,923-927`; `durable-sleep`'s packed word is not armed), which is the `stop` source for a callback returning the generic stop word (section 5.4). The trace describes itself: `flag_sources`, per identity, says which flags have a source, so a template flag on an identity with no source is UNMEASURED and never a mismatch (section 3.6). Its component `stop` column is **derived twice, by readings that go wrong in opposite directions, and the two must agree**: (i) **ABI result layout and returned value**, from each identity's case in the component dispatch switch (`engine/component_cgo.go:1824` is `durable-log`'s, `:1812` `durable-poll-update`'s; identity to case through the callback map, `engine/component_callbacks.go:1796`) into its `dispatch…` method, following calls by name through `package engine` with `go/ast` and the returned value through assignments and tuple results (not only direct returns): does the identity's WIT result layout write a `call-failure` outcome through `setResultCallOutcome`, or is it a bare `u64`/`s64` layout that **reserves the generic stop bit** (`callSuspendSentinel`, bit 31) and whose returned value derives from the sentinel? The real positive is `durable-run-detached`: `dispatchRunDetached` calls `handler.RunDetached`; `execSession.RunDetached` (`engine/children.go:838-840`) takes the code from `runDetached` (`:861`) in a multi-result assignment and returns it locally; `runDetached` returns `callSuspendSentinel` inline at `:924`/`:926`; there is no step-dispatcher hop. The real negative is `durable-sleep`: `dispatchDurableSleep` (`engine/component_callbacks.go:159-168`) returns `DurableSleep`'s packed sleep word through `setResultU64` untouched, but `packSleepResult` (`engine/helpers.go:64-68`, `engine/durablecalls.go:948-951`) puts duration in bits 0-55, so `2^31` ms sets bit 31 as ordinary data, and the layout reserves no generic stop bit; its suspend signal is its status byte, and it is classed **no generic stop source** (`returns_word: false`). Values from the clock, random source, counter or a literal (`dispatchNow`, `dispatchRandom`) are **no source**. Following calls and tuple results is what a direct-call grep cannot do (`refuseNameWithCallFailure`, `engine/component_cgo.go:1389`, and `refuseOversizeWithCallFailure`, `:1344`, are two helpers that reach it today); (ii) **layout type**, read from `python-sdk/wit/cleat.wit`: is the identity's result a `result<…, call-failure>`, the shape `setResultCallOutcome` writes (`engine/component_cgo.go:1287`), or a bare `u64`/`s64` whose `returns_word` is `true` (the generic-stop-bit layout)? A `u64`/`s64` result whose `returns_word` is `false` — a plain value or a packed layout whose bit 31 is data — has no generic stop source; (i) and (ii) disagreeing about it names the identity and both answers, and is resolved by correcting `returns_word` to `true` or `false` or the engine, never by choosing a reading. **Where `returns_word` comes from:** S1a has no call table (section 8, milestone table), so it reads `engine/testdata/hostcalltrace/returns_word.json`, an identity-to-boolean table of its own for its fixture sources; S1b-1 writes the real rows' values. **The reusable classifier is S1a's**, and the real-tree agreement check runs in **S1b-2**, which depends on both S1a and S1b-1 and runs S1a's classifier and this layout derivation over the real tree against S1b-1's rows. A disagreement fails S1a's test (on its fixture sources) and S1b-2's check (on the real tree), each naming the identity and both answers, and is resolved in the table or the engine before the slice merges, never by choosing one reading. (iii) **At run time** the hook records which identity each `case out.suspended` branch fired for; the runner (S1b-2 on) fails any dispatch whose `stop` fired on an identity `flag_sources` classes "no source", by name, so a wrong classification is caught the first time it matters, in either direction. **`TestHostCallTraceChangesNothing`**, in `engine/`: the defer rule's arms G1, G2 and H (`engine/defer_suspension_rule_test.go:74-123`), a durable-call fixture, and **a component fixture** (a component guest whose call is refused and whose stop reaches it through `setResultCallOutcome`, built as the existing component tests build theirs), each run with and without the option, with history rows, guest outcome, `SuspendResult` and the service-call log compared byte for byte. **`TestHostCallTraceSuspends`**, in the same file: a core-module guest that awaits one child, with a one-method child store stub in the test file, run twice, once with the child `running` (`AwaitChild` sets `s.suspendErr` directly, `engine/children.go:360`, never through `suspendFor`) and once with it `completed` (answered at `:351-354`, no suspension); and a `sleep` guest (`suspendFor`'s path) | none | ~550 lines Go in `engine/`, one test file and its testdata | `TestHostCallTraceChangesNothing` passes, including its component fixture, whose traced run records `stop: true` on the refused dispatch, and its durable-call fixture, whose traced run records the call's `answer`; **the suspension observation sees a direct set**: in `TestHostCallTraceSuspends` the pending child wait records `suspends` on its **own** await dispatch and on no other, the answered child wait records no `suspends` on any dispatch, the sleep records `suspends` on its own dispatch, and arm H's traced run (from `TestHostCallTraceChangesNothing`) has exactly one dispatch reading `suspends`, X's at `1.1`, though the drain dispatches `0.0` after it, all asserted literally; **falsification** (derived; S1a measures it and the PR states each observed line): moving the observation into `suspendFor` alone, the previous design, turns the pending child wait red at its `suspends` assertion while the sleep stays green, and making the wrapper set the flag whenever `suspendErr` is non-nil after the call (dropping the pointer comparison) marks every dispatch after the first suspension, which arm H's traced run has (the host drain runs `0.0` after `1.1` suspended, section 3.6), so the assertion that exactly one dispatch of arm H's trace reads `suspends` goes red; **`flag_sources`' known-positive**: a testdata source in which callback `cbFixture` reaches `setResultCallOutcome` only through a helper function is classed "has source" by derivation (i), and the same source with the helper's call removed is classed "no source", both asserted literally; the classifier and the layout derivation agree on S1a's fixture sources and table (the real tree is checked in S1b-2, which has S1a's classifier and S1b-1's rows); a fixture pair in which (i) and (ii) disagree fails the test naming the identity and both answers, including a stop-bit layout row whose fixture `returns_word` is false (the false-negative control the numeric return path needs, and which a hook armed only by `returns_word` cannot detect); **both real paths pinned as controls**: `durable-run-detached` (sentinel through a multi-result assignment and local return from `runDetached`) is classed a stop source and its fixture records `stop: true` when refused; `durable-sleep`'s packed word is classed no generic stop source (`returns_word: false`), and a fixture callback returning `packSleepResult(sleepStatusSuspend, 1<<31)` through `setResultU64` records no `stop` (it suspends through its status byte and the `suspends` observation); **a packed-stop known-positive**: a component fixture whose `returns_word: true` callback returns a word with the stop bit through `setResultU64` (built as `durable-run-detached` is) records `stop: true` on its dispatch; **a plain-u64 control**: a second fixture callback, `returns_word: false`, returns a plain value with bit 31 set (the `callSuspendSentinel` bit, as a clock or random value may legitimately carry) through `setResultU64` and records no `stop`, is classed "no source" by both derivations, and leaves the trace unchanged; and the packed fixture with its identity left out of `ReturnsWord` records none, all asserted literally, so the fixture shows the two paths are separate, and `TestHostCallTraceChangesNothing` runs it with and without the option too; **falsification**: making the `DurableLog` hook return 1 instead of falling through turns it red at the outcome comparison of the durable-call fixture, and making the `setResultCallOutcome` hook clear `out.suspended` turns the component fixture red at its guest outcome, and making the `setResultU64` hook clear the stop bit of the word it was handed turns the packed fixture red the same way (both derived; S1a measures them and the PR states each observed line); with the option unset no hook allocates (the callback is nil-checked) | none; this slice only proves the hooks are inert, and closes U11 |
| **S1b-1** | **The call table and its checks, with no runner and no guest.** `tests/hostcalls/calls.json` (section 3.8), complete: one row per WIT function and per core-only export, each with `class`, `identities`, `ops`, `step`, `d_slot` (with `when` for the two custom conditions) and `returns_word` (`true` or `false` on every `u64`/`s64` row, section 3.8) read from the tree with the commands of section 3.2 (four already read: `durable-sleep` `no-refusal`/`D0.suspends`, `durable-await-signals` `spec-default`, `durable-poll-signal` and `durable-poll-child` `no-refusal`/`D3.answers`), K1-K4 `pending`, K5 `permanent:`. The guard's call-table rows and the case-file rows that read it (section 6.1: identities, ops, `step` and the spec claim, `d_slot` by `by`, `required` if and only if a file, case applicability, the per-ABI floor, handles, `when`). Go's `expected_unsupported`, the six identities of section 3.4, each with the reason `notDeclaredForGo` gives and a `permanent:` record on its `listed` inventory entry (amended by cleat#5125). **The section 6.2 fixtures whose Written-in column names S1b-1** | S0 | ~500 lines Go, one call table | at the inventory milestone, in the state section 6.4's table gives for S1b-1, the guard passes on the tree; every section 6.2 fixture marked S1b-1 produces its named violation by text, and its clean twin none, including the helper-loses-its-target control's guard half; adding an export to a copy of `engine/imports.go` fails the call-table check by name; `returns_word` is written for every `u64`/`s64` row from the layout rule (section 3.8); the real-tree agreement check against S1a's reusable classifier belongs to S1b-2, which depends on both S1a and S1b-1 (section 8, S1b-2). (Removing a Go `expected_unsupported` entry is not a tree violation; it fails S1b-2's first Go run as an unexpected `unsupported`.) | none; the table is a reading of the tree |
| **S1b-2** | Runner: fakes moved from `tests/csharp` with write logs, except the promise and child stores, rewritten keyed (section 5.3), all answering an unknown id as Postgres does (section 3.3); host seeds, the pinned start `S0` and the child seed's completion instant, and their read-back through every read the engine makes (section 3.3); token labels from each step's declared op (section 5.4, rule 2); token building from the S1a trace, the comparison and the credit rule (both layers, with the result file's `layer` field); the bracket probe and its known-positive; `ExpectedSet` with derived applicability and the per-outcome check, the expected-set check and result file (section 7.4 steps 1-4); the ledger matcher and its four fixtures (section 7.5); replay modes `recorded`, `reenter`, `diverge`; the **`d0` template and harness** (section 3.6) and **`TestD0KnownPositive`** on `durable-call` (a Go test, not a case file, section 3.6); the guard split into `guard.CheckTree` and `guard.CheckResults` (section 6.5); **Go script guest** (core module) with brackets, `$from` resolution and the `defer` op with a step-list body, its handle named `h` and its arms calling the adapter field names (sections 5.2, 6.6), with **no** arm for the six identities Go does not reach (section 3.4); the op table with each op's `method`, the `composite-only` declaration for `side_effect_recorded`, and the surface check against `scripts/sdk-host-call-coverage.py` by import (section 6.6); the `expected_unsupported` rules in `TestMain` (section 3.4); the `log` boundary's `slog.Handler` (section 3.5); K3's rows moved to `required` with their case files, each whole, `durable-poll-child`'s `d0` case using a `completed` child seed, checked by `answer@1`; **the section 6.2 fixtures whose Written-in column names S1b-2** | S1b-1, S1a | ~1,200 lines Go, ~300 Go guest; 17 case files (14 WIT, 3 core-only), roughly 30 cases. The largest slice; if its first PR passes about 1,500 lines it is split again there (see the note below the table) | at the inventory milestone, in the state section 6.4's table gives for S1b-2, the guard passes on the tree; `TestHostCallConformance/go/...` runs K3 green, **with `core:cleat_uuid`, `core:cleat_json_parse`, `core:cleat_json_stringify` and `core:cleat_interrupt_requested` reporting `unsupported`, declared as permanent records, earning no credit**, and `TestD0KnownPositive` passes. **S1a's reusable stop-source classifier and the layout derivation run over the real tree against S1b-1's `returns_word` rows and agree on every `u64`/`s64` row, or the PR lists each disagreement with its resolution** (derived expectation: `durable-run-detached` `true`; `durable-sleep` `false` because its packed word does not reserve the generic stop bit; plain-value callbacks `false`; UNMEASURED until S1b-2 runs); both real paths are exercised (`durable-run-detached` stop through `setResultU64` records `stop: true`; a `durable-sleep` word with duration `2^31` ms records no `stop` and suspends through its status byte); flipping one stop-bit row's `returns_word` to `false` fails the agreement check naming the identity and both answers (the false-negative control on the numeric return path). **`durable-log`'s own K3 credits are earned only by non-bracket `durable-log` dispatches** (section 3.2), so the carrier does not credit itself. **Falsification** (derived in section 3.6; the PR states what it observed): giving `durable-call`'s step (`engine/durablecalls.go:129-130`) `Refuse: neverRefuse` turns `TestD0KnownPositive` red at the token `1 call`, where the template has `1 call refused stop`, and turns each K3 `d0` tuple with slot `D3.answers` red at `2 service`, where the template has `2 service refused stop`, because the scaffold's `service` marker uses the same spec; nothing else changes. Removing the replay arm turns a K3 case red for its stated reason; deleting `cases/durable-log.json` fails the guard and the leg's `TestMain` by the call's name; the helper-loses-its-target control's leg half names the outcome on its fixture call table (a fixture, because every real op has a `core` target, so the Go leg cannot lose one on the real tree); adding a Go `uuid` arm that calls `h.UUID` turns the `uuid` tuples red at their dispatch token (`open p`, `close p` where the sequence has `p uuid`), not green; removing the fake child store's `completed_at` write turns `durable-poll-child`'s `d0` tuple UNMEASURED at its read-back, naming `GetChildCompletedAtMs`, and with the read-back's instant check also disabled, red at `answer@1` reading `failed`; a `-run`-narrowed run fails the completeness check naming the missing tuples; a guest with brackets suppressed on replay makes the probe report the leg UNMEASURED; every section 6.2 fixture marked S1b-2 produces its named violation by text | `now`/`random` replay stability in Go under the worker's configuration, a pinned start (UNMEASURED today; the unpinned embedder path's drift is not measured, section 9; `uuid` is not measured for Go, which derives it without a host call, section 3.4); `durable-log` silent on replay; what reason a frontier refusal leaves in `SuspendResult` (section 3.6) |
| **S2** | **Python script guest** (component, brackets, `defer`) and the same cases; Python's op-table `method`s and its `expected_unsupported`, written by reading `python-sdk/cleat_sdk/host_calls.py` (the three core-only K3 rows are outside Python's E, section 7.4 step 1, and need no entry) (no section 6.2 fixture is written in S2: every check it exercises was written in S0, S1b-1 or S1b-2) | S1b-2 | ~350 lines Python, build glue | the python leg is green on K3 and `TestD0KnownPositive` passes in it through the Python guest, with `CLEAT_REQUIRE_TOOLCHAINS=python`; the bracket probe passes; the language check rejects a Go guest handed to the Python leg. **If `durable-poll-update`'s `d0` tuple fails as section 3.6 predicts** (the guest runs on past a refusal it cannot see), that is a tier-1 failure, not a ledger entry: the slice files it and does not merge until either the engine change that hands the stop to a component guest lands (its own PR, section 9), or `ABI.md` records the behaviour as an open departure produced by the engine, with that issue, in the slice's own PR, so the tuple is a recorded departure under section 7.5 (`abi_cite`, exact `departures`) and `wit:durable-poll-update` is `listed pending` for Python with that issue, which #4185 was to accept in writing, as it was to for O1 (no such acceptance exists for O1 either, section 7.5). If the tuple passes, the prediction was wrong and the PR says so. **A K3 tuple that is UNMEASURED only because a flag has no source** (section 3.6) has no ledger route: it is red, and the slice does not merge until the engine change that gives that callback a source lands | Python's K3 status is UNMEASURED. Predicted from the tree: a refused `durable-poll-update` reads as "nothing pending" on a component (section 3.6). The component `stop` source is S1a's (U11, resolved); whether Python's guest unwinds on it for every K3 `d0` tuple whose slot is `D0.refused` is this slice's measurement |
| **S7a** | CI wiring for **Go and Python**: `.github/workflows/hostcalls.yml` with the `edit-gate` job, the `hostcalls (go)` and `hostcalls (python)` legs and the aggregate, with the triggers, concurrency group and body-edit behaviour of section 7.2 (`pull_request` types including `edited`, `merge_group`, the one-line group with the `edited` carve-out, legs skipped on a green-head body edit, the aggregate reporting `success` there with its steps guarded); section 7.4 step 5 (`if: always()`, job conclusions from the jobs API, independent reconciliation); the aggregate command and **the section 6.2 fixtures whose Written-in column names S7a**, run as a test; both SDKs' `leg` set to `required`; the Go and Python guest paths added to `EXECUTED` and to the two SDKs' fixture globs in `scripts/sdk-host-call-coverage.py`, with the baseline updated (section 6.6); the `--require` option in `scripts/pr-edit-already-green.py` and its two self-test cases (section 7.2); the skip-ledger decision per job; the workflow-guards entry, and the wasmtime archive step in the aggregate job too, because it runs `go run` over a package that imports `engine` (CLAUDE.md rule 8). Adding the workflow **is** the switch to the gated milestone (section 6.4) | S2 | one workflow, two legs, an edit gate, one aggregate job | (1) `bash scripts/check-workflow-pr-triggers.sh`, `bash scripts/check-workflow-concurrency.sh --self-test` and without it, `python3 scripts/check-workflow-guards.py`, `python3 scripts/check-workflow-job-timeouts.py`, `scripts/sdk-host-call-coverage.py --check-executed` and `python3 scripts/pr-edit-already-green.py --self-test` each exit 0 with the new workflow, outputs in the PR body; the self-test's output shows the required-job-missing case reading `skip=true` without `--require` and `skip=false` with it, naming the job. (2) The workflow's two legs and the aggregate **pass on this PR**, and every section 6.2 fixture marked S7a passes by text. (3) **A body edit on this PR after it is green**: in the run it starts, `edit-gate` prints `skip=true`, both legs report `skipped`, the aggregate reports `success` (not `skipped`), and `mergeStateStatus` reads `CLEAN` on two consecutive samples afterwards; the run's URL is in the body. (4) It **fails on five throwaway PRs**: one deletes `tests/hostcalls/cases/durable-log.json` and leaves `calls.json` unchanged, so it fails by the call table although every row is still `listed pending`; one removes a `replay` block; one removes the Go guest's `version` arm and keeps `cases/durable-version.json`, so its tuples report `unsupported` and the go leg and the aggregate fail with "unexpected unsupported: `go` has no binding for `core:cleat_version`" although every identity is still `listed` and none is `covered`; one changes the helper step of a K3 replay case to `json_parse` (an op with no `wit` target) and adds the matching `"only_abi": {"abis": ["core"], …}`, so the guard, the python leg and the aggregate fail naming that call's `R.recorded` on `component`, and **the go leg fails too**: `json_parse` is one of Go's declared gaps (section 3.4), and a declared gap at a step no credit names is a failure, "helper op `json_parse` is declared unsupported on `go` (`core:cleat_json_parse`) and is used by case `<case>` step `<p>`, which no credit names", never an accepted `unsupported`; the call's other cases still pass in both legs; one makes a leg fail, and **its body is then edited while it is red**, and that edit's run shows `edit-gate` printing `skip=false`, the legs running again, and the aggregate failing, so an edit cannot launder a red head. **Their URLs are in this PR's body**; each throwaway PR is closed after its run, and the body says so | none; this slice proves the suite cannot pass by running nothing, and cannot turn red into green by an edit |
| **S3** | Class **K1** for Go and Python: S, the code table of every call with each `produced_at` cited to a production site, the `d_slot`, R, L payload rows, V per WIT parameter, `N.no-store`, and `cleat_start_detached` with its own op; K1's call-table rows move to `required` in the same PR as their files; K1 and K3 rows move to `covered` for Go and Python | S7a | 20 case files (19 WIT, `cleat_start_detached`), roughly 40 cases; dispatch arms only | every K1 identity is `covered` for Go and Python in this PR's aggregate, or `listed` with an issue or a permanent record (Go's `cleat_fetch` is a permanent record, amended by cleat#5125) | the defect shapes of #4102 (a failed delivery not reported), #4107 (a code that was a shifted message length), #4130 (request bound), #4132 (response ceiling), each an F or L row. **The suite is expected to find none still open; its first job is to prove that.** The one predicted for this slice was a refused `durable-create-promise` reading as an empty promise id on a component (section 3.6); cleat#5170 typed its WIT result before S3 opened, so S3's create cases must find the refusal visible as `err(call-failure)` instead. A K1 tuple UNMEASURED only for a sourceless flag is handled as in S2: red, no ledger route |
| **S4** | Classes **K2 and K4**: the `wake` replay mode; the **`g1`, `g2` and `h` templates** (section 3.6) with every wait as X, and the Go sleep cross-check against `TestGoDeferSuspensionRule`; `U.wait`, and `U.busy` for `set-scope`; `S.not-acquired` (a contended lock, recorded, not a suspension) and `N.no-store` for `acquire-lock`; timeouts `L.timeout.neg`, `.zero`, `.max` and `.wrap`; the resumable wait's `I.*` and its in-step pattern, its repeated target placed (section 5.4: the re-entry tokens earn `I.*`, the final token every other credit), with Go's op declaring `composite-only: WaitForEventResumable` and `method: WaitForEvent` (section 6.6); host seeds for every handle-taking K2 X (a `running` child, a `pending` promise) with `wake` blocks that settle them by name, and `$from` produce-then-use cases (`create-promise` into `resolve-promise` and `await-promise`) in `fresh` and `replay` (section 3.3); `D0.registration` for components; the `d_slot` of every `neverRefuse` K2/K4 step (re-derived with `grep -nE '^\s+Refuse: ' engine/*.go \| grep -v _test`) as `D3.answers` with `by: spec-refuse`, except the resumable wait's, which is `D0.refused` with `by: inline` at `engine/wait_for_event.go:139` because its export gate refuses before the `neverRefuse` step is reached (cleat#5183) (already declared in S1b-1's call table; S4's `d0` tuples are what measure them); K2 and K4 call-table rows move to `required` with their files; **the section 6.2 fixtures marked S4** (the early stop in `g1`, and the `d0reg`, `g1`, `g2` and `h` template pins) | S3 | 18 case files (8 K2, 10 K4), roughly 35 cases; `wake` blocks in the runner | every K2/K4 identity is `covered` for Go and Python, **with two stated exceptions**: (1) an identity that section 3.4 declares unsupported for that SDK stays `listed` with its issue or its permanent record and earns no credit (Python's `expected_unsupported` entries; Go's `core:cleat_defer_phase`, K4, was recorded under `permanentFor` until cleat#5192 gave it `DeferPhase`); and (2) for Python, `wit:durable-await-child`, `-all-children` and `-any-child` are `listed pending: … #5185`, and their `g1` and `h` tuples (six; `g2` passes) are in `known-failures.json` with `abi_cite: "ABI.md:714"` and the `departures` of their first run, the only tier-1 disposition section 7.5 allows (until cleat#5185, 2027-01-01, which deleted those entries and covered the rows). Any other tier-1 departure the slice finds is a stop-and-file, not an entry | #4144/#4189 (`6c8678a5`, timeout <= 0 does not wait) as standing L rows; zero timeouts record one event and replay from it (`ABI.md:811`, `:1317`, cleat#4153); the [measured defer-suspension results in ABI.md §2.10c](../../ABI.md#210c-a-defer-body-that-suspends) for the durable-sleep cross-check; O1 (tracked by cleat#5185; the mechanism measured by cleat#4537) as above |
| **S4e** | cleat#5164, #5165 and #5166, with the case files they unblocked: `limit` and `$fill` (section 3.7), the `only_abi.split` rule (section 3.3), the promise `N.no-store` cases, and the `fetch` row `required` with its case file. #5165's premise was partly false (the promise inverse, `no-promise-store`, already existed, and a child store has no refusal to assert); #5166's was false for fetch (Go's `core:cleat_fetch` is a `permanent:` record, so Go needs no `only_abi`), and the split serves the calls whose two ABIs answer one probe differently | S4 | one PR | the guard and runner controls of section 6.2, and both legs green on the new cases | cleat#5164, cleat#5165, cleat#5166 |
| **S5** | **Rust, Java, TypeScript script guests**, one PR each. Each PR adds its leg to the S7a workflow, sets its `leg` to `required`, writes its `failure_surface` (TypeScript: `text`, with `failure_gaps` and the issue it files), its `ambient.outside` set and in-step patterns, its op-table `method`s, its `expected_unsupported` written by reading that SDK's bindings, and its `known-failures.json` rows; the Rust and Java PRs add their guest paths to `EXECUTED` in `scripts/sdk-host-call-coverage.py` (section 6.6) | S4, S7a | ~350 lines per guest, one leg each | each leg runs the whole table in the aggregate and its bracket probe passes; every tuple passes, is `unsupported` for an identity in that SDK's `expected_unsupported`, or is listed with exact departures | the unmeasured majority: the C# suite found five defects others had worked around; what the same table finds in each SDK is what this slice measures |
| **S6** | **Migrate C#**: `conformance_script` in `packages/cleat-csharp/conformance/`; its leg added to the S7a workflow as S5's are, with its `expected_unsupported` and op-table `method`s; move each `group_*_test.go` behaviour into a case; retire a `Group*.cs` entry only when the table has an equal or stronger row | S4, S7a | the largest: ~2,500 lines of Go test become case files | every C# test deleted is traced to a case id in the PR body; C# `wait-for-event` stays `listed pending`; the C# leg is `required` | C# `wait.txt` gaps; C# reads with no entry today (section 4: now, random, log, run-id, poll-cancellation, defer-phase) |
| **S8** | Promotion rule: #4185's bar as a predicate over the inventory and results (for example "no `pending:` entry in K1-K4 for this SDK, no known failure in D0-D2, R or L, no `failure_gaps`, no `pending:` `expected_unsupported` entry"), checked by a test | S7a | ~100 lines | the predicate is evaluated and printed for every SDK whose leg is `required`, and a tier-2 SDK that meets it is named | none |

**S1b-2 is the largest slice by a wide margin**, and is one node because its done-when is a closed list checkable clause by clause. If its
first PR passes about 1,500 lines, it is split again at that PR, runner, fakes and seeds first and the Go guest with K3's case files second,
and this table is amended in the same PR; the split adds one node to the critical path and moves no other edge.

**A request to a person, recorded rather than made a slice's done-when.** Making the **aggregate** a **required context** on `develop` is
a branch-protection change, which no PR can make. Only the aggregate is requested, for the reason section 7.2 gives: it fails unless every
required leg concluded `success`, and a required leg would have to run with guarded steps on every body edit instead of skipping. The
request has two halves, and S7a's PR body states both and records them as one follow-up:

- **in the tree**, a PR adds the aggregate's name to `tiers.yaml`'s `required_contexts` block and to `.github/required-checks.txt`, which
  `scripts/check-required-contexts.py` keeps equal, with the `covers:` value and, where that script's rule 2 asks for one, the
  `why_required` it requires. That PR is opened only after S7a's done-when item (3) has shown the aggregate reporting `success`, not
  `skipped`, on a body edit, and it must itself pass `scripts/check-required-contexts.py` and `scripts/check-workflow-guards.py`;
- **in GitHub**, a maintainer adds the context to branch protection on `develop`.

No slice waits on either: S3 and later merge only on a green aggregate under the rule "never merge on red" whether or not the context is
required. Until the request is done, the aggregate is a gate by practice and not by protection, and the S7a PR body says so.

Why the dependencies are what they are:

- **S3 depends on S7a, not only on S2.** `covered` needs results in O, and O exists only at the gated milestone, which S7a's workflow
  switches on (section 6.4). Before S7a nothing can be `covered`, so S3 could not reach its done-when.
- **S4 follows S3** because both add dispatch arms to the same two guests (`tests/hostcalls/testdata/guests/go/` and `…/python/`) and
  entries to the same op table; two PRs open on those files at once would conflict. Nothing in S4 consumes S3's cases.
- **S1 is split three ways, and S1a runs beside S0 and S1b-1.** The engine hooks are the only engine change the suite makes, and they
  deserve a PR whose only claim is that they change nothing, checked by a test. S1a consumes nothing from S0 (it touches `engine/` only).
  S1b-1 consumes S0's guard package and inventory and writes the call table and every check that reads only the table, with no runner and
  no guest, so its done-when is a closed list of fixtures. S1b-2 consumes S1b-1's table (the runner derives targets and applicability
  from it, and `ExpectedSet` reads it) and S1a's trace. Splitting S1b adds one node to the critical path; it is taken because the
  single slice had about twenty done-when clauses, and a slice whose finish cannot be checked clause by clause is the "and then finish"
  this table must not contain.
- **Why the defer op and `d0` are in S1b-2 and not S4**: the D slot is in every floor, and S3 cannot finish without it. `g1`, `g2` and `h` need a
  suspending call in a defer body, which only K2 and `set-scope` provide, so they stay in S4.
- **S7 is split** because its old done-when depended on which SDK slices had landed. S7a is done at the Go and Python bar. Each later SDK
  wires its own leg as part of its own slice (S5, S6), so no slice waits on "the rest of CI".

Critical path: S0, S1b-1, S1b-2, S2, S7a, S3, S4, S5 (eight nodes); S1a runs beside S0 and S1b-1. S6 runs beside S5, S8 beside S3. No slice is "and then finish": each ends in a
stated, checkable state.

## 9. Not in the first implementation

- **Load, performance, memory and throughput.** `tests/csharp/a_csharp_instance_costs_little_memory_*` and
  `docs/design/resident-suspended-runs.md` own those, and there is no host-call benchmark today (`docs/design/replay-step-dispatcher.md:366`).
- **Fault injection, kills and multi-worker behaviour** (#4169, `engine/fault_injector.go`). The script-guest *shape* is reused from that
  harness (section 5.2); its faults are not. D0 cuts a history, it does not kill a worker.
- **The worker's HTTP API.** `tests/contractsuite/` drives a running worker through its published HTTP API (`tests/contractsuite/README.md:1-6`).
  It covers the API a client sees, not host calls a guest makes, so the two do not overlap.
- **Database dialect parity.** The runner uses in-memory fakes as `tests/csharp` does; dialect behaviour is tier 1's job (`tiers.yaml` `tier1.dialects`).
- **Cross-language interoperability** (`tests/cross-language`).
- **Equal error wording across SDKs.** Cases compare the host's text and the SDK's error class, never an SDK's phrasing.
- **Typed convenience layers** (C#'s `PluginCallTyped`, a TypeScript schema layer), except refusals they make before the host (class V,
  `h_plugin_call_undeclared`).
- **Plugin behaviour**, and the `cleat_json_*` helpers' algorithms beyond success and malformed input.
- **The `wazero` runtime path** (`engine.Runtime`): developer tooling, not what a worker runs.
- **The no-start-time path.** Every tuple pins `WithWorkflowStartTime(S0)` (section 3.3), the worker's configuration. An engine built
  without a start time (`cleat run`, embedded use) seeds durable time differently (`engine/engine.go:1142-1150`), and the replayed-`Now()`
  drift recorded at `engine/engine.go:1134-1141` belongs to that path. A suite case for it would be one unpinned `now` replay tuple; it is
  left out because pinning is what makes the child seeds' completion instant hold (section 3.3), and the drift already has its measurement
  in that comment.
- **New engine behaviour.** A divergence the suite finds is filed and, on a tier-2 SDK, listed in `known-failures.json`; on a tier-1 SDK it
  blocks until it is fixed or recorded as a departure (section 7.5). Fixing it is its own PR. The one engine
  change the suite makes is the test-only trace option and its hooks (`DurableLog`, `setDeferDrain`, the core wrapper and the component
  callback wrapper, which also carry the `suspends` observation, `writeResult`, `writeOut`, `setResultString` and `setResultCallOutcome`;
  section 5.4). That none changes what a call does is not asserted here: it is S1a's done-when, checked by
  `TestHostCallTraceChangesNothing`, byte for byte, with the option on and off.

## 10. Unresolved, and what would resolve each

| # | Unknown | Status, and how to resolve |
|---|---|---|
| U1 | What each SDK's own tests assert per call | **partly resolved (2026-12-14):** section 2.1 is a bounded read. A full per-call list is each SDK slice's first task (S1b-2, S2, S5) |
| U2 | How a script reaches a defer segment | **resolved (2026-12-14):** section 3.6, from `tests/csharp/defer_test.go:17-63` and `engine/defer_suspension_rule_test.go:102-118` |
| U3 | The payload-limit constant | **resolved (2026-12-14):** `engine/memory.go:88,94` (section 3.7) |
| U4 | Whether `cleat_start_detached` is guest-reachable | **resolved (2026-12-14):** yes, the newer form; its own identity (section 4) |
| U5 | Which SDKs bind `cleat_interrupt_requested` and `cleat_json_*` | **resolved for Go (2026-12-14):** read from `notDeclaredForGo` (`wasm/hostfunctions_completeness_test.go:40`, `:45-46`), together with `cleat_uuid` and `cleat_fetch`: Go reaches none of those five, and S1b-1 declares all five in `expected_unsupported` as permanent records under `permanentFor` (section 3.4, amended by cleat#5125); `cleat_defer_phase` was a sixth until cleat#5192 bound it as `DeferPhase`, and `cleat_wait_for_event` is a sixth since cleat#5181 for a different reason (the import is declared and bound, but the public `WaitForEvent` dispatches the resumable import first; recorded by `wasm/wait_for_event_hooks_test.go:13`, not by `notDeclaredForGo`). For the other SDKs, each guest slice (S2, S5, S6) reads its SDK's bindings and declares the gaps; its first run then checks the declaration in both directions (an undeclared `unsupported` fails, a declared one that ran is stale) |
| U6 | Whether closure ops from data mask a binding difference in Rust, Java, TypeScript and C# (shown to work in Go and Python, section 5.2) | S5 and S6 each compare their first closure case against the SDK's own hand-written closure test before copying the pattern |
| U7 | Wall time of building six guests per leg | measured in S5; one build per process bounds it to one build per leg |
| U8 | How each SDK surfaces code 9 publicly | **resolved (2026-12-14): no SDK surfaces it to the workflow.** Each SDK's wait loops internally: Go (`cleat/runtime_signals.go:350-355`), Rust (`crates/cleat-sdk/src/host_calls.rs:1095-1105`, with a public `WaitForEventOutcome::Interrupted` at `:67`), Java (`HostCalls.java:1377-1395`), TypeScript (`packages/cleat-ts/groups/plugins.ts:176-195`), Python (`python-sdk/cleat_sdk/host_calls.py:659-668`). So the `I.*` cases assert the public behaviour (the update handler's marker, then the event, at the first deadline), and `interrupted` is reported only by a guest op bound to Rust's raw outcome |
| U9 | What a wait the defer segment does not refuse (the waits among the `neverRefuse` specs: `grep -nE '^\s+Refuse: +neverRefuse' engine/*.go \| grep -v _test`, then the `Name:` above each) should answer in a defer segment | open. O1 (`ABI.md:714`) recorded one answer for the child awaits on a component, and cleat#5185 closed it: a pending child await answers `err(suspended)` there, in a defer segment as elsewhere. U9 stays open for the other waits. Until it is decided, those calls' `D3.answers` asserts only "entered and not refused" (section 3.2), and the matrix says so. Resolved by an `ABI.md` decision, after which S4's cases gain the answer |
| U10 | Whether every F-code `abi_code` can be read on every host function | the dispatch trace decodes through a step's `Result` layout (section 5.4); a host function outside the step dispatcher reports `abi_code: null`, and its F credits' ABI half is UNMEASURED. S1b-2 lists which functions those are |
| U11 | How a component callback reports the stop, so the trace's `stop` field has a source on the component ABI | **resolved (2026-12-14), read:** every stop handed to a component guest is `callOutcome{suspended: true}`, set by `decodeCallOutcome` (`engine/component_cgo.go:1228-1231`) or by the five callbacks that test the mask themselves (`engine/component_callbacks.go:354-357`, `:741`, `:820`, `:896`, `:1480`), and written in `setResultCallOutcome`'s `case out.suspended` (`engine/component_cgo.go:1282-1288`). S1a hooks that branch and proves it inert with a component fixture. A callback that cannot reach `setResultCallOutcome` has no `stop` source, derived twice in S1a (reachability through helpers, and WIT result type), and a template flag on it, at any step, is UNMEASURED for the tuple (red, section 3.6), never a token mismatch |
| U12 | Whether every SDK's log binding reaches the host on every call, including replay, so it can carry step brackets | read for Go, Python and Rust (section 5.4); TypeScript and C# matched by name only. Each leg's bracket probe answers it before any case runs, and a leg whose probe fails is UNMEASURED, not passed |
