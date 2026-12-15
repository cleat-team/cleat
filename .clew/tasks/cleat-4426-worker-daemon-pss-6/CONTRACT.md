# Contract: cleat#4426 follow-up — the resident charge against the cleat-worker daemon's Pss

The base is current `develop`. The PR targets `develop`. Follow-up to PR #5025 (`cleat-4426-residency-measured-charge`, open) and #4425; sixth run after the redrafts `cleat-4426-worker-daemon-pss` and `-2` to `-5`. **`Refs #4426`**.

## Contract revision (coordinator, 2026-12-15, round 6)

Made after the plan_review impasse on run 26ecf23a (reviewer 1 PASS with 3 SHOULD_FIX; reviewer 2 BLOCKER x2 + SHOULD_FIX). The round-4 plan (828 lines / 74 KB) is the size ceiling: the -pss-5 plan grew to 108 KB and is rejected on size as well as findings. Start from the round-4 `plan.md` and fix the round-5 findings only; do not re-expand. The Scope decision below and the round-4 narrowing stay in force.

- **Health-phase worker exit is retryable, not a permanent boot refusal.** A worker that starts, passes the initial reads, then exits or is OOM-killed before the health poll is a runtime exit: collect worker-independent evidence only, clean up, and let the ordinary one-row retry apply. `BootRefused` is reserved for an evidenced permanent configuration refusal (one where a retry cannot succeed). Add a health-phase exit case exercising the retry disposition and the permanent-refusal disposition.
- **The minute-zero snapshot container is in the recoverable ledger path.** It uses the same ledger, the `cleat.run` ownership label before creation, and remove-and-verify-absent on every exit path, or a bounded inline cleanup that verifies ownership, removes and verifies absence, and retains a recoverable record if interrupted.
- **Memory margin from the cgroup working set.** Read the cgroup working set directly in the held phase (`memory.current` minus `inactive_file` from `memory.stat`, through `wexec` beside the `memory.events` read) and use it for the soft-limit margin, the README's "held working set" and §9's reading of `L`. State in §5, §6 and §11 that the worker's `cleat_memory_pressure`, `cleat_memory_rss_bytes` and `cleat_memory_total_bytes` gauges are last-dispatch-tick values (name the tick and idle back-off periods: up to 6 × `--poll` ≈ 3 s, or `--idle-pass-period` = 30 s when by-pass is active), that `under_soft_limit` corroborates `no_refusals`/`held_count` and does not detect a crossing by itself, and add the tick period to the README's account of those gauges.
- **Probe nested lock.** State that the probe's cleanup is only the EXIT trap's `cleanup_ledger` (never `--cleanup-inv`) and name which side runs item 7's docker calls (shell gathers, `alone_classify` classifies, or `drive.py` gathers); or make the nested-holder check compare the token against the `lock*/token` of the names the holder took. Add one `lock` test step: a probe run that starts a child, with a live `lock` beside it.
- **Mutation set and plan size.** §10 names the required mutation set: the contract's bound guards (held count, charge bound, swap, cgroup max, run-alone check, marker/stream health, fit/T1/T2) plus the ones the findings named (`charge_stable`, `budget_fixed`, `stability-mask-off`, `deps-mask-off`, `decide-uses-recorded-class`, `resolved-not-rejudged`, `row-guard-off`, `blind-first-dispatch`, `progress-check-off`, `cutoff-optional`, `exec-refusal-off`, `blocked-unverified`). All other mutants are marked "run if time remains before C5, otherwise listed as not mutated in the PR body" (rule 6 allows a stated "no mutation was run for X"). Collapse duplicate plan and case descriptions; the plan returns to roughly the round-4 size (~74–80 KB).

## Contract revision (round 5 — Scope decision, task owner 2026-12-14, round 4)

The round-3 plan reached 1,440 lines (175 KB), about 2,480 lines of code before the first measurement, and its own cuts recovered about 2 minutes against a possible 10-minute shortfall; its reviewer wrote that at a normal rate it converts into a readiness stop with no rows. The implementation budget is 150 minutes. This run's plan starts from the round-4 plan's `plan.md` and **must be smaller**, reusing the existing harness at `testdata/residentcharge-pss/run.sh` and its helpers where they apply (read them: adapt their ledger, cleanup and fit rather than re-specifying a new protocol).

