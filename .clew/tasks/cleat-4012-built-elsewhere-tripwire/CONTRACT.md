# Contract: cleat-4012-built-elsewhere-tripwire: a BUILT ELSEWHERE skip must be checkable

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `scripts/build-documented-examples.sh` and its tests/self-test; one `changelog.d/` fragment only if the rules count a script change (say which).
- **Not** any workflow file, the examples themselves, other scripts, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; it never sleeps to "let it settle".
- A mutant is applied to your working tree only, shown red, reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: the script's self-test (or a bounded run against a synthetic tree), `bash -n` on it, and the tree-scanning guards. A guard you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR that you created none.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4012` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: each entry's claim and its tripwire; the synthetic-tree case proving the tripwire fires; the summary's new distinction; what this job cannot verify and how the output says so; every cited file:line re-derived; the per-claim status; Deviations (or "none"); Not done; containers (none).
- **Time:** 180-minute limit; over 150 minutes, stop at plan review and say what you would cut. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4012-built-elsewhere-tripwire`** and nothing else. **Merge is by the agent.**
