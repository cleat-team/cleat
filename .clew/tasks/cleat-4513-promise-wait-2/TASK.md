cleat#4513: GET /api/workflows/:id/promises/:promiseId reads one promise and, with wait, holds the request until the promise settles (long-poll)

An update returns `202` with a promise id, and the caller can only learn the outcome by listing every promise of the run and polling. This task adds the single-promise read with a bounded wait, so an application's endpoint can answer a user's action in one request.

## For this task

**Serial hold, first line: this task edits the route table in `cmd/cleat-worker/server.go` (`handleWorkflows`, the `promises` cases) and `docs/how-to/call-an-update.md`. It must not run beside the change feed's `wait` slice (cleat#4553, slice 4: it edits the same route table for its `changes` case and adds a waiter cap), nor beside any task that edits those two files. If you find another open pull request that changes the promise routes or that how-to when you start, stop and say so in your result.**

**Deliverable: one PR to `develop`** (`Refs #4513`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4513" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **After it, an application can call `GET /api/workflows/:id/promises/:promiseId?wait=<ms>` and get the promise's outcome in ONE request: the answer arrives as soon as the promise settles (resolved or rejected), or when the bound passes with the promise still pending.** `POST /api/workflows/:id/update/:name` is **unchanged**: it still answers `202 {"promise_id": ...}`.

## Background (READ at `develop`; confirm each place at your head and say in the PR what differs)

The issue is cleat#4513 (read it and its comments first). **The maintainers chose the single-promise read; the POST `?wait=` form is NOT in this task.**

- **Routes today** (`cmd/cleat-worker/server.go`, `handleWorkflows`): `GET .../promises` lists every promise of the run (`handleListPromises`); `len(parts) >= 4 && parts[1] == "promises"` handles only `.../:promiseId/resolve` and `.../:promiseId/reject` (POST). **A `GET .../promises/:promiseId` has no case today**: say in the PR what it answers now (read the code; do not guess), and that the new case must come before the `>= 4` case without changing what that case answers for `resolve` and `reject`.
- **The row and its states:** `engine.PromiseInfo` (`promise_id`, `promise_name`, `status`, `result`, `error_msg`, `created_at`, `resolved_at`) is what the list returns; READ the status values the store writes (`pending`, `resolved`, `rejected`, and any other: grep `workflow_promises` writes in `engine/store_promises.go` and the other two stores).
- **A missing promise reads as pending.** `GetPromise(ctx, workflowID, promiseID)` returns `("pending", "", "", nil)` when NO row exists (`engine/store_promises.go`, the `sql.ErrNoRows` branch), so it cannot tell a missing promise from a pending one, and `handleResolvePromise` / `handleRejectPromise` call it to "verify the pairing" with an error test that a missing row never trips (READ whether that is true on all three stores). **The new route needs a real "no such promise for this workflow" (404): choose how (a new store method that reports presence, or `ListPromises` filtered, or the existing methods' contract) from what you READ, say why, and keep the change as small as the choice allows.** A wait on an id that does not exist must not sit for the whole bound.
- **How a settled promise wakes a waiting request: it does not.** `ResolvePromise` and `RejectPromise` `UPDATE workflow_promises` and then notify or bump the lease row, which wakes the RUN's worker (READ `pgNotify` and `bumpLeasePromiseSeqAndWakeByPromiseID`). **Nothing in the code wakes an HTTP request that is waiting on a promise.** So the wait is a bounded poll of the promise row, exactly as cleat#4552 did for `min_state_version` (`cmd/cleat-worker/state_version_wait.go`: 10 ms backing off to 100 ms, no NOTIFY, a goroutine that is almost always asleep). **Do not add LISTEN/NOTIFY**: it ties the feature to one dialect and to a connection per waiter.
- **Where the answer comes from.** The update handler's result reaches the promise because the run resolves or rejects it: a handler error becomes `error_msg` (the issue observed it reached the caller verbatim). **READ what happens to a PENDING update promise when its run becomes terminal** (`isTerminalStatus` in `server.go`, the engine's finalisation): if nothing settles it, a wait on it can never be answered, and the route must say so at once rather than hold the caller for the whole bound. **Decide from what you READ and state it in the PR; the recommendation, if the promise stays pending forever on a terminal run, is to answer immediately with the current (pending) object and a field or header that says the run is terminal, never a long hold.**

## For this task

**What to do, in this order (READ each place at your head first; commit and PUSH after each item, so a stopped phase loses at most one):**
1. **The route and the read.** `GET /api/workflows/:id/promises/:promiseId` answers `200` with ONE `engine.PromiseInfo` JSON object (the same shape as an element of the list, so a caller moves from the list to the single read by dropping the filter), through the same access checks as `handleListPromises` (`scopedStore`, `runExists` or the equivalent: READ them, and keep an internal or absent run answering as the list does), `404` with a clear message when the promise does not belong to that run, and the route registered ahead of the `>= 4` case. **Without `wait` this is an immediate read.** A POST to this path stays what it is today (read it; do not change it).
2. **`wait`.** `?wait=<ms>`: milliseconds, an integer from 0 to 30000, **default 0 (an immediate read, no hold)**, `400` with the allowed range for anything else (the same message shape as `wait_ms` in `state_version_wait.go`). **The unit and the bound match the change feed's design (`docs/design/change-feed.md` section 7: `wait=<ms>`, maximum 30000), not the issue's example `wait=10s`: say so in the PR and in the documentation, and say what a caller who writes `wait=10s` is told (the `400`).** While the promise is `pending` and the bound has not passed, poll its row (10 ms backing off to 100 ms, as `state_version_wait.go`); answer **at once** when it is not pending: `200` with the settled object (`status` `resolved` with `result`, or `rejected` with `error_msg`); **when the bound passes with the promise still pending, answer `200` with the pending object** (a read's honest answer, which the caller loops on; **not** a `409` as #4552's version wait does, because "pending" is a valid state of a promise, not a failure to reach one: state this choice and its reason in the PR). A client that disconnects ends the wait without a response. **A wait that cannot be answered because the run is terminal and the promise is still pending: as decided from your READ above.**
3. **The waiter cap, and what is shared with the feed's slice 4.** Parked waits are bounded per worker and the next gets `429` with `Retry-After: 1` and `detail: promise_waiters_exceeded` (the shape of `state_version_waiters_exceeded` in `state_version_wait.go`). **Say plainly in the PR what is shared and what is not:** SHARED (copy the pattern, do not refactor `state_version_wait.go`): the poll constants' values, the `429` shape, the `wait` unit and maximum, and the rule that a waiter costs a goroutine and a short query per wake. NOT shared (a separate counter on `apiServer`, a separate cap field the tests can set, default 256 as a round figure that is **a guess, not a measurement**): the count of parked requests, so a promise wait cannot starve `min_state_version` waits and the reverse. **A combined cap across the three kinds of wait (promise, version, feed), which is what a shared connection pool would justify, is a follow-up that needs the feed's slice 4 to land first: name it under "Not done", do not build it.** **Do not rename or move `stateVersionWaiters` or `maxStateVersionWaiters`.**
4. **Documentation and the changelog.** `docs/how-to/call-an-update.md`: replace "There is no single-promise endpoint, so list the run's promises and pick yours" and the polling loop with the single read and the blocking form (`curl ... "$CLEAT/api/workflows/$RUN/promises/$PROMISE?wait=10000"`, and the loop for a promise that is still pending after the bound), keep the list read as the way to see every promise of a run, and keep the sentence about the stored state (cleat#4546) that is still true. `docs/reference/sdk-api.md` (or the HTTP reference page that lists the routes: READ which one lists `.../promises` and update only that one). One changelog fragment (READ `changelog.d/README.md`; never edit `CHANGELOG.md`).

**The tests (write each, then falsify each: apply the stated mutant, watch it go red for the stated reason, restore it and show the unmutated test green; mutants are applied to your working tree only).** READ `cmd/cleat-worker/a_min_state_version_wait_answers_when_the_state_is_that_new_test.go` first: **use the same kind of test harness it uses (a store that can be driven without a database container) if it is database-free; if a test needs a real store, say so in the plan and follow CONTRACT.md's container rule.** If a test is single-dialect, add the skip-ledger fragment in the same commit (run it once with only that DSN set, read the skip names).
- **Immediate read:** a resolved promise and a rejected promise are returned with their `result` / `error_msg`; a pending one with `status: pending`; a promise of ANOTHER run (same promise id string, different run) is `404`; a missing promise is `404` and does NOT wait. **Mutant: the 404 check removed (the missing-reads-as-pending behaviour): red.**
- **The wait settles early:** settle the promise 300 ms into a `wait=5000` request; the answer arrives within a small multiple of the poll interval, with the settled body, long before 5 s. **Mutant: the handler ignores `wait`: red.** For a rejection the same.
- **The bound:** a promise that never settles answers `200` pending at `wait` (within a stated tolerance of the bound), not before and not long after. **Mutant: the bound doubled or removed: red.**
- **Bad `wait`:** `wait=abc`, `wait=-1`, `wait=30001`, `wait=10s` each `400`; `wait=0` and no `wait` answer without holding.
- **The cap:** with the cap set to 2 and two waits parked, the third gets `429` with `Retry-After` and `promise_waiters_exceeded`; **a parked `min_state_version` wait does not count against the promise cap and the reverse** (the separate counters). **Mutant: the two counters shared: red.** The counter is released when a wait ends by settling, by the bound and by the client leaving (no leak: after all three, a new wait is accepted).
- **The client leaves:** cancel the request context mid-wait; the handler returns and the counter drops. **Mutant: the context case removed: red (it holds until the bound).**
- **The terminal run:** as decided from your READ.
- **The existing routes are unchanged:** `GET .../promises` (the list), `POST .../resolve` and `.../reject` answer exactly as before (the existing tests stay green; add one assertion that the new case did not shadow them). **POST `.../update/:name` is not touched.**
- **Run `scripts/check-skips.sh` and the whole-package guards of `cmd/cleat-worker` BEFORE the first push**, and say what they printed.

**The run order and the time.** The implementation phase has a hard limit of 180 minutes. **After reading the code, estimate the total in the plan and CUT to fit 120 minutes** in this order: items 1 and 2 with the immediate-read, early-settle, bound and bad-`wait` tests, then item 3 with the cap and client-leaves tests, then the terminal-run decision, then item 4; say what you cut and mark it UNMEASURED in the PR.

**What the PR body must say:** what each item changed; every test with its mutant and the output that went red; the guards' output; **the choices stated above (milliseconds not `10s`; `200` pending at the bound; the separate counter; the terminal-run decision) each with its reason**; every claim READ, MEASURED or UNMEASURED; and **what is not done: the POST `?wait=` form, a combined waiter cap across promise, version and feed waits, a wake-up instead of polling, a measurement of the poll cost at N waiters (UNMEASURED: #4552's thread has the measurement for the version wait; the promise poll is the same shape and not separately measured), SDK client methods (Go, Python, TypeScript, Rust, Java, C#), and the app guide.**

**Not in this task (each named in the PR body as not done):** any change to `POST /api/workflows/:id/update/:name`; the change feed's `wait` (cleat#4553, slice 4); any change to `state_version_wait.go`; LISTEN/NOTIFY; the SDK client libraries; any migration, ABI or generated-adapter change; the other waits.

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

