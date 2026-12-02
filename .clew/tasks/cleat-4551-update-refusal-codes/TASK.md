cleat#4551: both refusals of an update to a finished run carry a stable code and the run's terminal status

An update sent to a run that has finished is refused with prose only, and an update still pending when a run finishes is rejected with prose only, so an application matches the error text by substring and breaks when a message is reworded. This task adds a stable code and the terminal status to both. Item 2 of the issue is undecided and is not part of it.

## For this task

**Serial hold, first line: this change edits `cmd/cleat-worker/setup.go` and `cmd/cleat-worker/server.go`. It must not run beside another task that edits `setup.go` or `rotating_claim.go`. If you find another open pull request that changes either file when you start, stop and say so in your result.**

**Deliverable: one PR to `develop`** (`Refs #4551`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4551" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **Both refusals of an update to a finished run carry a stable machine-readable code and the run's terminal status, so that a client branches on a field and not on the text of an error.** Read the issue #4551 and the maintainer's decision comment on it first. **Only item 1 of the issue's proposal is decided and in this task. Item 2 (a definition-declared, read-only "after completion" handler) is NOT decided: do not build, prototype, name or hint at it in the code or the documentation.**

**The two refusals (READ at `develop` 7812f17e; the line numbers may have moved: confirm each at your head and say in the PR what differs):**
1. **An update sent to a run that has already finished.** `cmd/cleat-worker/server.go`, the update admission check, the `isTerminalStatus(wf.Status)` branch: `409` with `{"error": "workflow is <status> and cannot accept updates; it has no future segment to deliver one in"}`. It is refused at admission, before any handler.
2. **An update still pending when the run finishes.** `cmd/cleat-worker/setup.go`, `failStrandedUpdates`: it rejects each pending update's promise with the reason `workflow <id> reached terminal status "<status>" with this update still pending, so it can never be handled`. **Whether and how this reaches a client is NOT yet established: READ it.** The client holds an update's promise; find what a client then reads (the promise's rejected state and its fields) and where the reason string appears (`RejectPromise`, the promise routes, the SDK clients). **If a client sees the reason only as free text in a promise's error, say so, and decide where a code goes by following how other rejected promises carry structured information, if any do.** Do not assume this one is an HTTP reply.
Both texts are matched today by substring, by an application that consumes them (`"cannot accept updates"` and `"reached terminal status"`). **Keep both messages' wording unchanged** so that application keeps working while it moves to the new field. Do not edit that application.

**The convention to follow, READ:** the worker's error bodies use `error` for the prose and, where a machine code exists, `detail` for the stable code (for example `idempotency_key_input_mismatch`, `update_already_pending`, `schedule_exists`), and at least one refusal already adds a `status` field next to a `detail` (`workflow_not_open`, in the signal path: read it, `server.go` near line 443 at 7812f17e, and say whether a signal and an update to a finished run are the same situation and whether its code and shape should be reused). **Follow the convention and say in the PR body that you did, with the three lines you read. Use `detail`, not a new field name, unless you find a reason; if you find one, say so.** The two code names (the issue proposes `run_terminal` and `update_stranded_at_completion`) are proposals: **check each against the existing codes (the style, the tense, the neighbours) and either keep it or change it with the reason.** The `status` field is the run's terminal status as a string (`done`, `failed`, and so on: read `isTerminalStatus` for the set and how `wf.Status` prints); **say what it is for each terminal status the code can meet.**

**What to build:**
1. Refusal 1: the same `409`, the same `error` text, plus `detail` (the stable code) and `status` (the run's terminal status).
2. Refusal 2: the structured code and the terminal status wherever the promise's rejection is read by a client, by the convention you found. **If the promise carries only a string, the smallest honest change is a stable, documented prefix or a structured field if the promise has a place for one: choose by reading, say which, and show a test that a client reading the promise gets the code.** If that needs a change in a store, a migration or an SDK, **stop at the engine and the worker and say so under "Not done"; do not add a column.**
3. **Docs:** the reference page for updates and the error codes (find where `update_already_pending` and `workflow_not_open` are documented: `docs/reference/`), with both new codes, their `status` values, and one example of a client branching on `detail`. **State that the prose may change and the code will not.** One changelog fragment, `section: changed`.

**The tests (write each, then falsify each: remove the change or apply the stated mutant, watch it go red, read why):**
- **Refusal 1:** an update to a run in each terminal status the code can meet (at least `done` and `failed`; read the set): `409`, the unchanged `error` text, `detail` equals the code, `status` equals that status. **Known-positive first: the same request on `develop` returns no `detail`.** Mutant: drop the `detail` field. A second mutant: send the wrong `status`.
- **Refusal 2:** a run with an update pending is completed (or failed); the update's promise is rejected, and what a client reads carries the code and the terminal status. Mutant: drop the code from the rejection.
- **The race window the code comment describes** (a run finishing between the admission check and the insert) is covered by refusal 2: **say in the PR body which of the two a test reaches.**
- **Wording kept:** a test pins that both messages still contain the two substrings the consuming application matches.
- A test over every dialect only if the behaviour is dialect-dependent: READ and say; the check and the stranded-update path use the `WorkflowStore` interface, so expect none. **If a new test is dialect-bound, run it once per dialect with only that DSN set, read the skip names, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit; MySQL and SQL Server run in the pull request's CI jobs, with each job's line and skip names quoted.**

**Before the first push:** the whole-package runs of `cmd/cleat-worker` and `engine` with no DSN set (0 failures, 0 package failures, 0 `build failed`), the tree-scanning guards (`scripts/check-skips.sh`, the fixture tests), the pinned lint, `scripts/check-plan-references.py`.

**What the PR body must say:** the two refusals with `file:line` and how a client reads each; the convention lines you read; the two codes and why; what is not done; and **that item 2 of the issue is not part of this change.**

**NOT in this change (each named in the PR body as not done):** the definition-declared "after completion" handler (item 2: undecided); changing either message's wording; the consuming application; any other refusal (signals, queries) beyond reading the neighbouring one for the convention; a store, migration or SDK change.

**Which files:** `cmd/cleat-worker/server.go` and `setup.go` (only the two refusals and what they need), the new tests, the reference page, one changelog fragment, `scripts/skip-ledger.d/` fragments if needed.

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

