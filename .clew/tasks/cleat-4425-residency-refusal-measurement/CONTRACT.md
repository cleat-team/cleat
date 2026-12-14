# Contract: cleat#4425 (measurement) — the memory refusal's real frequency

The base is current `develop`. The PR targets `develop`.

## Files

- The measurement harness or a new bench file under its existing tag, the design note, and at most one metric-description change if the measurement shows a label is misleading.
- **Not**: the eviction path, the budget defaults, the scheduler, `engine/resident.go`'s policy.

## Acceptance of the measurement

- State N, the budget, the workload, and the window. A refuse-rate of zero must say what load would have to exist to see one.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the numbers against the stated source and the memo's recommendation against the measurement.

## Other

- **`Refs #4425`** on its own line. READY, not a draft.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
