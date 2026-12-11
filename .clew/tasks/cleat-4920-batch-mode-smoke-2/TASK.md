cleat#4920 follow-up (re-cut): a batch-mode smoke test that would have caught #4919 — one worker, forced batch, one run, no tenant refusal

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task extends the step-throughput harness (`testdata/step-throughput/run.py` and its support) with a batch-mode smoke and wires it into the harness's own workflow (`.github/workflows/`, the owner-push lane — see below); it adds no engine, worker or service code. It must not change the benchmark's measurement or its doc's numbers. If an open pull request touches `testdata/step-throughput/` or the benchmark workflow when you start, stop and say so. It starts only after #4920 is MERGED and its harness is on develop. **This branch takes develop's Go 1.27.5 bump (cleat#4926/#4927) by merging develop in — do not re-implement the toolchain bump, the x/net bump or the `setup-wasmtime` script change on this branch; a ci_check lane that re-derives them reproduces the exact failure that impassed the first attempt.**

## Why this task exists

#4919 was found by the benchmark, but the benchmark's D5 run did not assert the outcome it exposed: batch mode entered, every flush refused, three runs failed — and nothing in CI runs that path. This smoke makes the mode-gated class testable deterministically: **one stock worker as `cleat_app` with `--batch-flush-enter-rate 1`**, which forces batch mode in ~30 s at any workload speed, and one N=3000 `SideEffect` run.

**READ at your head, and quote what you find:** `testdata/step-throughput/run.py` (the worker startup, the guest, how it starts a run and reads the worker log — reuse all of it); the benchmark's workflow (`workflow_dispatch`/nightly, not the merge gate); `--batch-flush-enter-rate` (the flag and its default) and `--batch-flush-disabled`; #4919's evidence lines (`adaptive flusher entered batch mode rate=…`, `retrying event flush … cleat.tenant_id is not set`, `event write failed; suspending the run`).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4919` on a line of its own, whose body says "Closes nothing."**

1. **The smoke**: one stock worker as `cleat_app`, `--batch-flush-enter-rate 1`, one N=3000 `SideEffect` run. **Assert**: the run completes; `event_history`'s row count for it equals the step count; **no** `cleat.tenant_id is not set`; **no** `retrying event flush` lines; the `entered batch mode` line **is** present (the smoke must prove it exercised the mode — an assertion that passes without entering batch mode is worthless).
2. **Wire it in**: same workflow as the benchmark, nightly/`workflow_dispatch` — **not** the merge gate. Workflow edits are the owner-push lane: make the whole change, commit, attempt the push; **if refused, stop with the branch, the full sha, the exact refused command and the PR you would open** (the proven shape on this repo).
3. **Red-before demonstration**: run the smoke against a worker built at **`d0a4da24`** (the pre-#4919-fix tree, which still contains the bug) with `--batch-flush-enter-rate 1` forced — same harness, same shape, refusals expected — and paste the `batch flush … cleat.tenant_id is not set` lines and the failed run; then green on the fixed head. `d0a4da24` is the right baseline because the fix is not in it and the harness shape is what ships; `04737cc9` is unnecessary. If the pre-fix tree cannot be prepared here, say so and name what would measure it — do not fake the red, and a pre-fix run that never entered batch mode is not a red.
4. **Bound every wait**; use its own PostgreSQL 17 container; remove it; state what ran.

**Not for this task:** the benchmark's numbers or doc; engine/worker code; the merge gate; other dialects.

## Acceptance

- The smoke's green output on the fixed head, with the batch-mode line and the row-count check; the red evidence from `04737cc9` or an honest UNMEASURED; the workflow wiring (pushed or the stopped owner-push report).
- Containers named and removed; every wait bounded; every claim READ / MEASURED / UNMEASURED.
- Nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
