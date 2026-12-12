# Contract: cleat#4196 — the memory monitor's third source sees workflow memory

The base is current `develop`. The PR targets `develop`.

## Files

- `cmd/cleat-worker/memory_monitor.go` and platform helper files and tests under `cmd/cleat-worker/`; `stage0-probe/` only if the measurement needs a run script change (state it).
- **Not** engine, worker run-loop semantics, `go.mod`, `.github/workflows/`, the pin, or `deploy/`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Start only what you need; remove your own containers/processes; kill by pid, never `pkill -f`.
- Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4196`** on a line of its own. READY, not a draft.
- The body carries: the parked-guest measurement (or UNMEASURED with what was tried), the source choice and why, the test red-before, the changelog fragment, Deviations (or "none"), Not done, containers used.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path. **Merge is by the agent.**
