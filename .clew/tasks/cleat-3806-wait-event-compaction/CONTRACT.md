# Contract: cleat#3806 — compaction under a long wait, then a contained fix or a proposal

The base is current `develop`. The PR targets `develop`.

## Files

- The measurement and, only under step 3, `engine/wait_for_event.go` (or the config that sets its re-check) plus its test.
- **Not**: `DefaultMaxQuotaEvents`, compaction's own defaults, the SDKs, the typed wrappers.

## The measurement

- Real worker, PostgreSQL, a no-event `WaitForEvent` long enough to cross at least three compaction cycles at the default threshold. Report `event_history` rows by kind and the run's `event_count` before and after each cycle, and whether the quota still reaches 50,000 at the measured rate.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the counts against the measurement's stated command and the fix's wake-latency claim against the poll it replaces.

## Other

- **`Refs #3806`** on its own line. READY, not a draft.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
