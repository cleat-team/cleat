cleat#4645: The doc-comment guard cannot see a grouped const ( / var ( block lose its doc comment, and reports ok

Fix cleat#4645, as the issue below describes. It is copied here as it stood when this task was written. It is a small change to a CI guard script and its tests: no product code, no database.

## The issue: #4645, The doc-comment guard cannot see a grouped const ( / var ( block lose its doc comment, and reports ok

`scripts/check-doc-comment-reattachment.py` reports `ok` when a new declaration is inserted between a doc comment and the **grouped** `const (` or `var (` block it documents. That is exactly the move the guard exists to catch: the comment silently becomes the newcomer's doc, and the block is left with none. The same move on an ungrouped `const` is reported.

## Found on #4642

At `3bfd3a8b`, `engine/wait_for_event.go:57` adds `const awaitDivergenceErrCode byte = 1` directly under the 17-line comment that documents `const ( eventRecheckMs = 6000; eventRecheckMaxMs = 300_000 )`, with no blank line between them:

    $ go doc -u ./engine awaitDivergenceErrCode
    const awaitDivergenceErrCode byte = 1
        eventRecheckMs is the FIRST re-claim's wait, and eventRecheckMaxMs is the
        longest any later one waits. ...

    $ go doc -u ./engine eventRecheckMs
    const (
        eventRecheckMs    = 6000
        eventRecheckMaxMs = 300_000
    )                                  # no doc

    $ python3 scripts/check-doc-comment-reattachment.py 6f669d1380a48458a69fb9a01644300eb273d4a4 3bfd3a8b8aac28e8b09c69ff2fb85cca577ec2a0
    ok: no declaration lost its doc comment between 6f669d13… and HEAD

Review: https://github.com/cleat-team/cleat/pull/4642#issuecomment-7289548263

## Minimal reproduction, with a known-positive (measured 2026-11-30, guard at develop `6431126c`)

Each row is a two-commit throwaway repo with one file, `a.go`, and runs `check-doc-comment-reattachment.py <base> HEAD`:

| case | base | head | guard |
|---|---|---|---|
| **grouped `const (`** (the #4642 shape) | `// recheck is …` / `const (` `recheck = 6000` … `)` | `// recheck is …` / `// divergence is …` / `const divergence byte = 1` / blank / `const (` … `)` | **`ok`, rc 0: missed** |
| **known-positive**: the same move, ungrouped | `// recheck is …` / `const recheck = 6000` | `// recheck is …` / `// divergence is …` / `const divergence byte = 1` / blank / `const recheck = 6000` | `` `recheck` had a doc comment … and has none at HEAD ``, rc 1: **caught** |
| grouped `var (` | `// table is …` / `var (` `table = …` `)` | `// table is …` / `var other = 1` / blank / `var (` … `)` | **`ok`, rc 0: missed** |

So the detector works and the grouped form is simply outside what it parses. `DECL` matches `^(?:type|var|const)\s+(\w+)\b`, so `const (` has no name for it to capture, and the indented names inside the block don't match the `^` anchor.

## The guard already knows, and calls it the safe direction

`scripts/check-doc-comment-reattachment.py`, lines 95–97:

> A name inside a grouped `var (` / `const (` block is indented and still does not register, which is the conservative direction: untracked, never misreported.

That is true of **false positives**: an untracked block can't be misreported as having lost its doc. For this guard, though, the expensive error is the **false negative**. An untracked block is one whose doc comment can be taken by any declaration inserted above it, and the guard prints `ok`. In CLAUDE.md's terms, a check that cannot see the case reads cleanest exactly where it measured least.

**Exposure:** on `develop` `6431126c`, **139 of 329** top-level `const (` / `var (` blocks have a `//` line directly above them. Every one of those can lose its doc comment this way without the guard noticing. Re-derive with:

    python3 - <<'PY'
    import subprocess,re
    blocks=doc=0
    for f in subprocess.check_output(['git','ls-files','*.go'],text=True).split():
        L=open(f).read().split('\n')
        for i,l in enumerate(L):
            if re.match(r'^(const|var) \($',l):
                blocks+=1; doc+= i>0 and L[i-1].startswith('//')
    print(doc,'of',blocks)
    PY

## What a fix needs

- **Key a grouped block** on something stable, such as its first member's name (`const(recheck)`), so "had a doc at BASE, has none at HEAD" can be asked of it the same way it is asked of a single declaration.
- **Add a self-test arm** for each of `const (` and `var (` that plants this exact move and requires a report. The existing self-test covers an ungrouped `var` losing its doc (the #1824 case) and nothing grouped.
- **Correct the comment at lines 95–97** to say which direction the gap errs in.

Not claimed. This is filed as a reproduction, at a maintainer's request.


## For this task

- **Fix `scripts/check-doc-comment-reattachment.py`** as the issue's "What a fix needs" lists: key a grouped `const (` / `var (` block on its first member's name, so the guard asks of a block what it asks of a single declaration; add a self-test arm for each of `const (` and `var (` that plants the exact move from the issue and requires a report; correct the comment at the lines the issue names so it says which direction the gap errs in.
- **Reproduce first.** Build the issue's three throwaway cases (grouped `const (`, the ungrouped known-positive, grouped `var (`) and run the guard on each before you change anything, so the PR shows the two misses and the one catch. Then show the same three after the fix: all three reported.
- **Check the false-positive direction too.** A grouped block that really keeps its doc comment (a declaration inserted ABOVE the comment, or the comment moved along with the block) must still report ok. Add a self-test arm for it, and say what you ran.
- **Run the guard over the repository's history the way CI does** (the base and head the Lint job uses) and say what it reports, so a reviewer can see the fix does not flag the existing tree.
- The PR body has `Closes #4645`.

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
