# Contract: cleat#4712 (measurement) — the burst and the idle cost, with numbers

The base is current `develop`. The PR targets `develop`.

## Files

- A bench or a measurement note; the design note; no production code unless the measurement is empty without it (say so and keep it behind a tag).
- **Not**: the dispatch loop's production behaviour, `--idle-pass-period`'s default, the scheduler.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- A database for the run is created and removed by the harness; leave none behind, and name containers with `$$` + `date +%s`, never `$RANDOM` (cleat#5018's review).

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks each number against its stated source and each estimate the body says it confirms or refutes.

## Other

- **`Refs #4712`** on its own line. READY, not a draft.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
