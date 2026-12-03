cleat#4549: document the _FILE forms of the secret master-key variables in the secrets how-to

The secrets how-to documents only the inline environment form of the master key. The `_FILE` forms work and are described in code comments only. This task documents them, and nothing else.

## For this task

**Serial hold, first line: this task edits `docs/how-to/use-secrets.md` and one changelog fragment only. It conflicts with no code task. If you find another open pull request that edits `docs/how-to/use-secrets.md` when you start, stop and say so in your result.**

**Deliverable: one PR to `develop`** (`Refs #4549`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4549" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It is item 5 of cleat#4549 alone: document the `_FILE` forms in `docs/how-to/use-secrets.md`.** Items 1 to 4 of that issue (a build that needs no Go toolchain, packages, output naming, key ordering and a key file) are other work and are not in this task.

## Background (READ at `develop`; confirm each place at your head and say in the PR what differs)

`docs/how-to/use-secrets.md` gives only the environment-variable form and says the key comes "from the environment, never a flag". The `_FILE` forms exist and are described only in code comments. What the code says, to be confirmed by reading it (not copied from here):
- `engine/tenant_secrets.go`, `SecretKeyRingFromEnv` and `resolveSecretKeyInput`: four variables (`CLEAT_SECRET_MASTER_KEY`, `..._VERSION`, `..._PREVIOUS`, `..._PREVIOUS_VERSION`), each with a `_FILE` form naming a path whose content is read in place of the inline value; the content is read fresh on every call; **an inline variable and its `_FILE` form set together are refused, not resolved by precedence.**
- `cmd/cleat-worker/main.go` and `sighup_reload.go`: a SIGHUP reload re-reads the files and swaps the key ring for both the tenant secrets and the deployment secrets, with no restart; a worker started with no key may later be given one through a `_FILE` variable.
- Which other programs read the same variables (`cmd/cleatctl`: does it call `SecretKeyRingFromEnv`, or read only the inline form? READ it, and say which forms `cleatctl set-secret` and `reseal-secrets` honour).
- `docs/how-to/rotate-payload-encryption-key.md` (around line 190) already mentions the file form for the payload-encryption side: the two sets of variables must not be confused in the new text (READ both and say which is which).

## For this task

**What to do (READ each place first; commit and PUSH after each item):**
1. **In `docs/how-to/use-secrets.md`, add a section on the `_FILE` forms**, next to "From the environment, never a flag": what each of the four `_FILE` variables is; that the inline and file forms of one name are mutually exclusive and what the worker prints when both are set (READ the error text and quote it; do not paraphrase from memory); that the file's content is read fresh on each call, so a mounted secret updated by an atomic rename is picked up on SIGHUP without a restart (and what is NOT picked up: say what you READ about a key whose version or previous key changes); trailing-newline and whitespace handling of the file's content (READ `resolveSecretKeyInput` and `MasterKeyFromEnv`: say exactly what is trimmed); the permissions an operator should give the file (a recommendation, labelled as one); a short container-orchestrator example (a mounted secret file and the variable pointing at it) with no real key in it.
2. **Fix the statements the new section makes false or incomplete:** "From the environment, never a flag" stays true for the key itself; make clear that "the environment" includes a path in the environment, and say where `cleatctl` reads the key from (as READ above).
3. **One changelog fragment** (READ `changelog.d/README.md`; never edit `CHANGELOG.md`).

**Evidence.** Every statement in the new text carries its source in the PR body (the file and line READ), and **each behaviour you document that you can show without a database is shown by a command and its output in the PR body** (for example, a small `go run` or `go test` invocation of `SecretKeyRingFromEnv` with both forms set, with a throwaway key generated for the purpose and not printed: never use a real key; no container is needed). A behaviour you only READ is labelled READ. **Run the repository's doc checks (`scripts/check-doc-consistency.sh` and the markdown and link checks CI runs) before the first push**, and say what they printed.

**The time.** The implementation phase has a hard limit of 180 minutes; this task should take well under 60. **After reading, estimate in the plan and cut in this order:** item 1, then the evidence commands, then item 2, then item 3; say what you cut and mark it UNMEASURED in the PR.

**What the PR body must say:** what changed; the sources READ; the commands shown with their output; and **what is not done: items 1 to 4 of cleat#4549 (the Go-free Python build, package roots, output naming, the key-ordering recipe or a key file for the API key), and documentation of the payload-encryption variables beyond a cross-reference.**

**Not in this task (each named in the PR body as not done):** any code, test, flag or default; the Python build; the API key's ordering or a `--api-key-file`; changes to `docs/how-to/rotate-payload-encryption-key.md` other than one cross-reference line if it is needed to keep the two sets of variables apart.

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

