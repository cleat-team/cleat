# Contract: cleat-4674-prepare-keeps-other-platform: cleat#4674: prepare keeps the other platform's library

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `scripts/wasmtime-archive.sh` (`prepare`, its messages, its `self_test`), one `changelog.d/` fragment or an explicit `none`.
- **Not** CI's platform choices, the archive contents, the tool checks, any workflow, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Work in a `git worktree` of your own; the reproduction's second prepare must use a checkout you may destroy, never a shared tree.
- Before the FIRST push: `bash -n scripts/wasmtime-archive.sh`, the script's `self_test`, the both-ways test. A check you did not run is UNMEASURED.
- **Any container you start is named, publishes to an ephemeral host port if it publishes, and is removed with `docker rm -f -v` on every exit path**; state what you created and that each is gone.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4674` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the chosen fix and why; the both-ways test; the mutant; the reproduction's before/after commands; the changelog decision; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4674-prepare-keeps-other-platform`** and nothing else. **Merge is by the agent.**
