cleat: CLAUDE.md rules 5 to 7 say what an implementer needs (UNMEASURED, the mutation report, container cleanup)

Edit three rules in `CLAUDE.md` so that an implementer who reads only that file knows to label an unrun claim UNMEASURED, to report a mutation check per guard, and to remove the containers it starts. Documentation only.

## For this task

**Deliverable: one PR to `develop` that edits `CLAUDE.md` (and nothing else) so that three of its "Rules every PR follows (including clew tasks)" say what an implementer needs. Documentation only: no code, no script, no workflow, no test, and no container of any kind.** The PR closes nothing (say so in words `scripts/check-closing-reference-declared.py` accepts, and **run that script with your body text**), and carries `no-changelog: documentation only` on a line of its own.

**Why.** CLAUDE.md is what every implementer obeys, including an automated one that has never seen this repository. Reading its rules 5 to 7 as such a reader, three things are missing or too weak. Each was found by reading the rules, not by a failure; the edit is small and exact.

**The three edits** (read the section first; keep each rule's number, its bold lead and its length in proportion; do not restructure the section, add a rule, or touch any other part of the 2000-line file):

1. **Rule 5 (label every claim) names `UNMEASURED`.** Today it lists "measured, derived, or read from the code". The file already defines `UNMEASURED` as the result of a check that could not establish its precondition (search the file for "UNMEASURED"; the account is in the section on checks whose precondition cannot be established). Add, in the rule's own words: a claim you did not run, and could not, is labelled **UNMEASURED**, with what would measure it; it is never reported as passing. Keep it to one or two sentences and **point at the existing section by its heading**, not by a line number. Do not redefine `UNMEASURED`; if the rule's text and that section would disagree, say so in the PR and use the section's meaning.
2. **Rule 6 (mutate every new guard) asks for the report, not only the act.** Today the author "names that test in the PR". Add: the PR body states, **per guard, the mutation made, the test that went red, and why that test and not an unrelated one** (read its failure message; a red for an unrelated reason proves nothing), and **the unmutated run is shown green after the mutant run** (the restore is proven by running, as well as by content). A guard that no test catches is stated in the PR body as a finding, not as a pass. Keep what the rule already says about a compile error not counting, and about verifying the restore by content. Read the section the rule points to, "Prove every regression test can fail", and **do not contradict it**; if it already says one of these things, point at it instead of repeating it, and say in the PR which.
3. **Rule 7 (no two concurrent test runs share one database instance) says how a container is cleaned up, in portable words.** Today it says how to start one (ephemeral ports, a fresh database per run, no `ws-cleat-*` name). Add: **check there is free disk before starting a container, remove every container you create with `docker rm -f -v` (the `-v` removes its anonymous volumes, which otherwise stay behind) on every exit path, including a failed run, and say in the PR body what you created and that each is gone.** **Do not write any machine-specific number or path** (no disk threshold in GiB, no flag-file path, no limit on how many tasks run at once): those belong to one shared machine and would be wrong or stale for every other reader. If you think a number belongs in the rule, say so in the PR body and leave it out.

**What you must not write, and why:** a per-dialect (MySQL or SQL Server) container recipe, an image tag or digest, a password, a port, or a memory setting. A recipe is a separate task that waits on a measured run; a digest copied here would be a second site that the repository's own image-pin check does not know about. If rules 5 to 7 point at the CI workflow for the images, that is a pointer, not a copy.

**Checks you run (MEASURED, with the command and the result line in the PR body):**
- `git diff --stat` shows `CLAUDE.md` only;
- the repository's documentation and plan-reference guards from the "Run these before the FIRST push" list below, and `scripts/check-closing-reference-declared.py` with your PR body;
- **a search of the repository for text that restates these three rules** (`docs/`, `CONTRIBUTING*`, the pull request template, `scripts/` messages that quote "Rules every PR follows"): list what you find in the PR body under "Other places that say this". **Edit none of them**; a maintainer decides.
- No test applies to this change: say that in the PR body in those words, instead of the "tests that fail without the change" bullet below.

**Out of scope:** any rule other than 5 to 7; the "Is this result real?" and mutation sections' detail; the per-dialect recipe; anything about how review phases work (that is a different repository's prompt); anything about the machine the agent runs on.

**Which file:** `CLAUDE.md`. No changelog fragment: `no-changelog: documentation only`.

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
- **This machine is shared.** Never run `go clean -cache`, `-modcache` or any prune. Never touch a container you did not create, and never a `ws1-*`, `ws-cleat-*` or `wt*` container. This task starts no database container; none is needed.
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

