cleat#4759: record R5's measured thread rise in the held-runs benchmark note

## Why this task exists

cleat#4759 holds the post-merge measurement R5 from cleat#4684 (PR #4757,
`docs/benchmarks/held-runs-and-concurrency.md`): a held signal-wait run costs about one OS thread, still
rising at 255 held (275 threads, 558 MiB of 2 GiB, no OOM). The owner accepted R5 on 2026-12-18, recorded
that N above 256 and the memory at which the worker is killed are **not wanted**, and folded the
thread/memory-cost action into cleat#4187's residency tuning. This task makes the document's claims and
limits say exactly that, in place of the design's "about 12 per 16 held, plateauing" wording, so #4759 can
close. No new measurement and no code change.

## For this task

Read cleat#4759 (body and the 2026-12-18 owner-decision comment), the R5 row and the "Design claims" and
"What each row did not measure" sections of `docs/benchmarks/held-runs-and-concurrency.md`, and
`docs/design/resident-suspended-runs.md` §4.6 where the design baseline is stated.

- In `docs/benchmarks/held-runs-and-concurrency.md`, state the measured rise in place of the design's
  "about 12 per 16 held, plateauing" wording: about one OS thread per held run, still rising at 255 held
  (the R5 numbers: 10 / 35 / 84.5 / 275 threads at 0 / 16 / 64 / 255 held; 558 MiB of 2 GiB, no OOM), while
  keeping the row's criterion result (first arm 25 vs 24 failed; second arm passed) and the existing
  measured/derived labels accurate.
- Under "What each row did not measure", record that N above 256 and the memory at which the worker is
  killed are **not wanted** (owner, 2026-12-18), and that the thread/memory-cost action is folded into
  cleat#4187's residency tuning (resident-count limit and memory budget), not a default change here.
- Change nothing else: no new rows, no re-measurement, no design or code changes, no claim beyond R5 and
  the owner decisions.
- **Not:** code, defaults, #4187's benchmark, the design document.

## Acceptance

- `Refs #4759` and `Closes #4759` on own lines; READY PR; body with summary, the exact wording changed and
  why, verification (docs consistency guard if it scans docs/benchmarks), Deviations (or none), Not done;
  changelog per repo policy (or `no-changelog: measurement` as the prior measurement PR used); trailers
  contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
