cleat#4459: check-code-span-closing-keywords.sh passes the PR body in an env var, so a large multibyte body could crash it (like #4457)

Fix cleat#4459, as the issue below describes. It is copied here as it stood when this task was written. It is a small change to a CI guard script and its tests: no product code, no database.

## The issue: #4459, check-code-span-closing-keywords.sh passes the PR body in an env var, so a large multibyte body could crash it (like #4457)

`scripts/check-code-span-closing-keywords.sh` passes the PR body in an environment variable. GitHub caps a body at 65,536 characters, so a mostly multibyte body could exceed Linux's 131,072-byte per-string limit, and the guard would crash with "Argument list too long" (exit 126) instead of checking. This is the pattern #4458 removed from `check-negated-closing-references.sh`. Not reproduced. Found by a maintainer while fixing #4457.

**Fix:** pass the body through a file, and report UNMEASURED (status 2) if it can't be read. Test with a body above 131,072 bytes.


## For this task

- **Fix `scripts/check-code-span-closing-keywords.sh`** as the issue says: pass the PR body to its Python half through a file, not an environment variable, and report UNMEASURED (status 2) if the file cannot be written or read. Read the guard's own status convention first (0 clean, 1 finding, 2 could not look) and keep it: an empty or unreadable input must be 2, never 1 and never 0.
- **Follow the pattern of #4458**, which did this for `scripts/check-negated-closing-references.sh`. Read that PR and the script it produced before you write anything. Reuse its approach where it fits, and say where you deliberately differ.
- **Reproduce first.** Show today's script failing with `Argument list too long` (exit 126) on a body above 131,072 bytes of multibyte text (GitHub caps a body at 65,536 characters, so most-multibyte text can exceed the per-string limit). If you cannot reproduce it on this machine, say so and show the closest measurement you can, labelled; the issue says it was not reproduced.
- **Add a test with a body above 131,072 bytes** that the script handles and checks (a finding in such a body is reported with status 1, a clean one with 0). Add a case for an unreadable input that returns status 2 with the `UNMEASURED:` text. **Mutate it:** put the environment-variable route back and see the large-body test go red for that reason, and say which test.
- Do not change `scripts/check-negated-closing-references.sh`: its sibling bug (an empty read) is a separate issue, #4460.
- The PR body has `Closes #4459`.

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
