# Contract: cleat#4759 — record R5's measured thread rise in the held-runs benchmark note

serial-after: cleat-4187-latency-benchmark

The base is current `develop`. The PR targets `develop`. Read cleat#4759 (body + the 2026-12-18 owner
decisions), `docs/benchmarks/held-runs-and-concurrency.md` (R5 row, "Design claims", "What each row did not
measure") and `docs/design/resident-suspended-runs.md` §4.6 before planning.

## Scope

- Update `docs/benchmarks/held-runs-and-concurrency.md`: state the measured rise (~1 OS thread per held
  run, still rising at 255; 10/35/84.5/275 threads at 0/16/64/255; 558 MiB of 2 GiB, no OOM) in place of
  the design's "about 12 per 16 held, plateauing" wording, keeping the two-arm criterion result and labels.
- Record in "What each row did not measure" that N above 256 and the kill-point memory are **not wanted**
  (owner 2026-12-18) and the thread/memory-cost action is folded into #4187's residency tuning.
- Documentation only: no code, defaults, measurements, design-doc edits.
- **Not:** #4187's benchmark, code/default changes, the design document.

## Files

`docs/benchmarks/held-runs-and-concurrency.md`.

## Tests and safety

- Run the repo's docs-consistency / tree-scanning guards that cover `docs/benchmarks/` and the guards a
  docs-only PR triggers; report any check UNMEASURED with reason. No DB or guest runs needed.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not
  create; never print/copy credentials.
- Reviewers read: the wording matches R5 and the owner decisions; nothing beyond the two edits changed.

## Other

- `Refs #4759`, `Closes #4759` on own lines; READY PR; body with summary, verification, Deviations (or
  none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by
  the agent.
