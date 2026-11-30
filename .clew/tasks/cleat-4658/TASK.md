cleat#4658: check-closing-reference-declared.sh passes the PR body in an env var, so a large multibyte body exits 126 (third sibling of #4457, #4459)

Fix cleat#4658, as the issue below describes. It is copied here as it stood when this task was written. It is a small change to a CI guard script and its tests: no product code, no database.

## The issue: #4658, check-closing-reference-declared.sh passes the PR body in an env var, so a large multibyte body exits 126 (third sibling of #4457, #4459)

`scripts/check-closing-reference-declared.sh` still passes the PR body to its Python half through an environment variable (lines 154–156):

```sh
export PR_BODY="$pr_body"
export CLOSING_ISSUES="$closing_issues"
exec python3 "$(dirname "$0")/check-closing-reference-declared.py"
```

#4652 (cleat#4459) removed this pattern from `check-code-span-closing-keywords.sh`, and #4458 (cleat#4457) removed it from the negated-closing-reference guard. This is the third sibling with the same shape, and it was found in a post-merge read of #4652. Linux caps one environment string at 131,072 bytes, and GitHub allows a body of 65,536 characters, which is more than that when most of the characters are multibyte.

## Measured, 2026-11-30 (Linux, `python:3.12-slim`, script at develop `175318dd`)

**The mechanism.** Exporting a 150,000-byte `PR_BODY` (50,000 × U+4E2D) makes the next `python3` fail to start: `Argument list too long`, rc **126**. A 30,000-byte control starts normally.

**The script itself, driven end to end through a stub `gh`.** The stub returns a non-bot author, `[]` for the closing references, and the body from a file:

| body | bytes | rc | what the check prints |
|---|---|---|---|
| `Small body.\nCloses nothing.\n` | 28 | **0** | `OK: no linked issue, but the body explicitly says this PR closes none.` |
| 50,000 × `中` + `\nCloses nothing.\n` | 150,017 | **126** | `line 156: /usr/bin/dirname: Argument list too long`<br>`line 156: /usr/local/bin/python3: Argument list too long` |

Both bodies carry the same correct declaration. On the large one, the check never runs, and it exits 126, which is **none of its statuses** (0 OK, 1 finding, 2 UNMEASURED). The red therefore reads like a finding about the PR when it is a failure of the check.

Repro: put the script and its `.py` in a directory, put a `gh` stub on `PATH` that answers `--json author|body|closingIssuesReferences`, and run `PR_NUMBER=1 REPO=owner/repo bash scripts/check-closing-reference-declared.sh` with each body, in any Linux container. macOS has no per-string cap and passes either way.

## Read, not driven

- The other path: a large body arriving through a real `gh pr view`. The stub stands in for it, and the failure is at the `export` + `exec`, after `gh` has returned, so the source of the body should not matter. That is an inference.

## Severity

`Closing Reference Declared` is **advisory**: it is not among `develop`'s required status checks (`gh api repos/cleat-team/cleat/branches/develop/protection --jq '.required_status_checks.contexts[]' | grep -ci 'closing reference declared'` gives 0). The harm is a red advisory check, on a very large, mostly multibyte body, whose message is about `argv` and not about the PR. It never blocks a merge.

## Fix (the sibling's shape)

Do what #4652 did: write the body and the closing references to files in a `mktemp -d` work dir, pass `PR_BODY_FILE` / `CLOSING_ISSUES_FILE`, let the `.py` read them (keeping the env form for hand use), and map any status that is not 0/1/2 to 2 with an `UNMEASURED:` line. A self-test arm with a body over 131,072 bytes discriminates the old route on Linux only, which is where CI runs.

Filed by a reviewer at a maintainer's request. Not claimed.


## For this task

