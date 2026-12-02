cleat#4691: a poll after a resume must see a cancel, and the answer must replay

After a resume, the first cancel poll at the end of history answers "not cancelled", and a poll's answer is not recorded, so a replay can differ from the run it replays. This task fixes both, with a new recorded event type, as the design chosen on the issue says. It is new engine code with a stored-format change (a new event type), and it comes with a rollback note.

## For this task

**Deliverable: ONE PR to `develop`** (`Closes #4691`, milestone 0.7.0). **A cancel poll made after a resume sees the cancel, and the answer it gives is recorded so that every later replay gives the same answer.** A maintainer chose this design ("option b1") over the alternatives on the issue. **The PR is not splittable:** the first half alone (read the store at the frontier, with no record) is not replay-safe, and test 5b.2 below is the known-positive that proves it. Do not open it as two PRs.

**Read first, in this order:** issue #4691 and its comments; `docs/design/replay-step-dispatcher.md` (the dispatcher's rules: "replay, at the end -> leave replay", the `step` spec fields, and the sections that call `PollCancellation` a `Live` call); `engine/updater.go`'s `pollUpdateStep` (the model: a poll that records only when it finds something); the cleat#4511 change that added `update_received` (the template for a new event type).

## 1. The defect, and what "fixed" means

`PollCancellation` (`engine/signaller.go`, around lines 312 to 331) answers 0 whenever `s.isReplay` is true (its own comment: "never cancelled during replay"). After a resume, `isReplay` stays true until a recording call reaches the end of history (`exitReplay`, `engine/lifecycle.go`, around line 154). So **the first poll after a resume, made at the end of history before any recording call, answers false.** MEASURED on the issue (the `C2` row of `TestADagRunReportsEveryTaskOnARealWorker`, started with `--resident-max-runs=0`): the cancel is missed and the whole chain runs.

"Fixed" has two halves, and **both are this task**, because the first alone is not replay-safe:
1. **at the frontier the poll reads the store;**
2. **a TRUE answer is recorded as one event,** so a later replay through that poll answers the same. (Without this, segment 1 sees the cancel at the frontier and takes the cancelled branch, and when segment 2 replays that history the same poll, now mid-history, answers 0 again, the guest takes the other branch and the run diverges.)

## 2. What changes

