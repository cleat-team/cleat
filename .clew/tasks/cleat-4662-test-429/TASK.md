cleat#4662: the update-state worker test no longer reads its own rate limit as an empty state

A Tier 1 test of the worker's update path reads a rate-limit refusal (HTTP 429) as an empty state, and it sends requests faster than the worker's default per-IP limit allows. This task takes the worker out of its own limit and makes the reading name a refusal. It changes one test file, with one extra test.

## For this task

**Deliverable: one test-only PR to `develop`** (`Refs #4662`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4662" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **The test `TestAResolvedUpdatePromiseMeansItsStateIsStoredOnARealWorker` stops reading a rate-limit refusal as an empty state, and its worker is no longer rate-limited by its own polling.** One file changes: `cmd/cleat-worker/a_resolved_update_promise_means_its_state_is_stored_on_a_real_worker_test.go`. No product code, no other test, no flag default.

**The measured cause (read it first):** https://github.com/cleat-team/cleat/issues/4662#issuecomment-7343593189. In a CI failure of the Tier 1 job (`rest shard 4/4`, the subtest `two updates in one wake, residency on, the default`) the failure text reads `round 5: after both updates v=""; want "2" (read again: HTTP 429 {"error":"rate limit exceeded","retry_after_ms":1000})`. So the read that returned `""` was refused by the worker API's rate limiter. It was not a stale or unstored state. **The earlier `v=""` failures (before the "read again" text existed) are UNMEASURED: they may have had another cause.** This task does not claim they did.

**What the test does (READ at `develop` 96eefcf5; confirm each line at your head and say in the PR what differs):**
- `waitSettled` polls `GET /api/workflows/<id>/promises` every 5 ms (up to 200 requests a second from one client), and the loop of 5 rounds adds a `GET .../query` read, two update posts and a signal per round, all from `127.0.0.1` to one worker.
- The worker's API limits each IP (`--rate-limit`, default 100 requests a second, and `--rate-limit-burst`, default 200: `cmd/cleat-worker/config.go`). **DERIVED, not measured: a 5 ms poll alone is over the sustained limit, so a long enough wait drains the burst and the next request is refused.** Whether that is what happened in the failing run is what you measure (below).
- `readStateKey` returns `""` for a reply it cannot decode, so a 429 body reads as an empty value. The failing assertions then say `v=""`, and the reader has to look at the "read again" text to learn it was a refusal.

**What to build. Two fixes were considered; build ONLY the first, and say in the PR why not the second:**
1. **(Built) Take the worker out of its own rate limit, and make a refusal impossible to read as a value.**
   - The test's workers are started by `updateStateEnv.start`, which builds the argument list from a fixed prefix and the caller's `extra` arguments. Add `--rate-limit` and `--rate-limit-burst` with values so high that this test's own traffic cannot reach them (pick them from the traffic you count below, with a margin of 10 times or more, and say what you picked and why). A subtest's `extra` arguments are appended after them, so a subtest can still override one.
   - Replace the decode-or-empty reading with one that keeps the status and the body. `readStateKey` stays as a thin wrapper so its other callers do not change, and the assertions that print `v=%q` print the FIRST reply's status and body, not a second read made after the failure (a second read can succeed after the first was refused, and then the message hides the cause).
2. **(Not built) Retry a refused read for `retry_after_ms`.** It makes the test wait a second on every refusal, which hides a rate-limit refusal as a pass, and adds to the wall time of a Tier 1 job that already runs near a limit. Raising the limit is deterministic and keeps the read single. Say this in the PR.

**Measure before you change anything (the PR body carries each command and its printed line):**
- Count the requests the test sends: wrap `w.do` once in the test to count requests, and the 429 replies, per subtest and per round, and print the totals at the end. Run the test **at the default limits** with a PostgreSQL DSN, `-count=20` or more, and report how many requests per second the busiest 1-second window held and how many 429s appeared (MEASURED, with the run's duration). **If you see no 429 at all in your runs, say so: the cause then stays DERIVED and the PR says the failing CI run is the only measurement of it.**
- Run it again after your change, same count, and report the 429 count (it must be 0, and the busiest window's rate must be well under your chosen limit).
- **A flake that appears one run in many cannot be shown fixed by passing a few times.** Do not write "fixed". Say what the measurement shows and what it does not.

**The test must still catch the bug it exists for (this is the part to be careful about).** The test pins cleat#4546: before that change, a read made right after the first update's promise resolved returned the previous state. **Show it still goes red against that behaviour:** read `engine/a_resolved_update_promise_means_its_handlers_state_is_stored_test.go` and the code it guards, apply the mutant that settles the promise before the handler's state is stored (the engine-level half of the same test names the place; if it does not, find the settle call in the update path and move it ahead of the state write), run the test on the changed file, and show that the first subtest fails with the read's status and body in the message, and that your change did not hide it (for example because it reads more slowly or retries). Revert the mutant and show the test green. If the mutant cannot be applied, say why, and what you did instead.

**One more test, with no database:** the new reading helper, given a stub `do` that answers `429` with the body above, reports status 429 and that body, and the assertion's failure text carries both (so a refusal is named, never an empty value). **Mutant:** make the helper drop the status again; this test must go red.

**Before the first push:** the whole-package run of `cmd/cleat-worker` with no database DSN (0 failures, 0 package failures, 0 `build failed`); the PostgreSQL run of this test once with only the PostgreSQL DSN set, reading the skip names it prints (it is written for one dialect: the repository's skip ledger applies; if a fragment is needed it goes in the same commit, and say what the guards said); the pinned lint; `scripts/check-skips.sh` and the other tree-scanning guards. The change is test-only: if the changelog check asks for a fragment or an exemption, follow the repository's rule and say what you did.

**What the PR body must say:** the cause with its MEASURED line and its source; what you counted, with commands and printed lines; which fix was built and why not the other; the mutant check; and what is UNMEASURED (the earlier failures' cause; whether the flake is gone).

**Out of scope:** any other test's limits, the rate limiter itself or its defaults, the worker API, the "read after update" behaviour (a different issue, if it exists), and any change outside the one test file.

**Which file:** `cmd/cleat-worker/a_resolved_update_promise_means_its_state_is_stored_on_a_real_worker_test.go`.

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