- **Fix `scripts/check-closing-reference-declared.sh`** as the issue says: write the body and the closing references to files in a `mktemp -d` work dir, pass them to the Python half as `PR_BODY_FILE` and `CLOSING_ISSUES_FILE` (the Python half keeps reading the environment form for hand use), remove the work dir on every exit, and map any status that is not 0, 1 or 2 to 2 with an `UNMEASURED:` line. Read the guard's status convention first: 0 OK, 1 finding, 2 could not look.
- **Follow the pattern of #4652 (cleat#4459) and #4458.** Read both PRs and the scripts they produced before you write anything. Say where you deliberately differ.
- **The bug only shows on Linux.** Linux caps one environment string at 131,072 bytes; macOS has no such cap, so on this machine a large body passes either way and a test over 131,072 bytes cannot go red here. To reproduce and to show your mutation check red, use ONE throwaway Linux container (the issue used `python:3.12-slim`): name it `wt4658-<something>`, publish no ports, mount only your own scratch directory, and remove it when you finish, also after a failure. Do not touch any other container. Check the low-disk flag first (see below).
- **Reproduce first, in that container,** with the issue's two bodies (28 bytes: rc 0; 150,017 bytes of multibyte text: rc 126, none of the check's statuses), before you change anything. Then show the same two after the fix: rc 0 for the declaration in both.
- **Add a self-test arm over 131,072 bytes** (a body that declares `Closes nothing.` must give 0; one that does not must give 1), and an unreadable-input case that gives 2 with the `UNMEASURED:` text. **Mutate it** in the container: put the environment-variable route back and see the large-body arm go red for that reason; name the test. Label which results are from Linux (measured) and which are from this machine.
- Do not change the other scripts (`check-code-span-closing-keywords.sh`, `check-negated-closing-references.sh`): their fixes are done.
- This check is advisory in CI (`Closing Reference Declared`), so the PR body must carry `Closes #4658` on a line of its own for it to pass.
- The PR body has `Closes #4658`.

## Acceptance

- What the issue asks for is done, or the PR says which part isn't, and why.
- **A mutation check for each new guard test, in the PR body.** For each test you add: break the guard in the way the test is meant to catch (revert the fix, or disable the new arm), run the test, and name the test that went red and the reason it went red. Read the failure, not just the exit code: a test that goes red for an unrelated reason (a missing file, a wrong path) proves nothing. Label each claim measured or read from the code.
- **A known-positive for each new check:** show the guard reporting the case it was written for, on the input from the issue.
- The repository's own checks that cover `scripts/` pass locally (run what `CLAUDE.md` and the Lint job run for shell and Python scripts; say which, each with its summary line). If a test you add can skip in any CI job, add its `scripts/skip-ledger.d/` fragment in the same commit.
- The PR body lists each behaviour you changed with where you confirmed it (file and function, or the command you ran), labelled measured, derived or read from the code.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the PR body has `Closes #N` with a plain hash, on a line of its own;
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled measured, derived or read from the code;
  - a change needs a `changelog.d` fragment or a `no-changelog: <reason>` line. A change to a CI guard script is not user-visible, so say that as the reason.
- **Develop only.** The PR targets `develop` and the issue's milestone is 0.7.0. Nothing in this task touches `release/v0.6.1` or any release branch.
- **Never change product code** (`engine/`, `cmd/`, `plugin/`, `plugins/`, `auth/`, `cleat/`, the SDKs' library code). This task is inside `scripts/` and its tests.
- **This machine is shared.**
  - Never run `go clean -cache`, `-modcache` or any prune.
  - Never stop or remove containers you didn't create, and never use a `ws-cleat-*` container: those belong to other work.
  - This task needs no database and no container. If you start one anyway, use an ephemeral port (`-p 127.0.0.1::5432`, read the port back), a fresh database, and remove only what you created.
- No `.github/workflows/` edit: the token can't push one.
- **Before heavy work** (a full build, a test run), check the machine's low-disk flag: if `$DISK_LOW_FLAG` is set and that file exists, don't start it. Stop, and say in your result that the machine is low on disk.
- **Before any `go` command in your worktree, run `make wasmtime-archive` once** (from cleat#4569). "reading .wasmtime/wasmtime-go/go.mod: no such file or directory" means it hasn't run.
- Commits keep their `Signed-off-by` line. Add no other trailer.