(READ each place at your head and say in the PR what differs from this text. The design below is the proposer's and has **not been run**: where it says UNMEASURED, your tests are what settle it.)

**2.1 `PollCancellation` becomes a step.** Model: `pollUpdateStep` (`engine/updater.go`, around lines 96 to 205). Spec fields, each READ in `engine/step_dispatcher.go`:
- `Records: recordsOne`, `Want: EventTypeCancellationObserved` (new), `Effect: effectEffect`. **Result layout: check it.** The poll's guest result is `reasonWritten<<32 | 1` (`signaller.go`, around lines 325 to 326), the same packed shape as `PollSignal`'s found flag: read `engine/a_spec_result_matches_the_abi_return_packing_test.go` and pick the layout that test accepts.
- `RecordsNothingOn` with a named reason for every path that answers without recording (no store; store error; not cancelled; already observed in this session), as `pollNothingNoStore` and the others in `updater.go` do (the dispatcher accepts only an exact string).
- `ForeignFirst: func(stepArgs) (int64, bool) { return 0, true }`: a record of another type at the poll's step means "the poll answered false here originally": answer 0 WITHOUT consuming and WITHOUT leaving replay. This is also what makes every OLD history replay exactly as today (section 4).
- `Refuse`: never (`neverRefuse`, as `registerUpdateHandlerStep` does); today's poll is never refused. **`AfterSuspend` must NOT be the default `callSuspendSentinel`:** today a poll after a suspension still reads live. Decide it from the characterization table of 5a, recorded on the OLD code first.
- `NoIdentity` and `NoDivergenceDetail`: reason strings, as `pollUpdateStep` gives them.

**2.2 The poll ordinal (one more field).** A poll records nothing when it answers false, and `Sleep` records nothing, so a guest loop `poll, sleep, poll, sleep, poll(true)` makes several polls at ONE step position, only the last of which was true. A replay that hands the record to the FIRST poll at that position answers true too early and skips the sleeps (the durable clock then differs, and any `Now()`-dependent branch can differ). `pollUpdateStep` has this same limit; for cancellation it matters because polling in a sleep loop is the usual use. So: the session counts polls made since the last step advance (`s.cancelPollOrdinal`, reset when `stepCount` moves); the event records that ordinal (a new `EventRecord` int, `json:"cancel_poll_ordinal,omitempty"`, so ordinal 0, the common case, is absent). On replay, before calling `step`, if `history[stepCount]` is a `cancellation_observed` whose ordinal differs from the current count, answer 0 without consuming (a pure function of the history and the counter, like `ForeignFirst`). Use a small pre-check in `PollCancellation`, which touches no shared code. **UNMEASURED that this is sufficient: test 5b.3 is the check.**

**2.3 Once observed, later polls answer true without recording.** `s.cancelObserved` is set when the poll records (fresh) or consumes the record (replay). A poll after that answers true from session state and records nothing, so a `for !cancelled { poll; sleep }` loop cannot grow history, and a replay reconstructs the flag by consuming the one record. The reason string is recorded in the event (use the existing `Response` field) and returned from state afterwards. (Cancellation is a one-way boolean in the store, `cancellation_requested`, schema `migrations/postgres/001_schema.sql` around line 486; the proposer read PostgreSQL only.)

**2.4 The frontier test falls out of 2.1.** A step at the end of history leaves replay and runs Fresh (`step_dispatcher.go` doc), so `signaller.go`'s `if s.isReplay { return 0 }` is REPLACED, not supplemented. **State the consequence in the PR:** a poll at the frontier now ENDS replay even when it answers false (as `poll_update` does), where the one-condition fix would not.

**2.5 The new event, everywhere an event type must exist** (template: `update_received` and its field `UpdateInterruptsWait`, cleat#4511):
- `engine/types.go`: `EventTypeCancellationObserved EventType = "cancellation_observed"` (near `EventTypeUpdateReceived`); the ordinal field on `EventRecord`.
- `engine/store_events.go`: a write arm in `eventRecordToPayload` (around line 199; the pattern near line 379) and a read arm (the pattern near line 897). This one function is used by all three dialects (`mysql_events.go`, `mssql_events.go`, `event_storage_encoding.go`, and `computeEventChecksum` in `store_promises.go`), so it is inside the checksum chain: **put the ordinal in the payload ONLY when it is non-zero, so every existing event keeps its bytes** (see the comments near `store_events.go:340-345`).
- `engine/compaction.go`: `EventCodeCancellationObserved = 38`. The numbers are a stored format and are never reused; 37 is the last used at the time of writing (some are out of order: **check for a taken number before using 38**). Add an entry in both maps, a `CompactedEvent` field if the ordinal needs one, and an arm in the compaction encode switch and the decode. **The decoder has NO default case: an unmapped code decodes silently to empty state, so a missing arm fails silently.**
- Tests that enumerate event types and must pass or be extended (they reference `eventTypeToCode`): `every_declared_event_type_compacts_or_is_named_as_refused_test.go`, `a_compaction_carries_every_field_a_step_identity_reads_test.go`, `a_compaction_carries_the_drain_stamps_for_every_event_type_test.go`, `compaction_unmapped_event_test.go`, `compaction_fuzz_test.go`. Read their bodies, not only their names: you may need more arms than listed here.
- `engine/replay_frontier_test.go`: delete `"PollCancellation"` from `callsThatStayInReplay` (the list "may only SHRINK") and from `exemptCalls`, and add it to `cases`. This is the mechanical proof that the exemption's premise ("no frontier to be past") is gone.
- **`docs/design/replay-step-dispatcher.md` (around lines 196, 438 and 467) calls `PollCancellation` a `Live` call "the dispatcher MUST NOT absorb". This task REVERSES that for this one call. The doc must say so and why (the cancel flag has no recorded time, so `PollSignal`'s technique, deriving the answer from a recorded time, is unavailable), and the PR body must say it in the same words and flag it to a maintainer as a design reversal.**
- Docs and comments: `cleat/dagrun/dagrun.go` (the doc comment around lines 23 to 30 and the line near 137), `docs/reference/sdk-api.md` (around lines 1285 to 1287), the comment at `signaller.go:313`. **Do not change dagrun's API or its advice to prefer `PollSignal`:** correct only the statements the new behaviour makes false (the hazard sentence), and say exactly what you changed in the PR.

## 3. Read these BEFORE you rely on them, and report what you found

The proposer did NOT read the following. **Read each, and put what you found in your plan and again in the PR body, before any code depends on it:**
1. **The body of `flush_event_step`** (`migrations/postgres/003_procedures.sql`, around line 116, the stored procedure that takes `p_event_type text`) **and the adaptive and batch flush path** (`af.Flush`, `engine/lifecycle.go`, around line 305): does either store `payload` for an event type it does not know, or can the PostgreSQL stored procedure drop a field on one path? The round-trip test of 5c settles it.
2. **`CheckCancellation` on each dialect** (the store call behind the poll: PostgreSQL `engine/store_signals.go` around line 556, MySQL `engine/mysql_store.go` around 779, SQL Server `engine/mssql_signals_promises.go` around 288, routed by `engine/sharded_store.go` around 1456): what each returns (a reason, an error, the empty reason).
3. **How a run that diverges on replay is finalised.** A new history read by an OLD worker diverges (section 4); say what happens to such a run (failed, retried, stuck) so the changelog's rollback note is true.

## 4. Three dialects, no migration, old and new histories

- `event_history.event_type` is `text` (PostgreSQL, `migrations/postgres/001_schema.sql` around line 270), `varchar(255)` (MySQL, around line 52) and `nvarchar(255)` (SQL Server, around line 150), with a default. The proposer found no CHECK on it across `migrations/*/*.sql` (confirm with a grep). So **no migration is needed**, and the event shape is the same on all three because the payload encoder is shared. **No cancel-timestamp column** and no migration unless test 5b shows the record cannot make replay exact (the proposer does not expect that: this design records the answer itself, which a timestamp would only derive). **If you conclude a column or a migration is needed, STOP and say so as a finding at the top of the PR body: do not build it here.**
- **Old history, new worker:** no record of the new type exists anywhere in it. Mid-history, a poll's step holds another call's record, so `ForeignFirst` answers 0, consumes nothing and stays in replay: the same answer the constant gave. At the frontier it reads live, which is the fix. So no old history becomes a divergence. **Test:** a recorded history from the OLD code (a run with polls and no cancel, and one cancelled-and-suspended) replayed on the new code gives identical results and checksums.
- **Checksums:** unchanged for every existing event (the new field only when non-zero; the new type has no past records).
- **New history, old worker (rollback):** an old worker's poll ignores history and answers 0, and the next host call finds a `cancellation_observed` record that is not its own: a replay divergence (derived from `step`'s rule "a record of any other type is a divergence"; the read decoder has no default arm either, so an unknown type carries no fields). **The `changelog.d` fragment carries a rollback note:** do not roll a worker back while runs that observed a cancel are in flight. Use what you found in section 3.3 to say what happens to such a run.

## 5. The tests (write each; each must fail without the change, and for the reason named)

**5a. Characterization on the OLD code FIRST** (the repository's rule for every move onto `step`): write and **commit this test first, and show it green on unchanged `develop`**: the poll in each of fresh, replay-mid-history and replay-frontier, crossed with each stop state (model `engine/a_set_scope_call_in_each_state_test.go`). It pins what must not change (no refusal, a store-less answer 0). The change then flips only the rows it means to flip, each named in the PR.
**5b. Engine tests, dialect-independent, scripted sessions with a mock `signalStore`:**
1. **Frontier:** a history of two records, `stepCount == len(history)`, the store says cancelled: the poll answers cancelled, records ONE `cancellation_observed`, and leaves replay. Mid-history: it answers 0 and consumes nothing. **Known-positive: on unchanged `develop` the frontier case answers 0.**
2. **Two-segment replay (the determinism test).** Segment 1, fresh: the poll answers true and records, then a recorded call X (a durable call named "x") and a suspend. Segment 2 replays that history with the store now ALSO saying cancelled: the poll answers true from the record and X is consumed without a divergence. **Mutants, each one change at a time:** (i) no record on true: segment 2 answers 0 mid-history, the guest calls Y, a divergence; (ii) the record is written but the replay never consumes it: the same divergence; (iii) the one-condition frontier fix alone (no record): the same divergence. **This is the test the frontier-only fix fails and this design passes.**
3. **Ordinal:** a guest `poll(false); poll(true)` at one step position, replayed: the first poll answers 0, the second true. Mutant: drop the ordinal check, and the first answers true.
4. **No growth:** after the first true, 50 further polls record nothing (mutant: record each, so history grows by 50); a replay of that history reproduces the flag.
5. **Old history:** as in section 4.
**5c. A real store, ALL THREE dialects:** round-trip a `cancellation_observed` event (ordinal 0 and 2; a reason with non-ASCII characters; an empty reason) through each store's write and read, and assert the record is equal and the checksum chain verifies. Iterate `registeredBackends`. This task runs **one PostgreSQL container**; **MySQL and SQL Server run in the pull request's CI** (the required jobs `Test MySQL` and `Test SQL Server`). So: run the test once with only the PostgreSQL DSN set and read the skip names it prints; **write the 4-line `scripts/skip-ledger.d/` fragment in the same commit as the test, before the first push;** run the whole-package guards before the first push as the rules below say (`scripts/check-skips.sh`, the `cmd/cleat` fixture test, the pinned lint, and the compaction and enumeration tests of 2.5: targeted test runs miss the tree-scanning guards). After the push, read the two other jobs' results with `gh pr checks` and quote each job's line and its skip names in the PR body. **A dialect you did not run locally is UNMEASURED until that job has run; do not call 5c "passing on three dialects" before the CI jobs show it.** If a CI job fails because of the test, fix it in the next push and say what failed.
**5d. A real worker, PostgreSQL only** (the existing harness is PostgreSQL only: `newDagRunEnv` skips without a PostgreSQL DSN, `cmd/cleat-worker/a_dag_run_reports_every_task_on_a_real_worker_test.go`; `deployDialect` is a struct, so another dialect may be possible, but read how much work before you promise it). **One PostgreSQL container at a time, the cap rule in CONTRACT.md.**
- **Flip the C2 row** `{"poll", "--resident-max-runs=0", "residency off, so every resume replays", false}` to `true`, and rewrite the comment above it (it says whoever fixes cleat#4691 flips this row). MEASURED on the issue: it currently ends with a, b and c all done and 3 child rows. After the fix: stopped, 1 child row, and `divergences() == 0`.
- **A new fixture (not dagrun) for the determinism case**, residency off. Design (the proposer's, not run): start a long child L (recorded), `Sleep` 1 s (records nothing; forces a resume that replays), then `poll`: if cancelled, `AwaitChild(L)` (records, and suspends while L runs), else `DurableCall "svc"`. Request the cancel during the sleep. Segment 2: the poll is true at the frontier, records, awaits L and suspends. Segment 3, after L ends, replays `[child, cancellation_observed, await_child]`. Expected with this change: no divergence, and the run completes via the cancel branch. **MEASURE the three-way table:** no fix: takes the else branch (the cancel is missed); frontier-only: a divergence line in the worker output in segment 3; this change: clean. **This row is the known-positive for the missing record.** If you cannot run it, say so under "Not done" with the command that would settle it, and call it UNMEASURED.
**5e. Mutant discipline:** each mutant is run from a warm cache, one change at a time, and the red is read for its reason (a build failure is not a red; verify each restore with `diff` against the commit).

## 6. What the PR body must say, in addition to the labels

- `Closes #4691` on a line of its own, and **no negated closing reference** (never write "does not close #N": the Closing Reference Check reads it as closing).
- **That it REVERSES the design exclusion in `docs/design/replay-step-dispatcher.md`, and why** (2.5), flagged for a maintainer.
- **The rollback note** (section 4) and what you found in section 3.
- **The consequences:** a poll at the frontier now ends replay even when it answers false (2.4); the new stored event code (the number, and that you checked it is free); the old-history result (section 4).
- Which of the 5a rows changed, and which of 5c and 5d you ran, with each command and its summary line.

## Not in this task

- A cancel-timestamp column or any migration (see section 4).
- **The same unrecorded live read in `freshCall`** (`engine/durablecalls.go` around lines 254 to 264: a call refused with `cancelledCallError` and `RecordsNothing`) **and in the heartbeat loop** (`engine/heartbeats.go` around line 141, which records a heartbeat event but cancels the call from an unrecorded poll). The same class; **not touched here** (UNMEASURED whether either can diverge); say in the PR that you did not touch them.
- `cleat/embedded/runner.go` (around line 638, always false) and `cleat/localdev`: separate gaps, not part of the engine's replay.
- **The `SetScope("", "")` behaviour at the frontier:** a separate issue and PR. Do not touch `engine/scope.go`.
- **clew, and dagrun's API.** Do not touch either.
- Changing `DurableLog`'s suppression at the frontier.

**Which files:** `engine/signaller.go`, `engine/types.go`, `engine/store_events.go`, `engine/compaction.go`, `engine/lifecycle.go` only if the step needs it, `engine/replay_frontier_test.go`, the tests of 5a to 5d (and the fixture), `cmd/cleat-worker/a_dag_run_reports_every_task_on_a_real_worker_test.go`, `docs/design/replay-step-dispatcher.md`, `docs/reference/sdk-api.md`, the comment in `cleat/dagrun/dagrun.go`, `scripts/skip-ledger.d/` fragments, and one `changelog.d/cleat-4691-cancel-poll-replay.md` fragment.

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

