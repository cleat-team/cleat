cleat#4539: the Rust SDK handles an update that arrives during wait_for_event at its own wake (host-side interruption, the Rust half)

**Serial hold, first line: this task edits `crates/cleat-sdk/` and the Rust entry of `tests/plugin-harness/sdk_import_names_test.go`. It must not run beside another task that edits `crates/cleat-sdk/`. The TypeScript half's plugin crate calls this SDK, so that task STARTS ONLY AFTER this one has merged. It may run beside the Java half and the engine's part 2 (they share no file with it except the Java half's different line of `sdk_import_names_test.go`). If you find another open pull request that changes `crates/cleat-sdk/` when you start, stop and say so in your result.**

## For this task

**Deliverable: one PR to `develop`** (`Refs #4539`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4539" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **After it, a Rust workflow that waits in `wait_for_event` handles an update that arrives during a slice of the wait at the wake that follows the update, not when the wait returns, and the wait still ends at the deadline the workflow asked for.** This is the Rust SDK's half of design H; the engine's part 1 is merged and the engine's part 2 (the frontier check) is a separate task that needs nothing from this one.

**What part 1 (merged, cleat#4737, commit `5a499358`) already is, READ at your head and confirm:** `ABI.md` section 2.61 defines the import `cleat_wait_for_event_resumable` (13 parameters: the eight of `cleat_wait_for_event`, `timeout_ms`, `deadline_ms`, `start_attempt`, `out_ptr`, `out_max_len`; return packing as `cleat_call`). It returns **call-error code 9** with `errCode` 0 when the host interrupts the wait, and then the buffer holds `D,K` in decimal text: `D` the absolute durable deadline (unchanged however many times the wait is interrupted), `K` the attempt to continue from. The host interrupts only inside a slice (check I: the claim found nothing, the await row is the last visible row, unanswered and unexpired, no update is open in this execution, the worker is not stopping). The SDK's job is a loop: call; on code 9 dispatch the pending updates (a poll at the real frontier, which lands on the wait's own await row); call again with `deadline_ms = D` and `start_attempt = K`; any other outcome is the wait's result. The Go SDK's loop is `cleat/runtime_signals.go`, `WaitForEvent`. **The old import `cleat_wait_for_event` still exists and never returns code 9**, so a guest built before this change runs on a new worker unchanged and keeps the old behaviour; a guest built WITH the new import needs a worker of this release (the host registers only the imports a module asks for): part 1's changelog fragment `changelog.d/4539-a-go-guest-built-with-this-sdk-needs-a-worker-of-this-release.md` says that for Go, and each half says it for its SDK.

## Background and what to do (READ at `develop`; confirm each place at your head and say in the PR what differs)

**Read how this SDK's README documents `wait_for_event` BEFORE changing anything, and say in the plan what this half makes untrue.** At the time of this draft: `crates/cleat-sdk/README.md` says an update sent to a run already waiting in `wait_for_event` is "handled only when the wait returns" (cleat#4539). After this half that is false for an update that arrives inside a slice; **it remains true for an update that is pending at the moment a slice expires until the engine's part 2 lands.** Write what is true at your head, name part 2, and keep the sentence accurate for a reader on a worker that has only part 1.

**READ first:** `crates/cleat-sdk/src/host_calls.rs` (the `extern` block that declares `cleat_wait_for_event` around line 185; `wait_for_event` / `wait_for_event_ms` around lines 827-900, which dispatch updates on entry, build the names JSON, call the import, ask `stop_requested(result)` BEFORE decoding, and decode with `memory::decode_cleat_call_result` whose `callErrorCode` the current code ignores), `crates/cleat-sdk/src/updates.rs` (`dispatch_updates` and the comment at line 151), `crates/cleat-sdk/src/memory.rs`, the SDK's `README.md` (lines ~282-296), and `crates/cleat-sdk/Cargo.toml` (the version rule for a public API addition).

**Items:** (1) declare `cleat_wait_for_event_resumable` in the SDK's `extern` block with the 13 parameters of `ABI.md` 2.61; (2) make `wait_for_event_ms` run the loop of the part-1 summary above: the first call passes `deadline_ms = 0` and `start_attempt = 0`; on call-error code 9 parse `D,K` from the buffer (decimal text, no JSON), call `dispatch_updates()`, and call again; everything else is as today. **Keep the single-call piece callable on its own as a public function** (the plan decides its name and result type; something like a `wait_for_event_resumable_ms` that returns either the outcome or "interrupted with D and K"): **the TypeScript half's plugin crate (`crates/cleat-js-plugin`) calls this SDK and needs the single call WITHOUT the Rust loop, because its updates are dispatched by JavaScript, not by Rust handlers. Say in the plan and the PR what you exposed and why; the TypeScript task depends on it.** (3) the README: the sentence at lines ~290-292 ("sent to a run already waiting in `wait_for_event` is handled only when the wait returns (cleat#4539 ...)") becomes true only for an update that is pending when a slice EXPIRES until part 2 lands: write what is true at your head, naming part 2; (4) the guard entries (below); (5) one changelog fragment.

**The shared documents** (`docs/how-to/call-an-update.md` line ~284, `docs/reference/sdk-api.md` lines ~803-816, `docs/how-to/design-an-application-on-cleat.md` lines ~152-163) say "In Rust, Java, TypeScript ... an update is handled only when the wait returns". **This task does NOT edit them** (three SDK halves would edit one sentence, and the task for cleat#4513 edits the first two): the PR says under "Not done" that they are false for this SDK after this PR, and a docs task follows the three halves.

## The tests (write each, then falsify each: apply the stated mutant, watch it go red for the stated reason, restore it and show the unmutated test green; mutants are applied to your working tree only)

Existing tests that build a Rust guest and run it on the engine are the model: `engine/rust_update_handler_round_trip_test.go`, `engine/rust_suspend_test.go`, `engine/rust_all_host_calls_test.go`, `engine/rust_workflow_test.go` (READ how they build the guest, how long it takes, and what toolchain they need; if the toolchain is absent in your environment the test skips with a ledgered reason: say so, and run it where it can run or mark it UNMEASURED).

- **The update is handled at its own wake (T0).** A guest built with the SDK waits in `wait_for_event` with an update handler registered; an update arrives inside a slice of the wait; it is handled at the wake that follows it, not when the wait returns, and **the wait still ends at its original deadline**. Model: the engine's existing end-to-end tests that build a guest in this SDK (named below). **Mutant: the SDK's loop does not re-dispatch on code 9 (it returns the code as an error): red.**
- **The deadline and the attempt are carried.** The second call passes `deadline_ms = D` and `start_attempt = K` exactly as the host returned them (decimal text parsed without a JSON decoder), across two interruptions in one wait. **Mutant: the loop passes 0 for the deadline: red** (a restarted budget would schedule an await past the original deadline; show the line).
- **Everything else is the wait's result, unchanged:** a claim returns the event, a timeout and every host failure are reported exactly as before, and a refused or suspending call still ends the segment (the SDK's stop-bit handling is not bypassed by the new loop). **Mutant: the stop-bit check removed from the new path: red.**
- **The old-guest guarantee.** Part 1's engine test (`TestAGuestThatLinksOnlyTheOldImportIsNeverHandedTheOutcome`) proves the host never hands code 9 to a guest that links only the old import, on both runtimes. READ whether this repository holds a guest of this SDK built BEFORE this change (a committed fixture, or a build the existing tests produce from a pinned source); **if it does, run it against the new worker and show that it still works and still handles an update only when its wait returns; if it does not, say so: the guarantee at the SDK level is then UNMEASURED and the PR says it rests on part 1's test.** Do not commit a large binary to make it measurable.
- **A guest built with the new SDK on a worker without the import fails to instantiate (READ, not run against an old worker): the changelog fragment says "upgrade workers before deploying workflows built with this SDK".**
- **Check F is the engine's part 2:** until it lands, an update pending when a slice expires is still handled when the wait returns: say so in the test's comment and in the PR; no test of F here.

## The guard entries this SDK names (READ each at your head; they are test data, and part 1 left them for this half)

- `tests/plugin-harness/sdk_import_names_test.go`: the `"rust"` entry of the baseline map lists `cleat_wait_for_event_resumable` (with `cleat_interrupt_requested`) as an import the SDK does not reach: **remove that one name from the `rust` entry only** (the `java` and `python` lines are other tasks'), and say what the test printed before and after.
- `engine/rust_sdk_stop_bit_parity_test.go`, the row `{"wait_for_event_ms", "waitForEventLoop"}` (its comment says "test data only, the Rust half is a separate task"): READ the test and make the row and the count it checks true of the new loop; **the stop-bit sites in the new code are counted** (the loop must not add an unchecked call site).
- `engine/rust_all_host_calls_test.go` and the Rust e2e tests: READ whether a list of the host calls a Rust guest imports must name the new import, and update it.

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

