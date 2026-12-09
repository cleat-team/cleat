# Contract: cleat-4673-py-toolchain-xz: cleat#4673: xz-utils in the Python toolchain image

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `scripts/docker/python-toolchain.Dockerfile` (the apt-get list and, if it changes, the tag comment); one `changelog.d/` fragment or an explicit `none`.
- **Not** other packages, the archive script's tool list, any workflow, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, `docker system prune`, or any cache prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **Any container you start for the proof is named, publishes to an ephemeral host port if it publishes, and is removed with `docker rm -f -v` on every exit path**; state what you created and that each is gone.
- Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `docker build` of the image (or the stated reason not), `bash -n scripts/wasmtime-archive.sh`. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4673` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the diff; the in-image proof's commands and outputs; the CI gap statement; the changelog decision; the containers statement; the per-claim status; Deviations (or "none"); Not done.
- **Time:** 90-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4673-py-toolchain-xz`** and nothing else. **Merge is by the agent.**