**Cut from scope — not in the plan:** campaign renewal (`--new-campaign-from`; a renewal becomes a stop; the contract's one row retry stays); a multi-operator claim ledger or ownership protocol (one operator is assumed: a lock directory that makes a live `--cleanup` refuse is enough, and a stale lock may require the operator's explicit `--force-cleanup`); generated per-clause mutation sets and per-clause cases for unbounded test code (mutations are required for the bound guards that decide row validity and scoring — held count, charge bound, swap, cgroup max, the run-alone check, marker/stream health, and the fit/T1/T2 logic — each with one known-positive red-before; a pure predicate function with one self-test case per validity predicate is enough); a second tier of `alone` fixtures; per-run reports in the dry-run completion sweep (the control row suffices).

**Keep:** the dry-run row; the throwaway mechanism probe (cheap checks only); ledger-before-create, labelled containers, remove-and-verify-absent on every exit path; freezing only the files a mode reads; the one row retry; the T1/T2 verdicts and the readiness stop.

**Terminal states that must be right:** a blocked memory-gate iteration records a terminal blocked state after verified cleanup and is excluded from the row retry count; after `worker_exited` only worker-independent evidence is collected (never `docker exec` into the stopped worker), the original abort is preserved for any evidence that could not be gathered, and the path is tested from the failed worker call through shell evidence, cleanup and `--decide`; in-flight shell and driver phases share one monotonic elapsed-time deadline (realtime kept only for the operator's start checkpoint).

## Contract decision (task owner, 2026-12-14)

Made after the plan_review impasse on run 8ff63f45 (codex BLOCKER on the build step order; SHOULD_FIX on the retry worktree, the run-alone rule and SwapPss):

- **Running alone on this shared host.** The strict sentence "run them alone, not beside other DB containers" is replaced for this task by this definition. A row is usable when (a) no **transient** database container other than this task's own ledger-labelled containers is running at the pre-row check and the post-held re-check — a transient DB container is one started less than 24 h before the check; (b) the long-lived database containers of other sessions on this host are left untouched and may be present (MEASURED 2026-12-14: four standing `postgres:17` containers, aged 31 h to 5 days); (c) the neighbour snapshot shows their summed CPU below 100% at both checks (one of the VM's 10 CPUs) and the VM's `MemAvailable` is at least the row's stated memory limit at both readings; (d) every row records the neighbour snapshot as counts, age buckets and image repositories only (no container names) and any wait. The task never stops, pauses or inspects the contents of a container it did not create. A neighbour appearing mid-row or a failed check makes the row UNMEASURED. The README states this as the task owner's decision and names the standing containers as present.
- **Build order.** The build runs no `go mod download` before `make wasmtime-archive`: `go.work` replaces wasmtime-go with `.wasmtime/wasmtime-go`, which exists only after `prepare`. Omit the download step as `testdata/residentcharge-pss/run.sh` does, or place it after archive preparation; a failure there is the only one that can be a network fault and gets the one retry.
- **Fresh source per attempt.** Each build attempt uses a fresh source worktree, or restores and verifies the upstream fixture by content before the unpatched control build, so a retry never reads a patched fixture as the unpatched control.
- **Raw swap fields.** Every row records `Swap` and `SwapPss` raw at baseline and held; a row missing either, or with either non-zero, is UNMEASURED.
- **Throwaway mechanism probe.** Short-lived, ledger-labelled, non-database probe containers (for example a sleeper and a second container joined to its namespace on an internal network) are permitted to measure harness mechanisms (the WINCH kill event, `docker events` output shape, the `container:` join, a `smaps_rollup` exec read, `cgroup.procs` shape). They follow the same record-before-create, label, and remove-and-verify-absent rules, and their output goes in the README.

## Files

New files only:
- `testdata/resident-daemon-pss/run.sh` and helpers beside it (guest builder test `.txt`, smaps reader, `fit.py`).
- `docs/benchmarks/resident-daemon-pss/README.md` and `raw.jsonl`.

