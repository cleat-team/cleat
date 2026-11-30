cleat#4460: check-negated-closing-references.sh: an empty oids read exits 1 (the finding status) with no message

Fix cleat#4460, as the issue below describes. It is copied here as it stood when this task was written. It is a small change to a CI guard script and its tests: no product code, no database.

## The issue: #4460, check-negated-closing-references.sh: an empty oids read exits 1 (the finding status) with no message

Found by a reviewer in review of #4458 (non-blocking there; filed so it is not lost). The wrapper is `scripts/check-negated-closing-references.sh`.

After #4458, the wrapper reads the PR's base and head oids with:

    read -r base_oid head_oid < "$work_dir/oids" || [ -n "${head_oid-}" ]
    [ -n "${base_oid-}" ] && [ -n "${head_oid-}" ] || unmeasured "gh returned no base and head commit ..."

Under `set -e`, an **empty** `oids` file makes `read` fail and `[ -n "" ]` fail, so the script **exits 1 with no message**, and the `unmeasured` call on the next line is never reached. **1 is this guard's FINDING status**; "I could not look" is 2. That is the collapse the guard's three-way split exists to prevent, arriving through a `read`. Review2 measured: empty file gives rc 1; no trailing newline gives 0; a normal file gives 0.

It fails closed and needs `gh` to succeed while printing nothing, so it is close to unreachable. The fix is `|| true` on the `read` line, so the existing `unmeasured` check is reached, plus a self-test case whose stub prints nothing for `baseRefOid,headRefOid`, asserting rc 2 and the `UNMEASURED:` text (and a known positive: it must fail on the current line).

Filed by a maintainer, who wrote the line; deferred from #4458 because a push would have reset that PR's gate while the 0.6.0 re-cut waits on it.


## For this task

- **Fix `scripts/check-negated-closing-references.sh`** as the issue says: the `read` of the two commit ids must not make the script exit 1 on an empty file. Reach the existing `unmeasured` check instead (status 2, the `UNMEASURED:` text), so "I could not look" is never reported as a finding (status 1). Read the guard's status convention first: 0 clean, 1 finding, 2 could not look.
- **Reproduce first, with the issue's three input shapes** (an empty file, a file with no trailing newline, a normal file) and show their statuses before the change: the empty one exits 1 with no message, the other two exit 0.
- **Add a self-test case** whose `gh` stub prints nothing for the base and head ids, and assert status 2 and the `UNMEASURED:` text. **It is a known-positive:** show it failing on today's line and passing after the fix. Keep the other two shapes in the test so the fix cannot regress them.
- Do not change the behaviour for the other inputs, and do not touch `scripts/check-code-span-closing-keywords.sh` (its own fix has just merged, #4459).
- The PR body has `Closes #4460`.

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
