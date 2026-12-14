# Contract: cleat#4426 — a held core module is charged its measured size at park

The base is current `develop`. The PR targets `develop`.

## Files

- The park path: the host calls that park (`await_signals`/sleep), the park request and the residency set's charge accounting, the per-language table's use for components only, and their tests.
- **Not**: the eviction policy (#4425), the budget's configuration or defaults, component charging, TypeScript admission, or the scheduler.

## Proof

- A guest holding ~16 MiB of live data is charged within 1 MiB of its actual size at park.
- A guest holding nothing is charged on the order of 1.55 MiB, not the 24 MiB table figure.
- The sum of charges tracks the worker's `Pss` for held Go runs at a stated count (the issue's own measurement).
- Every existing residency test that pins a table figure for Go is updated with the reason, not deleted.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- A memory measurement that allocates hundreds of MiB must be bounded (the issue's known-positive is 16 MiB live, 256 MiB churn in the earlier fit) — do not run it unbounded beside the dogfood agents.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks where the size is read (the guest export, at park, not at claim), that the request carries it, and that the table still governs only components.

## Other

- **`Refs #4426`** on its own line. READY, not a draft.
- The body carries: the source and timing of the size; the tests and red-before; the Pss measurement; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
