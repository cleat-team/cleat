cleat#4662 (shape 1): do not settle an update's outcome until its completion event is durable

Make the change for cleat#4662 as the contract below describes. The issue and the maintainers' read of the failure path (a comment) are copied here as they stood when this task was written. **The comment's "Fix shape" offers two shapes; the hardening one (shape 2) was done in a separate PR, and this task is shape 1.**

## The issue: #4662, A failed update_completed event write still settles the caller's promise: measured outcomes on PostgreSQL, and what is not pinned by a test

**Question** (raised in #4546): `completeUpdateStep` records `update_completed` and then settles the caller's promise, ignoring what `recordEvent` returns. If the event write failed, can a caller be told "resolved" for an update whose completion is missing from history, and what does a replay then do?

**Short answer, measured on PostgreSQL only: in the three outage shapes I tried that end, the run recovers and nothing is lost or duplicated. In one shape, a store that permanently refuses the write, the caller's promise says resolved and the run then fails.** I found no replay-correctness defect. This issue records the measurements and one decision, and proposes pinning the recovering cases as tests. It does not propose a fix.

## Read from the code (`develop` at `4f1626fc`)

- `completeUpdateStep.Fresh` calls `c.Record(...)` and discards the result, then `writeUpdateOutcome` settles the promise (`engine/updater.go`).
- `recordEvent` retries the write inside a window; on failure it keeps the event in the session's history, calls `stopAfterFailedEventWrite`, which suspends the run at its next host call (`engine/lifecycle.go`, cleat#4160). The segment-end write then persists the event if the database is back.
- A segment-end error is `releaseWorkflow` if the error text looks like a lost connection (`isConnectionError`, which matches on text), and a terminal failure of the run otherwise (`cmd/cleat-worker/setup.go`, the `finalize error` path).

## Measured (2026-11-30)

Setup: the real worker binary built from `develop` at `4f1626fc`, PostgreSQL 16.14 on loopback, one worker, a Go guest with an update handler (`bump`, which counts how often it ran and returns the count). The failure is injected by a trigger on `event_history` that refuses **only** `update_completed` inserts: either every insert, or the first *n* (counted on a sequence, which survives the rollback of the failing statement), with a connection-class message where stated. Each case is a fresh run with one `bump` sent.

| case | injection | caller's promise | `update_completed` in history | the run |
|---|---|---|---|---|
| control | none | resolved `{"n":1}` in 0.18 s | 1 | running |
| B | every insert refused, message not connection-class | resolved `{"n":1}` in 1.4 s | **0 for the 40 s watched** | **`failed`, `error_code` `permanent`**, from the segment-end write |
| C' | first 5 inserts refused (the whole flush window), connection-class | resolved `{"n":1}` in 1.8 s | 1, written by the segment-end write | running; a second `bump` returned `{"n":2}` |
| E | first 6 refused (flush window and the segment-end write), connection-class | resolved `{"n":1}` in 1.4 s | 0, then 1 within 10 s | `ready` after `DB down finalizing`, then running; no second `update_received`; a second `bump` returned `{"n":2}` |
| D | every insert refused, worker killed right after the settle, refusals removed, a new worker started | resolved `{"n":1}` | 0 at the kill, 1 after the replay (between 50 and 60 s after the restart, the reclaim wait) | running; a second `bump` returned `{"n":2}` |

Reading it:

- Settled-then-lost did not occur. In C', E and D the promise's result stayed `{"n":1}`, `update_received` stayed 1, and `update_completed` reached 1. The second `bump` answering `{"n":2}` shows the handler ran once in the replay, not more.
- **B is the divergence.** A store that refuses every write of that event kills the run at segment end (a terminal `permanent` failure), after the caller was told the update resolved. That is what the terminal-failure path does for any segment-end error that is not connection-class, so I read it as the existing rule applied, not a bug in this step; it is the case a reader may want a sentence about: a resolved promise does not mean the run survives.
- D's kill landed within 20 ms of the settle (my poll interval). Whether the worker had already finished its segment-end write at that instant is not established; D shows what a replay does from `update_received` with no `update_completed`, which is the case the question asked about.

## Not covered

MySQL and SQL Server (the failure injection is a PostgreSQL trigger; the engine-level path is shared but I did not run it); a Python (component) guest; a sharded store; a worker under load; an outage whose message is not recognised as connection-class but is transient, which takes the B path. The classification is by error text, so which real driver errors take which path is a question about `isConnectionError`, not answered here.

## Proposal (no fix proposed)

1. Pin C' and E as tests, because nothing pins them today: a failed `update_completed` write followed by recovery must leave the promise resolved once, the event written once, and the second update answered. I have the probe (a throwaway test against a real worker); a durable version belongs in `cmd/cleat-worker` and would skip without a PostgreSQL DSN, so it needs a skip-ledger line.
2. Decide whether B needs a sentence in `docs/reference/workflow-lifecycle.md`: "a settled update promise says the handler returned, not that the run survived".
3. The design in #4546 (publish the query state before settling) adds a write before the settle, so it widens this window by one write; the cases above should run against that change.

### Comment on #4662

**Read of the failure path on current develop (`e3a2ff6a`), and a fix shape. Nothing here is measured by me; the measured rows are the issue body's (PostgreSQL, develop `4f1626fc`). Marks: READ = from the code, MEASURED = a run I or the issue body made, UNKNOWN = neither. No code until "plan OK".**

## What the code does when the `update_completed` write fails (READ)

1. `completeUpdateStep.Fresh` (`engine/updater.go:262`) calls `c.Record(EventRecord{... EventTypeUpdateCompleted ...})` and **drops its return value**, although `stepCtx.Record` returns the `eventPersistence` (`engine/step_dispatcher.go:142`: `eventNotAttempted`, `eventPersisted` or `eventFlushFailed`). It then calls `s.noteCompletedHere(requestID)` (`:271`) and, when there is an update store, `s.writeUpdateOutcome(...)` (`:276`). So the settle does not depend on the write.
2. What the failed write itself does is in `recordEvent` (`engine/lifecycle.go:240`): the event is appended to the in-memory history first (the session has it), then flushed; a flush error other than `ErrFenceLost` goes to `stopAfterFailedEventWrite` (`:198`, called at `:324` and `:368`), which sets `suspendErr` (5 s) so the run stops at its next fresh host call (`stopBeforeNewWork`, `engine/durablecalls.go:51`). The segment-end write then persists the event if the database is back (the issue body's C' and E).
3. `writeUpdateOutcome` (`updater.go:386`) settles with `settleUpdate` (`:351`): one transaction on all three dialects (`SettleUpdateOutcome`, `engine/update_outcome_store.go:78` PostgreSQL, `:146` MySQL, `:198` SQL Server) that completes the request row and resolves or rejects the promise, retried on a transient store error. It is a separate store from `event_history`, so the promise settles whether or not the history write did.

## Which replay outcomes it can produce

**(A) The event is persisted later (segment end after recovery, or the replay).** Nothing is lost: the issue body's C' and E, MEASURED on PostgreSQL. A replay that finds `update_received` and no `update_completed` takes `complete_update` as a FRESH step, so it records the event and settles again. READ: the guest's handler code runs a second time in that replay, as any replayed guest code does; its durable calls come from history and do not execute again. That is the second `bump` answering `{"n":2}` in the issue body (MEASURED).

**(B) The second settle (READ, not measured): it can REWRITE the promise.** The request-row UPDATE is guarded (`AND status = 'pending'`: `update_outcome_store.go:100`, `:156`, `:208`), so the row keeps the first outcome. The promise UPDATE is **not guarded by status** on any dialect (`:107-108` and `:125-126` PostgreSQL, `:164-165` and `:169-170` MySQL, the SQL Server arms likewise, and the separate `ResolvePromise` at `engine/store_promises.go:50` too): it matches the already-settled row, sets the replay's status and result and `resolved_at`, and wakes the run again. If the replayed handler returns the same text, that is a harmless second write. If it returns a different one, the caller's promise now says something other than what the first reader read, and than what the request row says. A deterministic handler cannot do that; a handler reading something not durable (the guest's own `time.Now()`, a random number) can. So the "lost vs duplicated" answer, by reading: the result is **not lost**, and it is **settled twice**, with the second write able to replace the first. UNKNOWN: the comment at `updater.go:211-212` says re-settling "would report not-found (#818)"; the statements above would match the row instead, unless something removes the promise after the caller consumes it. Not looked for.

**(C) The event is never persisted (the issue body's B, every write refused, not connection-class): MEASURED** the caller is told resolved and the run later fails `permanent` at segment end. READ: that is the existing terminal-failure rule for a segment-end error, not something this step decides.

**(D) A kill between the settle and any write of the event (the issue body's D).** MEASURED: replay as in (A). The window is the time between `:262` and the next successful write, and a worker lost inside it takes path (A) on the next worker.

## Fix shape (no code written)

The decision is what the caller should see when the completion event could not be made durable. Two shapes:

1. **Settle only after the event is durable (my preference).** Use `Record`'s return value: on `eventFlushFailed`, do NOT call `writeUpdateOutcome` in this execution; return the suspend sentinel as the fence-lost path two lines above does (`updater.go:248-253`), so the replay settles after the event exists. Cost: in an outage the caller waits for recovery (`eventWriteRetryAfter` 5 s plus the reclaim) instead of being told resolved. Open question, and it needs your or a maintainer's ruling: case (C) then leaves the caller's promise PENDING when the run dies; READ not done on whether a run's terminal failure rejects its pending update promises. If it does not, it has to, or shape 1 trades a wrong "resolved" for a hang.
2. **Leave the order, make the second settle safe.** Guard the promise UPDATEs with `status = 'pending'` (three dialects, plus `ResolvePromise`/`RejectPromise`), telling "already settled with this value" (no-op) from "not found" with one read. Smaller, fixes (B) only, and keeps the behaviour in (C) as it is.

They are independent; 2 is cheap hardening whichever way 1 is decided.

## Tests

- **Pin the recovering cases, as the issue proposes (MEASURED today, pinned by nothing):** the trigger probe as a `cmd/cleat-worker` test against a real worker, C' and E, PostgreSQL only, with a skip-ledger line.
- **A deterministic engine-level test for (B), no database outage needed:** an `UpdateStore` double whose event flush fails once, a handler returning a value from the guest's own non-durable source (so replay differs), assert the promise's final value equals the request row's. It must fail on today's code (that is the known-positive) and pass under shape 2. With shape 1, assert instead that the promise is not settled until the event is in history (the order of the writes).
- **Case (C) with shape 1:** a run whose every `update_completed` write is refused: the caller's promise must end rejected, not pending.

## Where it should go

This is a replay-correctness decision (what a caller sees in an outage) with a small code change, and it touches `engine/` and three dialects' SQL; the tests need a real worker and a PostgreSQL container. I would keep it with a stream until the ruling above is made; the test-pinning part (C' and E) is self-contained and could become a clew task after that.


## For this task

**Deliverable: one PR to `develop`** (`Closes #4662` only if the PR's own tests show the issue's failure cannot recur; otherwise `Refs #4662` on a line of its own, and say what remains; milestone 0.7.0). The hardening change (guarding the promise `UPDATE`s with `status = 'pending'`) is **already merged or in review as a separate PR: read `develop` and the open PRs first, build on what is there, and do not redo or revert it.** This task is the follow-up the comment copied below calls **shape 1**.

**What is decided (a maintainer chose shape 1):** `completeUpdateStep` must **not settle the update's outcome until the update's completion event is durable.** In the comment's words: use `Record`'s return value; on `eventFlushFailed`, do **not** call `writeUpdateOutcome` in this execution; return the suspend sentinel as the fence-lost path two lines above does, so the replay settles after the event exists.

**What to build:**
1. **Re-read the code at your head** (the line numbers in the comment are from another commit): `completeUpdateStep.Fresh` in `engine/updater.go`, `stepCtx.Record` and its `eventPersistence` result (`eventNotAttempted`, `eventPersisted`, `eventFlushFailed`) in `engine/step_dispatcher.go`, `recordEvent` and `stopAfterFailedEventWrite` in `engine/lifecycle.go`, `writeUpdateOutcome` and `settleUpdate`. Say what you found and where it differs from the comment (READ).
2. **Make the settle wait for durability.** On `eventPersisted` settle as today. On `eventFlushFailed` do not settle; take the same path the fence-lost case takes. **Decide, document and test what `eventNotAttempted` means here** (the comment does not say): read when `Record` returns it, and say whether settling is right for it. A wrong choice here re-opens the bug or makes a healthy run hang.
3. **The open question the comment ends on is part of this task, not a follow-up: if the completion event can never be persisted and the run ends as a permanent failure, what happens to the caller's pending update promise?** Read what a run's terminal failure does to its pending update promises and requests. The comment's risk is exact: if nothing rejects them, shape 1 trades a wrong "resolved" for a hang. **If something already rejects them, prove it with a test (MEASURED). If nothing does, make a terminal failure reject every pending update promise of that run, in the same transaction as the run's end if the code allows, and test it on every dialect's statement** (see the dialect rule below). If doing this needs a change to `engine/` beyond `updater.go`, say which and why in the PR body.
4. **Tests, each shown red on the code before your change and green after (MEASURED):**
   - **Order:** an `UpdateStore` double whose event flush fails once. Assert the promise is **not settled** until the completion event is in history, and that after recovery the promise ends with the value the replayed handler returned and the request row says the same.
   - **No event ever:** a run whose every `update_completed` write is refused (the comment's case C). The caller's promise must end **rejected**, not pending, and not "resolved" with a result that the history does not hold.
   - **No new double-settle:** the deterministic test from the hardening change (a handler that returns a non-durable value) still passes.
   - **The recovering outage cases the comment calls C' and E**, as a `cmd/cleat-worker` test against a real worker, **PostgreSQL only, one container**, with a skip-ledger fragment. They are MEASURED in the issue body and pinned by nothing today. Read how the repository's other worker-level tests start a worker and inject a write failure, and reuse that. If this cannot be done in this PR without a change to the harness, say so under "Not done" with the reason: the first three tests are the deliverable.
5. **Say what a caller sees in an outage now** (it waits for recovery, `eventWriteRetryAfter` plus the reclaim, instead of being told "resolved"), in the PR body and in the doc that describes update semantics if there is one (READ: search `docs/`). Is there a caller-side timeout or limit on how long an update call waits? Read it and say (READ); if a wait of that length breaks it, say so.

**Dialects, and what this task may and may not run.** The task may start **one PostgreSQL container** and **must not start MySQL or SQL Server**. PostgreSQL is MEASURED by you. For MySQL and SQL Server any new or changed statement is **READ, and compiled by the build**; its tests are written, run once with only that dialect's DSN set (here they skip, and you read the skip names, per the skip-ledger rule below), and the PR says in a line of its own: **"MySQL and SQL Server: UNMEASURED locally; the multi-database CI job is the measurement."** Do not mark a MySQL or SQL Server behaviour MEASURED.

**Out of scope:** the hardening change itself; any change to a migration file, in any dialect (**if the rejection in item 3 needs a stored function or a migration, stop and say so under "Not done"**: a changed applied migration makes existing databases refuse to start); any other host call or engine behaviour.

**Which files:** `engine/updater.go` and the engine files item 3 may need, the tests, `scripts/skip-ledger.d/` fragments, a doc under `docs/` if one describes update semantics, and one `changelog.d/cleat-4662-durable.md` fragment (what a caller sees in an outage changes: user-visible).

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

