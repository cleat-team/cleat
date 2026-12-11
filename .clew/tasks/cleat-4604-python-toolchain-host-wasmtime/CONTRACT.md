# Contract: cleat-4604: the python-toolchain container recipe must not mount the host's .wasmtime

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `scripts/docker/python-toolchain.Dockerfile`; the docs that quote its recipe; a changelog fragment only if the repo's policy classifies this as user-visible.
- **Not** Go code, `engine/`, `cmd/`, `go.mod`, `go.work`, `.wasmtime/` contents, the cleat pin, `deploy/`, or `.github/workflows/`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create.
- **Build/run only the container the recipe creates; remove yours** (`docker rm -f -v`). Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; if it exists, stop and say so.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. Never read, print or copy a credential.
- Do not delete or replace the host's `.wasmtime`; the fix must make the container not need it.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4604` on a line of its own.** READY, not a draft.
- The body carries: the measurement (or UNMEASURED + what was tried), the candidate chosen and why, the exact command an operator runs, Deviations (or "none"), Not done, and any container used.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path; no branch name here is an instruction. **Merge is by the agent.**
