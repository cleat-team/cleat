# Contract: cleat#4426 follow-up — the resident charge against the cleat-worker daemon's Pss

The base is current `develop`. The PR targets `develop`. Follow-up to PR #5025 (`cleat-4426-residency-measured-charge`, open) and #4425. **`Refs #4426`**.

## Files

New files only:
- `testdata/resident-daemon-pss/run.sh` and helpers beside it (guest builder test `.txt`, smaps reader, `fit.py`).
- `docs/benchmarks/resident-daemon-pss/README.md` and `raw.jsonl`.

**Not** (open PR #5025 owns these; editing them serial-holds this task, and no production change is wanted): `docs/benchmarks/resident-measured-charge/*`, `testdata/residentcharge-pss/*`, `engine/*`, `cmd/*`, `migrations/*`, `go.mod`, `go.sum`.

## Measurement requirements

- **Measured quantity:** Pss of the real `cleat-worker` daemon process, read from `/proc/<cleat-worker pid>/smaps_rollup` inside its container, while its resident set holds N real Go runs of the `residentheld` fixture (`HoldThenSleep`, 120 s): guests `idle` (mb=0) and `live16` (mb=16 touched), N = 4 and N = 16, two usable rows per cell (8 usable rows).
- **Build:** `cleat-worker` built from PR #5025's head `5858c8031c38`, or the latest `feature/cleat-4426-residency-measured-charge` head if it moved — fetch it, build it, and state the built SHA and worker sha256 in every row. The guest wasm is built by the same `buildFixtureWasmWithMemoryProbe` helper as `testdata/residentcharge-pss/`, with metadata copied.
- **Conditions:** one fresh container per row; linux/arm64 OrbStack `golang:1.27.4-bookworm` (or the same pinned image as the engine-process rows; record the digest); worker and its database; `--memory` == `--memory-swap` at a stated bound; no swap; no cgroup `max`/`oom` events; residency budget 1 GiB; residency window floor/cap ≥ the 120 s hold, verified from the worker's own state/metrics. The container bound is stated with its derivation (per-guest 24/48 MiB expected per run × N + the worker's fixed baseline and its database, with headroom).
- **Driving the runs:** through the real worker path (deploy the definition and start N workflows through the worker's API/DB as its tests do). Never set the held count by hand or fake the resident set.
- **Usable row:** held count == N and summed charged bytes > 0, read from the worker's own state/metrics before and after the reading; Pss read at baseline (after one warm-up run, 700 ms settle) and 700 ms after all N are held; Swap == SwapPss == 0 at both readings; the cgroup never hit max; the worker did not restart during the row. Anything else is UNMEASURED: drop the row and re-run once.
- **Verdicts:** T1 no under-charge: for each guest, `min s_charge >= max s_worker_pss` over the four pairings (N=4 reps a,b against N=16 reps c,d); T2: `mean s_charge - mean s_worker_pss <= 4 MiB` per guest. Report the worker fixed baseline (intercept) separately; it is not gated, but report it as a finding if above 16 MiB.
- **No production code, no change to the charge or the allowance.** If T1 fails, or a required row is unusable after its retry, that is a readiness stop: clean up, push the branch without a PR, write STATUS blocked with the numbers, stop.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` is absent before heavy container work.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container; never read, print or copy a credential.
- Every container is recorded in the run's ledger and labelled BEFORE creation, removed with `docker rm -f -v` on every exit path, and verified absent (the `testdata/residentcharge-pss/run.sh` pattern); no fixed container names another run could collide with; no `$RANDOM` (use `$$` + `date +%s`).
- Bound the Docker VM: the rows are small (≤ 16 held Go runs, 16 MiB live); run them alone, not beside other DB containers.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks: the rows are the `cleat-worker` daemon's own Pss (not an engine test process); the fit and T1/T2 arithmetic; that the harness is bounded, labelled and cleans up; that no production code and no #5025 file is touched.

## Other

- **`Refs #4426`** on its own line. READY, not a draft.
- The body carries: the slope table, T1/T2 verdicts, harness and re-run command, Deviations (or "none"), Not done, cleanup verification.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: `no-changelog: measurement only`.
