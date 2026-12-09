# Contract: cleat-4876-changelog-guard-live-body: the guard's pull_request path reads the live body and fails closed

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `.github/workflows/ci.yml` (the Lint job's changelog-fragment step), `scripts/check-changelog-fragments.py` and/or its self-test only if the new case needs a seam, one `changelog.d/` fragment only if the repo's rules count it (say which).
- **Not** any agent, service or engine code, any other guard, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. The workflow change is UNMEASURED until a PR runs it — say so.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential or secret.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; it never sleeps to "let it settle".
- A mutant is applied to your working tree only, shown red, reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: the guard's `--self-test`, the touched Python files with `python3 -m py_compile`, and the tree-scanning guards. A guard you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR that you created none.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4876` on a line of its own.** READY, not a draft.
- The body carries: the before/after of the step; the self-test output for both directions; the stale-vs-live body measurement; the mutant's red run; every cited file:line re-derived at the PR's head; the per-claim status; Deviations (or "none"); Not done; containers (none).
- **Time:** 180-minute limit; over 150 minutes, stop at plan review and say what you would cut. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4876-changelog-guard-live-body`** and nothing else. **Merge is by the agent.**
