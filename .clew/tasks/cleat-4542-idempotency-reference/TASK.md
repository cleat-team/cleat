cleat#4542: the reference says what start idempotency compares (the whole canonicalised input)

The reference page says only that a key reused with a different payload is refused. It does not say that the whole input is compared, so a field the application generates per call makes every retry a different request. The guide already says so; this task makes the reference say it too. Documentation only.

## For this task

**Deliverable: one small docs-only PR to `develop`** (`Refs #4542`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4542" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **`docs/reference/workflow-lifecycle.md` states what a start's `Idempotency-Key` compares, with the case the issue measured as the example, and points to the guide.** The feature the issue proposes (a caller-chosen fingerprint header, or a list of input keys the digest covers) is a design, not part of this task, and the issue stays open.

**Read first:** issue #4542; `docs/how-to/design-an-application-on-cleat.md`, the section "Start idempotency: what is compared" (it already gives the rule and the code reading: **do not repeat it, link it**); `engine/idempotency_input_digest.go` (`IdempotencyInputDigest`, `checkIdempotencyInput`); `docs/reference/workflow-lifecycle.md` around "Two things this deliberately does not change" (the sentence "A key reused with a different payload is still refused") and the passage on a concurrent retry ("Case b", it blocks on the key's unique index); and `cmd/cleat-worker/server.go` where the mismatch is answered (the issue cites line 1359 on an older branch: find it).

**What to write** (one paragraph, or two short ones, in the reference at the place that says a different payload is refused; **no other file but the changelog fragment**):
1. **What is compared.** The whole start input, after it is decoded and encoded again (say it in one sentence and link the guide section for the detail). **A field the application generates per call (a request id, a submission time) makes a legitimate retry a different request**, and it is refused with `409 idempotency_key_input_mismatch`. Use the issue's example. **Each sentence is READ from the code at your head, with the function name; copy no figure the code does not show.** The error body in the issue shows two digests: say whether the response carries them today (READ), and do not promise their format.
2. **What to do about it:** one sentence, a link to the guide's rule (keep generated fields out of the input, derive ids from the run id). Do not describe the proposed header as a feature.
3. **The concurrent first use of one key with two different inputs.** The issue measured one `201` and one `409` (not a replay). The reference's "Case b" covers a concurrent retry of the SAME request. **READ the code path (the insert that blocks on the unique index, then what the blocked request does with the winner's stored digest) and look for an existing test that shows two concurrent first uses with different inputs** (search `engine/` and `cmd/cleat-worker/` for the idempotency tests). **If the code and a test show the outcome, state it, naming the test. If only the code shows it, say "READ in `<function>`, no test demonstrates it". If neither shows it, write nothing about it in the reference and say in the PR body that it is UNMEASURED and what would settle it** (a test of two concurrent starts with different inputs, which is not this task).
4. **One changelog fragment**, `section: changed` or the section `changelog.d/README.md` gives for a documentation-only change (READ it; if documentation changes need no fragment, say so and add none).

**Checks (the author runs them and the PR body quotes each printed line):** the repository's documentation checks that apply to `docs/` (READ `scripts/check-doc-consistency.sh` and what CI runs on a docs-only change; run those that work offline) and `scripts/check-plan-references.py`; a link check on the new link (the target heading exists in the guide at your head). **No test is written** (no code changes): say so.

**What the PR body must say:** each statement of the paragraph with its READ source (`file:line` or function); what the concurrent-first-use sentence rests on (a test, the code only, or nothing); that the guide already holds the how-to; and what is not done: the fingerprint header, the digest-keys list, and a test of the concurrent case if none exists.

**Not in this task:** any code or test change; the proposed header or digest-key list; the guide page (it is correct as merged: if you find a mistake in it, list it in the PR body, do not edit it); other pages.

**Which files:** `docs/reference/workflow-lifecycle.md` and one changelog fragment, or only the former if no fragment applies.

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