**Not** (open PR #5025 owns these; editing them serial-holds this task, and no production change is wanted): `docs/benchmarks/resident-measured-charge/*`, `testdata/residentcharge-pss/*`, `engine/*`, `cmd/*`, `migrations/*`, `go.mod`, `go.sum`.

## Measurement requirements

- **Measured quantity:** Pss of the real `cleat-worker` daemon process, read from `/proc/<cleat-worker pid>/smaps_rollup` inside its container, while its resident set holds N real Go runs of the `residentheld` fixture (`HoldThenSleep`, 120 s): guests `idle` (mb=0) and `live16` (mb=16 touched), N = 4 and N = 16, two usable rows per cell (8 usable rows).
- **Build:** `cleat-worker` built from PR #5025's head `5858c8031c38`, or the latest `feature/cleat-4426-residency-measured-charge` head if it moved — fetch it, build it, and state the built SHA and worker sha256 in every row. The guest wasm is built by the same `buildFixtureWasmWithMemoryProbe` helper as `testdata/residentcharge-pss/`, with metadata copied.
- **Conditions:** one fresh container per row; linux/arm64 OrbStack `golang:1.27.4-bookworm` (or the same pinned image as the engine-process rows; record the digest); worker and its database; `--memory` == `--memory-swap` at a stated bound; no swap; no cgroup `max`/`oom` events; residency budget 1 GiB; residency window floor/cap ≥ the 120 s hold, verified from the worker's own state/metrics. The container bound is stated with its derivation (per-guest 24/48 MiB expected per run × N + the worker's fixed baseline and its database, with headroom), and `L` from the worker's soft limit (0.80 × L ≥ expected peak × stated safety factor).
- **Driving the runs:** through the real worker path (deploy the definition and start N workflows through the worker's API/DB as its tests do). Never set the held count by hand or fake the resident set.
- **Usable row:** held count == N and summed charged bytes > 0, read from the worker's own state/metrics before and after the reading; Pss read at baseline (after one warm-up run, 700 ms settle) and 700 ms after all N are held; cgroup working set (`memory.current` minus `inactive_file`) read directly at those readings for the margin/README; Swap == SwapPss == 0 at both readings (both recorded); the cgroup never hit max; the worker did not restart during the row; the run-alone conditions above hold. Anything else is UNMEASURED: drop the row and re-run once.
- **Verdicts:** T1 no under-charge: for each guest, `min s_charge >= max s_worker_pss` over the four pairings (N=4 reps a,b against N=16 reps c,d); T2: `mean s_charge - mean s_worker_pss <= 4 MiB` per guest. Report the worker fixed baseline (intercept) separately; it is not gated, but report it as a finding if above 16 MiB.
- **No production code, no change to the charge or the allowance.** If T1 fails, or a required row is unusable after its retry, that is a readiness stop: clean up, push the branch without a PR, write STATUS blocked with the numbers, stop.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create; check `/Users/Shared/localssd/rcownie/DISK-LOW` is absent before heavy container work.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container; never read, print or copy a credential.
- Never stop, pause or inspect the contents of another session's container. The run-alone check is read-only (`docker ps`, `docker inspect` of state timestamps, `docker stats --no-stream`).
- Every container is recorded in the run's ledger and labelled BEFORE creation, removed with `docker rm -f -v` on every exit path, and verified absent (the `testdata/residentcharge-pss/run.sh` pattern); no fixed container names another run could collide with; no `$RANDOM` (use `$$` + `date +%s`).
- Bound the Docker VM: the rows are small (≤ 16 held Go runs, 16 MiB live); run them solo apart from the recorded standing containers.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks: the rows are the `cleat-worker` daemon's own Pss (not an engine test process); the fit and T1/T2 arithmetic; that the harness is bounded, labelled and cleans up; that the run-alone rule matches the Contract decision; that the plan stayed within the size ceiling and the required mutation set; that no production code and no #5025 file is touched.

## Other

- **`Refs #4426`** on its own line. READY, not a draft.
- The body carries: the slope table, T1/T2 verdicts, harness and re-run command, Deviations (or "none"), Not done, cleanup verification.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: `no-changelog: measurement only`.
