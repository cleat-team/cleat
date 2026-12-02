cleat#4717: the change feed's fragment and consumer example say what the feed and the tests show

The change-feed read route merged with two documentation defects: its changelog fragment promises "commit order", which the design rejects, and the reference page's worked consumer example applies a `created` row without comparing `change_seq`, against the page's own rule. This task corrects both, with the example run to show it. Documentation only.

## For this task

**Deliverable: one small docs-only PR to `develop`** (`Refs #4717`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4717" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **Two documentation defects of the change-feed read route (cleat#4716, merged) are corrected, so that the changelog fragment, the reference page and its worked example agree with the code and the tests.** The issue #4717 states both; read it first.

**Read first (at your head; each line number below was read at `develop` 7812f17e and may have moved):**
- `changelog.d/4553-the-change-feed-can-be-read.md`, the sentence "gets, in commit order, each change";
- `docs/reference/change-feed.md`: the section "The consumer rule" (the Python example and the bullets under it) and its opening paragraph, which already says delivery is at least once and per run can arrive out of order;
- `docs/design/change-feed.md`: section 4 (what the feed guarantees: "no committed row is skipped for a cursor of the current epoch, and per run the projection converges to the latest change", and that none of the options delivers commit order) and section 5, "Consumer rule" (the rule for a `created` row, for any other row, and "A deleted run must not come back");
- `engine/the_change_feed_read_content_test.go`: `TestAnInvertedPairOnOneRunConvergesToTheLaterChange` and `TestTheConsumerRuleOnChangeSeq` (read each subtest: they show what a consumer is shown to do);
- how `change_seq` is assigned per run, and whether a `created` row can ever arrive with a LOWER `change_seq` than a `changed` row already seen for the same run (READ the store code that writes the feed and the inversion test: **this is the case the review found; say in the PR body what shows it, and whether the test sets up exactly it**).

**What to change:**
1. **The changelog fragment.** Replace "in commit order" by what the page and the tests show: the feed returns each change with a per-run `change_seq`, delivery is at least once, and per run the changes can arrive out of order, so a consumer applies a change by `change_seq` and not by arrival. Keep the rest of the fragment (the section, the statuses, the audit-log sentence) as it is unless a sentence in it is false by your reading; **list any other sentence you changed or found questionable in the PR body.** Do not make the fragment longer than it needs.
2. **The worked consumer example in the reference page**, so that it agrees with its own rule ("the later change wins, whatever order it arrived in") and with the design's consumer rule. **The example currently applies a `created` row with no comparison** (the line "a re-created run: applied unconditionally"). **Decide from the design section 5 and the test what is correct, and write it exactly**: a `created` row is compared by `change_seq` like any other row, EXCEPT where the design says otherwise (the case of a tombstone seen for the run: read what the design and `TestTheConsumerRuleOnChangeSeq` say about a `created` row after a deletion and about whether a deleted run's id can be created again at all; run ids are generated, so say what you READ about it). **If the example and the bullets under it need different wording to say one thing, change them together**, and check that no other page repeats the old rule (search `docs/` for "applied unconditionally", "commit order" and "unconditional").
3. **Run the example.** The Python in the page is a consumer: **write it out in a scratch file (not committed), run it against the sequences the page and the test describe (an inverted pair `change_seq` 2 then 1 for one run; a deletion then an older change; a `created` row after a deletion if your reading says that can happen) and put the sequences and the printed result in the PR body.** Python 3 only; no network. If you cannot run it, say so and why; do not write "MEASURED" for something you did not run.

**Checks (the author runs them and the PR body quotes each printed line):** the repository's documentation checks that apply to `docs/` and `changelog.d/` (READ `scripts/check-doc-consistency.sh`, `changelog.d/README.md` and what CI runs on a docs-only change; run those that work offline) and `scripts/check-plan-references.py`. **No Go test is written or changed** (no code changes): say so.

**What the PR body must say:** for each of the two defects, the line before and after and the source of the new wording (file:line or test name, READ or MEASURED); the output of the example run; any other sentence you found false or questionable, and what you did about it; and what is not done.

**Not in this task:** any change to the route, the cursor, the store, the tests, the design document, or the later slices (the sweeper, retention and `wait`); the audit-metadata and 30 s-period topics (other issues).

**Which files:** `changelog.d/4553-the-change-feed-can-be-read.md` and `docs/reference/change-feed.md`, and another page only if the search finds the old rule there.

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

