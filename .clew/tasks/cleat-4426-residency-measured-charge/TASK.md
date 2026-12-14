cleat#4426: charge a held core module by its measured memory at park, not the per-language table

**Scope, first line: the residency set's charge for core modules — measure and pin, do not change the eviction policy.**

## Why this task exists

#4377 charged every language by its per-language table figure because `ResidentRunInfo` is built at claim time, before the guest has run. For Go the table says 24 MiB; a guest that holds nothing costs ~1.55 MiB and a worker with a 410 MiB budget holds ~17 runs where it could hold ~100 small ones. The error is safe (fewer held) but large.

## For this task

1. At the sleep and `await_signals` host calls the guest's `memory` export is in hand (`caller.GetExport("memory")`); pass the size at park through the **park request** (not `ResidentRunInfo`) so a core module is charged its actual linear-memory size plus the 1 MiB store+session allowance. Memory never shrinks, so the size at park is the high-water mark so far — say so in the comment.
2. Components (Python, C#) keep the table figure for the reason the issue gives; TypeScript is not admitted today and stays out.
3. Pin it: a test with a known-positive guest that holds ~16 MiB of live data parks and is charged within 1 MiB of its measured size, while a guest holding nothing is charged ~1.55 MiB, not 24 MiB. Prove the sum of actual sizes tracks the process's Pss for held Go runs (the issue's measurement ask).

## Not for this task

- The eviction policy (#4425).
- Adding TypeScript to residency.

## Acceptance

- `Refs #4426`. A changelog fragment (operator-visible capacity effect) or `no-changelog: measurement only` with the reason.
- The body carries: the size's source and when it is read; the tests and their red-before; the Pss measurement at a stated run count; Deviations (or "none"); Not done.

CONTRACT.md is binding and wins where this file and it disagree.
