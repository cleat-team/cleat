cleat#4885: rewrite docs/benchmarks/throughput.md to report the measured benchmarks (docs only)

## Why this task exists

Phase 1 of cleat#4885 is this issue: build the replacement benchmark harness, run it at small scale, and rewrite `docs/benchmarks/throughput.md` to report what was measured, with every claim labelled, and to say plainly that absolute numbers need dedicated hardware. The measurements and their documents have landed: step throughput as `docs/benchmarks/step-throughput.md` (#4920) and wake latency / parked-run capacity as `docs/benchmarks/wake-latency.md` (#4992), with harnesses under `testdata/step-throughput/` and `testdata/wake-latency/`. The rewrite of `docs/benchmarks/throughput.md` is the one remaining deliverable. Phase 2 (a run on dedicated hardware) is explicitly not this issue.

## For this task

Read cleat#4885 in full, `docs/benchmarks/throughput.md`, `docs/benchmarks/step-throughput.md` and `docs/benchmarks/wake-latency.md` (and their READMEs under testdata) before editing. Rewrite `docs/benchmarks/throughput.md` so that it:
- states plainly that the old 2026-05 laptop numbers cannot support a public performance claim and that absolute numbers need dedicated hardware (Phase 2, not done);
- summarizes what the replacement measured and points to `step-throughput.md` and `wake-latency.md` for the numbers — every number it quotes is copied from those docs with the same MEASURED/DERIVED/READ/UNMEASURED label and source pointer; invent no new numbers and run no new benchmark;
- removes or marks as superseded the old sections the replacement replaces (including the stale "What a replacement benchmark has to do" as a checklist only if kept for Phase 2), keeping only what is still true;
- leaves the document honest about limits: one shared machine, PostgreSQL 17, what each measurement did not cover.

Docs-only PR: change `docs/benchmarks/throughput.md` (and a changelog fragment only if the guard requires one). Do not change the harnesses, the two new docs, product code, or CI.

## Acceptance
- `Closes #4885` (this completes Phase 1; say in the body that Phase 2 is not done); READY PR; body with summary, the files read, Deviations (or none), Not done; changelog per repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
