cleat#4539: the TypeScript SDK handles an update that arrives during waitForEvent at its own wake (host-side interruption, the TypeScript half)

**Serial hold, first line: this task edits `packages/cleat-ts/`, `crates/cleat-js-plugin/`, the host-call bullets of `LANGUAGE_SUPPORT.md` and `tiers.yaml`, and the TypeScript entry of `tests/plugin-harness/sdk_import_names_test.go`. It STARTS ONLY AFTER the Rust half has merged (the plugin calls the Rust SDK's resumable call; see below). It must not run beside another task that edits any of those. It may run beside the Java half and the engine's part 2. If the Rust half has not merged, or you find another open pull request that changes one of those files when you start, stop and say so in your result.**

## For this task

**Deliverable: one PR to `develop`** (`Refs #4539`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4539" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **After it, a TypeScript workflow that waits in `wait_for_event` handles an update that arrives during a slice of the wait at the wake that follows the update, not when the wait returns, and the wait still ends at the deadline the workflow asked for.** This is the TypeScript SDK's half of design H; the engine's part 1 is merged and the engine's part 2 (the frontier check) is a separate task that needs nothing from this one.

**What part 1 (merged, cleat#4737, commit `5a499358`) already is, READ at your head and confirm:** `ABI.md` section 2.61 defines the import `cleat_wait_for_event_resumable` (13 parameters: the eight of `cleat_wait_for_event`, `timeout_ms`, `deadline_ms`, `start_attempt`, `out_ptr`, `out_max_len`; return packing as `cleat_call`). It returns **call-error code 9** with `errCode` 0 when the host interrupts the wait, and then the buffer holds `D,K` in decimal text: `D` the absolute durable deadline (unchanged however many times the wait is interrupted), `K` the attempt to continue from. The host interrupts only inside a slice (check I: the claim found nothing, the await row is the last visible row, unanswered and unexpired, no update is open in this execution, the worker is not stopping). The SDK's job is a loop: call; on code 9 dispatch the pending updates (a poll at the real frontier, which lands on the wait's own await row); call again with `deadline_ms = D` and `start_attempt = K`; any other outcome is the wait's result. The Go SDK's loop is `cleat/runtime_signals.go`, `WaitForEvent`. **The old import `cleat_wait_for_event` still exists and never returns code 9**, so a guest built before this change runs on a new worker unchanged and keeps the old behaviour; a guest built WITH the new import needs a worker of this release (the host registers only the imports a module asks for): part 1's changelog fragment `changelog.d/4539-a-go-guest-built-with-this-sdk-needs-a-worker-of-this-release.md` says that for Go, and each half says it for its SDK.

## Background and what to do (READ at `develop`; confirm each place at your head and say in the PR what differs)

**Read how this SDK's README documents `wait_for_event` BEFORE changing anything, and say in the plan what this half makes untrue.** At the time of this draft: the TypeScript SDK's documentation says an update sent to a run already waiting in `wait_for_event` is "handled only when the wait returns" (cleat#4539). After this half that is false for an update that arrives inside a slice; **it remains true for an update that is pending at the moment a slice expires until the engine's part 2 lands.** Write what is true at your head, name part 2, and keep the sentence accurate for a reader on a worker that has only part 1.

**READ first:** `packages/cleat-ts/groups/plugins.ts` (the `__cleat_wait_for_event` declaration at the top, `waitForEvent` around lines 96-130, which is wrapped in `dispatchThen` and settles a promise from the plugin's pair result), `packages/cleat-ts/groups/updates.ts` (`dispatchThen`, what a dispatch point is), `packages/cleat-ts/groups/README.md` (the conventions of a group), `crates/cleat-js-plugin/src/groups/plugins.rs` (the binding `__cleat_wait_for_event` around lines 40-80, which calls the Rust SDK's `HostCalls.wait_for_event_ms`) and `crates/cleat-js-plugin/src/groups/updates.rs` (updates are dispatched by JavaScript, not by Rust handlers), `packages/cleat-ts/host-calls.d/plugins.json` (the `unbound` entry `cleat_wait_for_event_resumable`: "pending ... the TypeScript half of cleat#4539 moves this entry to bound"), `packages/cleat-ts/host-calls.json`, `LANGUAGE_SUPPORT.md` line ~269 and `tiers.yaml` line ~805 (both say exactly one host call is pending and name it).

**THE DEPENDENCY, which decides the order:** the JS plugin calls the Rust SDK (`crates/cleat-sdk`), so the single resumable call this task needs is the one **the Rust half exposes, and it has merged (cleat#4743, develop 8dcc88e7)**: `HostCalls::wait_for_event_resumable_ms(&self, plugin, function, input_json, signal_names: &[&str], timeout_ms, deadline_ms, start_attempt) -> Result<WaitForEventOutcome, CallError>` in `crates/cleat-sdk/src/host_calls.rs`, with `pub enum WaitForEventOutcome { Event(String), Interrupted { deadline_ms: i64, attempt: i64 } }`. It is ONE call: no loop and no update dispatch. READ its doc comment: on `Interrupted` the caller (this plugin, whose update handlers are JavaScript) polls updates itself and calls again with `deadline_ms` and `attempt` unchanged; the first call passes `deadline_ms = 0, start_attempt = 0`; `timeout_ms` is the budget of the whole wait and is passed on every call; the host leaves the interrupted slice's await row unconsumed for that poll. **Its comment says "UNMEASURED: what a resumed call made WITHOUT the poll does"**: this plugin must always poll between calls. **Do NOT call `wait_for_event_ms` from the plugin:** it is the Rust loop, and with `set_external_dispatch(true)` (which this plugin uses) it makes the old single call to `cleat_wait_for_event`, so a TypeScript guest would never see the interruption (READ the Rust half's note on its inert-dispatch decision). **If the function is not on `develop` at your head, stop and say so.** Do not edit `crates/cleat-sdk/`.

**Items:** (1) in the plugin crate, bind a new `__cleat_wait_for_event_resumable` that makes ONE resumable call and returns to JavaScript either the outcome (as `__cleat_wait_for_event` does) or "interrupted" with `D` and `K` (choose the representation in the plan, in the style of the existing pair results; the `guarded(...)` wrapper of its siblings applies, and so does the stop-bit handling the existing binding relies on); (2) in `packages/cleat-ts/groups/plugins.ts`, make `waitForEvent` loop: on "interrupted", dispatch the pending updates through the existing update machinery (`dispatchThen` / the dispatch call the other waits use: READ how `sleep` and `waitForSignal` do it), then call again with `D` and `K`; **the loop must keep the wait's original deadline and must not re-run the wrapper's entry dispatch on every iteration in a way that changes what a handler sees** (say how you checked); (3) move `cleat_wait_for_event_resumable` from `unbound` to `bound` in `host-calls.d/plugins.json` (the mapping name of the new binding), and update `LANGUAGE_SUPPORT.md` and `tiers.yaml` to say that **no** host call is pending (keep the re-derivation instruction accurate: it says "expect only that one"); run the guard that reads those files; (4) the SDK's own documentation where it states `waitForEvent` handles an update only when the wait returns (READ `packages/cleat-ts/` docs and the TypeScript quick-start): write what is true at your head, naming part 2; (5) the guard entries (below); (6) one changelog fragment. **How the plugin wasm is built and whether a built artifact is committed (READ the crate's build and the repository's rules): do not commit a binary the repository does not already commit.**

**The shared documents** (`docs/how-to/call-an-update.md` line ~284, `docs/reference/sdk-api.md` lines ~803-816, `docs/how-to/design-an-application-on-cleat.md` lines ~152-163) say "In Rust, Java, TypeScript ... an update is handled only when the wait returns". **This task does NOT edit them** (three SDK halves would edit one sentence, and the task for cleat#4513 edits the first two): the PR says under "Not done" that they are false for this SDK after this PR, and a docs task follows the three halves.

## The tests (write each, then falsify each: apply the stated mutant, watch it go red for the stated reason, restore it and show the unmutated test green; mutants are applied to your working tree only)

The TypeScript SDK's own test setup is the model (READ `packages/cleat-ts` for how a workflow is bundled and run against the engine; and `engine/` tests that build a TypeScript guest: grep `cleat-js-plugin` and `typescript` in `engine/*_test.go` and `cmd/cleat/*_test.go`). If the toolchain (Node, the QuickJS plugin build) is absent in your environment the test skips with a ledgered reason: say so, and run it where it can run or mark it UNMEASURED.

- **The update is handled at its own wake (T0).** A guest built with the SDK waits in `wait_for_event` with an update handler registered; an update arrives inside a slice of the wait; it is handled at the wake that follows it, not when the wait returns, and **the wait still ends at its original deadline**. Model: the engine's existing end-to-end tests that build a guest in this SDK (named below). **Mutant: the SDK's loop does not re-dispatch on code 9 (it returns the code as an error): red.**
- **The deadline and the attempt are carried.** The second call passes `deadline_ms = D` and `start_attempt = K` exactly as the host returned them (decimal text parsed without a JSON decoder), across two interruptions in one wait. **Mutant: the loop passes 0 for the deadline: red** (a restarted budget would schedule an await past the original deadline; show the line).
- **Everything else is the wait's result, unchanged:** a claim returns the event, a timeout and every host failure are reported exactly as before, and a refused or suspending call still ends the segment (the SDK's stop-bit handling is not bypassed by the new loop). **Mutant: the stop-bit check removed from the new path: red.**
- **The old-guest guarantee.** Part 1's engine test (`TestAGuestThatLinksOnlyTheOldImportIsNeverHandedTheOutcome`) proves the host never hands code 9 to a guest that links only the old import, on both runtimes. READ whether this repository holds a guest of this SDK built BEFORE this change (a committed fixture, or a build the existing tests produce from a pinned source); **if it does, run it against the new worker and show that it still works and still handles an update only when its wait returns; if it does not, say so: the guarantee at the SDK level is then UNMEASURED and the PR says it rests on part 1's test.** Do not commit a large binary to make it measurable.
- **A guest built with the new SDK on a worker without the import fails to instantiate (READ, not run against an old worker): the changelog fragment says "upgrade workers before deploying workflows built with this SDK".**
- **Check F is the engine's part 2:** until it lands, an update pending when a slice expires is still handled when the wait returns: say so in the test's comment and in the PR; no test of F here.

## The guard entries this SDK names (READ each at your head; they are test data, and part 1 left them for this half)

- `tests/plugin-harness/sdk_import_names_test.go`: READ whether a `typescript` entry names `cleat_wait_for_event_resumable` (its comment at lines ~316-320 and the list near line 429 name it for the three SDKs and python); remove only the TypeScript one, and say what the test printed before and after.
- `packages/cleat-ts/host-calls.d/plugins.json` and `packages/cleat-ts/host-calls.json` (the coverage guard that reads them: READ `scripts/sdk-host-call-coverage.py` and the TS tests that check the inventory files), `LANGUAGE_SUPPORT.md`, `tiers.yaml`.
- Any TypeScript test list or snapshot of the bound host calls (READ `packages/cleat-ts` tests).

**Run the whole-package guards of the packages you touch, `scripts/check-skips.sh`, `scripts/check-doc-consistency.sh` and the pinned lint BEFORE the first push** (the repository's tree-scanning guards fail a PR that adds an unlisted skip, a test-only symbol or an undocumented host call), and say what they printed.

**The time.** The implementation phase has a hard limit of 180 minutes. **After reading, estimate the total in the plan and CUT to fit 150 minutes** in this order: the SDK change and its T0 and deadline tests, the guard entries, the README and changelog, the old-guest check, then the remaining tests; say what you cut and mark it UNMEASURED in the PR.

**Every claim in the PR body is READ (a place), MEASURED (a command and its output) or UNMEASURED.** The PR body states, with the output, the whole-package results and the guards run, each test with its mutant and the red line it produced, and what is not done. **What is not done: the engine's part 2 (check F), the other SDK halves, the Python binding, design P, any workaround, and the shared documents named above.**

**Not in this task (each named in the PR body as not done):** any engine source; `ABI.md`; the other SDKs' directories; the three shared documents; the other waits (`await_signals`, `sleep`, `await_promise`).

## Acceptance

- The change the task describes is made, and **nothing else**: the PR says which files it touched and why each is needed.
- Each new test is shown **red on the code before your change and green after**: name the test, the command, and the failing line you saw. A red for an unrelated reason proves nothing.
- Every claim in the PR body is READ, MEASURED or UNMEASURED, with its place or command.
- The pre-push guards above were run, and the PR body lists each with its result line.
- Every container you started is gone (`docker ps -a` shows none of yours), and the PR body says so.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled (below);
  - a user-visible change needs a `changelog.d` fragment, anything else a `no-changelog: <reason>` line.
- **Develop only.** The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.
- **This machine is shared.** Never run `go clean -cache`, `-modcache` or any prune. Never touch a container you did not create, and never a `ws1-*`, `ws-cleat-*` or `wt*` container. **Start at most one database container at a time, PostgreSQL only,** name it `cleat-<this task id>-<random>`, and remove it with `docker rm -f -v` when you are done, and on every exit path. **Disk gate: do not start the container if free disk is below 55 GiB** (read it with `df -k /System/Volumes/Data`), **and if it falls below 50 GiB while the container runs, remove the container and stop**, and say so in the PR body. Say in the PR body what you created and that you removed it. No MySQL or SQL Server container, no matter what a test would like.
- No `.github/workflows/` edit: the token can't push one.
- Commits keep their `Signed-off-by` line. Add no other trailer.

## How claims are marked, and how the review treats an unmarked one

Every statement in the PR body, in a code comment you add, and in a test's name or comment that says what the system does is labelled one of:

- **READ**: you read it in the code at the head you branched from, and you name the file and the function or line;
- **MEASURED**: you ran it, and you say the date, the command, and what it printed (the failing line, then the passing line);
- **UNMEASURED**: you did not run it, and you say what would measure it.

**A claim without one of these labels is a BLOCKER in review.** So is a MEASURED that names no command, and a READ that names no place. A "the test fails without the fix" that you did not see fail is UNMEASURED, not MEASURED.

## How the review gate works, so you can finish in one round

Two reviewers read the PR. A round loops back to you only when any reviewer raises a **BLOCKER**, or when the reviewers together raise **more than 3 SHOULD_FIX**. Up to 3 SHOULD_FIX pass and are carried forward. A task that is still blocked after 3 rounds is escalated to a person and stops. So: fix **every** BLOCKER in the round it is raised, with the change the reviewer asked for or with an argument the reviewer can check, and do not leave more than 3 SHOULD_FIX open. Do not answer a BLOCKER with a longer explanation of the same unmarked claim.

## Run these before the FIRST push

CI scans the whole tree, and a targeted `go test` does not. Before the first push, run all of these on your branch and put each command and its result line in the PR body:

1. `scripts/ci-check.sh`;
2. `scripts/check-plan-references.py --self-test` and `scripts/check-plan-references.py` (the Lint job's "Plan cross-reference guard"; a document or comment that names a file, test or section that does not exist fails it);
3. `scripts/check-skips.sh`, `scripts/check-skip-budget.sh` and `scripts/check-test-only-code.sh`;
4. the repository's pinned lint, at the version the Lint job pins (read it from the job);
5. every package whose test files you touched, whole (`go test ./<pkg>/ -count=1`), not only `-run` of your new test;
6. **for any test that ranges over `registeredBackends` or is written for one dialect:** run it once per dialect that you can run **with only that dialect's DSN set**, read the skip names it prints, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit. A test that skips in the multi-database job skips there for a reason you must name.

A guard you could not run is UNMEASURED: say so, and say why.

