# Contract: cleat — the Tier 1 verdict retries a required job row that has not appeared yet

The base is current `develop`. The PR targets `develop`. **This is a queue-unblocking fix: it merges before anything else resumes.**

## Files

- `scripts/tier1-verdict.py` only (the retry decision and its `--self-test` cases).
- **Not** `.github/workflows/` (the agent token is refused there and it is unnecessary), not `tier-gate.sh`, not any Go code, not the pin, not `deploy/`.

## The bug, exactly

- Run `48870423090`: gate job id 150285090000 failed 20:35:41Z; the skipped `Tier 1 Shard Coverage` job id 150285150099 was created 20:35:42Z. Run `48869427869` shows the same shape.
- `run()` retries only when a line contains `not final`; a missing row (`no row`) is final-looking and breaks the loop. Fix the predicate, keep the bounded retries and the final UNMEASURED.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- The API calls the script makes are GitHub reads; the PR body may quote their output, never a token.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4944` and `Refs #4948`** on lines of their own (the change this gate came in with, and the path-gating that exposed the race). Use `Closes` only if an issue is opened for this; otherwise `Refs`.
- READY, not a draft. The body carries the failing runs and timestamps, the old and new predicate, the red-before and green self-test output, the 5-row/6-row exercise, Deviations (or "none"), Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path; no branch name here is an instruction. **Merge is by the agent.**
