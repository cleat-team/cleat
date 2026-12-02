cleat#4696: an app-design guide, an agent skill, and a check that keeps them in sync (part 1)

Cleat 0.7.0 changes the APIs that application authors depend on, and the patterns for using them are not written down in one place. This task writes the guide and an agent skill that is a thin layer over it, and adds a check so that neither goes stale unnoticed. It is documentation, a skill and a check script: no engine change.

## For this task

**Deliverable: one PR to `develop`** (`Refs #4696`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4696" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **Part 1 of the issue: an application-design guide, an agent skill that is a thin layer over it, and a check that fails when the skill or the guide names a link, a file or a symbol that does not exist.** No engine, store, API or SDK change.

**Read first, in this order:** the issue #4696 (the three parts, "Done when", "Not in scope", "Open questions"); the existing guide `docs/how-to/model-a-long-lived-entity.md` (cleat#4520: the base this guide builds on and does not repeat); `docs/index.md`; `tiers.yaml`'s header and its entries (**the guide and the skill must not claim support that `tiers.yaml` does not grant**); `docs/design/change-feed.md` (a design that says nothing in it was measured); and the existing doc checks (`scripts/check-doc-consistency.sh`, `scripts/check-plan-references.py`, `scripts/build-documented-examples.sh`) and the workflow that runs them, which are the conventions your check follows.

**What to build:**
1. **The guide:** one new page, `docs/how-to/design-an-application-on-cleat.md`, linked from `docs/index.md` and from the first screen of `docs/how-to/model-a-long-lived-entity.md` (a link only: do not edit its content). It covers the decisions an application author makes, each as a short section that gives a rule, says why, and links the place in the reference or the how-to where the mechanism is already documented (do not copy it):
   - **One run per business object, or per step.** What a run owns, and what the application's own tables own.
   - **Reads.** Lists, detail reads, query state, and what each costs in calls and latency. **The change feed is NOT available yet** (its implementation is in progress under #4553): write this subsection as a short stub that links `docs/design/change-feed.md`, says in plain words that the feed is a design and not a feature of this release, and describes nothing as shipped. A later PR fills it in once the feed has merged.
   - **Writes.** Updates versus signals; idempotency keys, and what start-idempotency compares (#4542: read the code and the tests for the exact rule, and quote it); waiting for an update's result.
   - **Time.** Timers, deadlines, and an escalation that meets a human action.
   - **Failure.** What is safe to retry, what a replay does, and how to test a kill (link the existing testing guide).
   - **Upgrading open runs.** If the repository documents a tested pattern for this, summarise it with the link. **If it does not, write the heading, say that the pattern is not yet documented and which issue to read, and stop: do not invent one.**
   - **Anti-patterns.** Each with the cost it has. **Every claim of a cost, a limit or a latency cites a test, a benchmark or an issue that exists (the name or number is grep-able at your head), and quotes the figure with the unit and the conditions it was measured under.** A cost that has no such source is written as UNMEASURED, with no number.
2. **The skill:** a directory in this repository, `skills/cleat-app-design/` unless you find a convention here that says otherwise (**say in the PR why you chose the place; the issue leaves it to you**), with a `SKILL.md` (front matter with a name and a one-sentence description, then decision rules, the patterns, the anti-patterns and a checklist, each a link into the guide) and **a starter template for each Tier 1 SDK that `tiers.yaml` lists (read which, and say so)**. A template builds or compiles with the toolchain the repository pins and is run only as far as that goes (no database, no container). **The skill must not hold a fact the guide does not hold.** It states which cleat version it describes. **How an agent tool finds it** (copy into a project's own skills directory, or another way) is written in the guide's last section, as steps you ran, not as a guess.
3. **The check:** one script following the conventions of the existing doc checks, that fails when (a) a relative link in the guide or the skill does not resolve, (b) a file path the skill names does not exist, (c) a symbol or test name the guide or the skill names in backticks as code does not occur in the tree, or (d) the skill's stated version does not equal the version the repository says it is at (**find how the repository stamps its version; if there is no single source, say so in the PR and stop at checks (a) to (c)**). The check has its own tests: a known-good fixture passes, and **each of (a) to (d) has a fixture that makes it fail for that reason, and a mutant of the script that skips that rule turns its test red** (shown in the PR body). **The check is wired in WITHOUT a workflow edit** (the agent's token cannot push a change under `.github/workflows/`): an existing script that CI already runs calls it (`scripts/check-doc-consistency.sh` is the likely one; **read the workflow, choose the existing script that fits best, and say in the PR which one and the `ci.yml` line that runs it**). **A new workflow step and a required status are a maintainer's, both: the PR body says so and does not ask for either as part of the change.**

**What the PR body must say, in addition to the labels:**
- **The sources of every cost in the guide**, as a table: the claim, the figure, the test, benchmark or issue, and whether you read it (READ) or ran it (MEASURED). **A figure you did not read from its source is not in the guide.**
- **What is a stub or missing, and why:** the change-feed subsection (waits for #4553), the upgrade pattern if the repository has none, any SDK you did not include a template for.
- **What the guide does not claim:** that an agent given only the documentation and the skill can build an application (that is the issue's later exercise, run by a maintainer, and is not in this PR).
- **The two "Open questions" of the issue you decided,** with your reason: where the skill lives, and its format.

**Out of scope:**
- the design exercises of the issue ("re-run from the spec by an agent", "a second, different exercise"): maintainers run them, on a harness that is not in this PR;
- the change-feed subsection beyond the stub, and any claim about the feed's behaviour;
- any new API, flag or SDK function; where the guide finds a pattern that needs one, say so in the PR body and file nothing;
- `CLAUDE.md`, `tiers.yaml`, the release scripts, and branch protection (a maintainer's);
- a new workflow step or a required status (a maintainer's, both: the PR says so);
- running unmodified third-party framework code on cleat. (The issue's question whether the re-run exercise is a release gate or a report is decided: a report. The PR may say so in one line, and no more.)

**Which files:** `docs/how-to/design-an-application-on-cleat.md` (new), `docs/index.md` and `docs/how-to/model-a-long-lived-entity.md` (a link each), `skills/cleat-app-design/` (new, including the templates), the new check script and its tests, the edit to the existing script that calls it, and a changelog fragment only if the repository's changelog rule asks for one for a docs change.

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

