# The Go heap's share of a loaded worker's memory under a mixed load, and what GOMEMLIMIT does to it (cleat#4395)

Measured 2026-12-03, arm64 Linux containers in an arm64 Mac's Docker VM only. **amd64 is UNMEASURED.** This is a measurement: it changes no behaviour,
sets no `GOMEMLIMIT` in the worker, the chart or the Dockerfile, and calls no `debug.SetMemoryLimit`. `GOMEMLIMIT` is set only in the environment of the
container a row measures. Base `702cd32f` (`develop`). The worker is the CI image `ghcr.io/cleat-team/cleat-worker:develop-702cd32fbb4e2096b17e23576aaf7888a97b4fdf`
(`linux/arm64` manifest `sha256:9670e8a47ba52e2566562d7941b6b718143467f9cbf800548bd4813d869c1be5`, image id `sha256:20c2023a3f400f53745c98d2d2103891f2f0cd264d9806cf90832590b1770637`,
`org.opencontainers.image.revision` equal to the base sha), pulled and not built locally (a Deviation, below).

Raw rows: `docs/benchmarks/gomemlimit-mixed-load/raw.jsonl`, one JSON line per reading, failed and killed rows included and tagged. Aids and how to re-run:
`testdata/gomemlimit-mixed/README.md`. Every claim is labelled **READ** (a place), **MEASURED** (date, command, printed value) or **UNMEASURED**
(what would measure it). Tables below are `python3 -I testdata/gomemlimit-mixed/gml_parse.py --table docs/benchmarks/gomemlimit-mixed-load/raw.jsonl --load <load>`.

## 0. The answers, short

The numbers and their limits are in sections 4 to 7. Each answer is a statement about this host and these loads, n = 1 to 3 per row.

1. **Does the Go heap's share justify a limit at all?** MEASURED. Under the mixed load the Go heap is a minority of the worker process's memory (Go in use
   about 80-130 MiB after the load against 360-436 MiB `RssAnon`), the rest being non-Go, and the compile child adds up to about 560 MiB on top that no Go limit
   can reach. A limit near the formula's value (38 MiB) is **below** that load's live Go heap, so it binds all the time. A Go heap that is large for a real
   reason exists: ten runs each replaying a 60-value history of about 1 MiB values, resumed together (section 6). There, with no limit, two of three
   repetitions crossed the soft limit and one was OOM-killed at 2 GiB.
2. **Does the formula's value help?** MEASURED, and the answer depends on which formula value. The formula as the issue wrote it, with the margin chosen from the
   measured compile scratch, gives **38 MiB**, which is below the live Go heap of every load here. At that value GC ran 3,944 cycles during the mixed load and
   worker CPU was 1.8 to 3 times the unlimited rows', with no gain in peak memory in the large-heap load. Without the margin (`formula-upper`, 614 MiB) a limit
   bound only in the large-heap load, where it kept the container's `memory.peak` lower in 3 of 3 repetitions and cost about twice the resume time.
3. **Where would the worker set it?** READ, section 7.

**No value and no owner is recommended: a maintainer decides.**

## 1. Known positives, first

All three reproduced.

**1a. The split sees non-Go memory (the compile).** MEASURED 2026-12-03, `gml_row.py --load kp-compile --compile inproc` (one empty worker, one `heldpy` run, in-process compile):
`RssAnon` 8.6 MiB before, **541.8 MiB** at its peak (**+533.2 MiB**), Go in use at that peak 43.5 MiB. The issue's reference is +545 MiB within 100 MiB, so it
reproduces, and the split attributes 453-498 MiB of the post-compile 545 MiB to non-Go. The reference was `hello_workflow`'s compile; `heldpy` is also a
componentize-py component, and the difference between the two components is UNMEASURED.

| row | status | baseline_rss_anon_mib | max_rss_anon_mib | peak_delta_rss_anon_mib | max_go_inuse_mib | rss_anon_loaded_mib | go_inuse_loaded_mib | go_held_loaded_mib | nongo_low_loaded_mib | nongo_high_loaded_mib | max_other_anon_mib | child_max_rss_kib | artifact_bytes | compile_ms | compile_window_s | cg_peak_mib |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| kp-compile-inproc | ok | 8.6 | 541.8 | 533.2 | 43.5 | 544.9 | 47.1 | 91.8 | 453.2 | 498.4 | 3.6 | - | - | - | 3.7 | 597.9 |
| kp-compile-child | ok | 8.4 | 94.0 | 85.6 | 43.0 | 97.8 | 48.0 | 99.4 | 0.00 | 52.8 | 414.9 | 577048 | 46307232 | 1784 | 2.4 | 683.8 |

**The split in the child row.** In `kp-compile-child` the compile runs in a separate process in the same cgroup, so **the split is the worker process's; the container's
total is `memory.current`; the compile child is outside both the split and the limit**, and its peak is `child_max_rss_kib` = 577,048 KiB (563.5 MiB; the issue's was 570,916)
with `max_other_anon` 415 MiB seen by the 2 s sampler (the child lives about 1.8 s, so the sampler sees only part of it; **`child_max_rss_kib` is the authoritative figure**).
The worker's own `RssAnon` rose only +85.6 MiB at the peak. The container's `memory.peak` was 683.8 MiB.

**1b. The limit is read.** MEASURED. `mixed-child-kp` (`GOMEMLIMIT=51MiB`) against `mixed-child-unset`, same load: GC cycles during the load 2,058 against 129, GC CPU share (without idle-mark
time) 0.175 against 0.016, 97 against 2 cycles in the idle minute (table in section 5). Had these read alike, every limit row would be void.

**1c. The cgroup reading.** MEASURED, `kp-empty`: `memory.current` 10.2 MiB against `anon + file + kernel + sock` from `memory.stat` 8.8 MiB, inside the stated margin of max(5 MiB, 5 %);
`RssAnon` 8.4 MiB against the cgroup's `anon` 8.6 MiB. (The task's "RssAnon + RssFile plus page cache" is read as `RssAnon` plus the cgroup's `file`, because `RssFile` pages are page cache already inside `file`.)

| limit_label | status | rss_anon_mib | cg_anon_mib | cg_current_mib | cg_sum_anon_file_kernel_sock_mib | cg_agrees |
|---|---|---|---|---|---|---|
| unset | ok | 8.4 | 8.6 | 10.2 | 8.8 | True |

**1d. The soft-limit probe (`softcross`).** MEASURED. Section 4 of the method below. `softcross-unset` held 16 of 17 `idleheld` runs, reached a working-set ratio of 0.84 with
`cleat_memory_pressure` 0.30 and the concurrency cap cut from 10 to 7, every sample at or above 0.80, and the 17th hold was refused for `pressure`: the sampler and the worker's own gauge agree.

## 2. Method

- **Containers.** READ `Dockerfile` (the worker is PID 1). One worker per row: `--memory 2g --memory-swap 2g --platform linux/arm64`, flags `--api-addr :8080 --pprof-addr :6060 --rate-limit 0` and, on rows that say so,
  `--component-precompile=false` (`*-inproc`) or `--resident-window-floor 280s` (`softcross`); env `GODEBUG=gctrace=1` and, on limit rows, `GOMEMLIMIT`. One `postgres:16` per row with `--memory 1g`. Every row starts a fresh pair
  (so `memory.peak` is per row), after `--migrate-only` as the owner and `ALTER ROLE cleat_app LOGIN` (the worker refuses to connect as the owner). `--concurrency` is not passed: every row runs at the default 10, the chart's value
  (READ `cmd/cleat-worker/config.go:76`, `charts/cleat/values.yaml:16-17`; a held run does not take a slot, cleat#4684).
- **What is read.** Inside the worker container, one `docker exec` per reading: `/proc/1/status` (`RssAnon`, `RssFile`, `Threads`, `VmHWM`), `memory.current`, `memory.peak`, `memory.max`, `memory.events`, `memory.stat`, `cpu.stat`;
  from the host `/debug/pprof/heap?debug=1` (its trailer **is** `runtime.MemStats`, no `gc=` parameter, so no forced GC; the same figures, so `MemStats` is not read separately) and `/metrics` on the API port. A background sampler reads every 2 s; each
  loaded state is read three times 20 s apart. **The sampler perturbs the worker a little (a heap-profile fetch stops the world briefly) and equally in every row.**
- **The Go share is a per-process RANGE.** `go_inuse = HeapInuse + StackSys`, `go_held = Sys - HeapReleased`; `nongo_low = RssAnon - go_held`, `nongo_high = RssAnon - go_inuse` (clamped at 0). It describes PID 1 only.
- **The sampler is coarse for short transients.** A large-heap resume lasts 1.3-2.6 s, so a 2 s sampler catches one or two readings of it: the "max Go in use" and "max `RssAnon`" columns are **lower bounds that differ between rows by sampling luck**, not by the limit. `memory.peak` is exact, and is the figure to compare. Readings of the cgroup and of pprof are not simultaneous, so `other_anon` (cgroup anon minus PID 1's `RssAnon`) can read negative: it is a difference of two reads.
- **GC.** `gctrace` lines of the worker (the compile child gets an empty environment, READ `engine/component_precompile_cgo.go:180-181`, `:276`, so these lines, every limit and the split apply to the worker process only). The GC share is the sum of the `a+b/c/d+e` cpu fields over the window, without `d` (idle-mark time, spent on otherwise idle Ps), divided by window × `P`; with `d` it is printed too (`gc_cpu_share_with_idle`, in `raw.jsonl`).
- **Soft and hard limits.** READ `cmd/cleat-worker/memory_monitor.go:51`, `:103-115`: the monitor reads cgroup `memory.current − inactive_file` against `memory.max`, and uses the Go heap only as its last fallback. Crossing the soft limit is **not logged** (READ `memory_controller.go:267-283`: only the floor of 1 and the hard limit log), so a trip is read from the sampled working-set ratio (≥ 0.80, ≥ 0.95) and corroborated by `cleat_memory_pressure > 0`. A crossing shorter than the 2 s sample can be missed; `memory.peak` bounds it.
- **Burst timing.** The 1,000 short `Greet` runs are issued by 16 threads; `burst_core_s` is the span of their `workflow_payloads.completed_at` (database clock), which leaves out the Python compile that holds slots (READ `engine/component_cache_cgo.go:131-134`); `burst_s` includes it.
- **One Python compile per row** (`heldpy`, its first start). `hello_workflow.py` is not used because it calls an unregistered service (READ `python-sdk/examples/hello_workflow.py:20`).
- **Repetitions.** The rows that decide the answers (`mixed-child` and `bigheap` at unset and at `formula-upper`) have n = 3; the rest n = 1 and are labelled.

## 3. The formula

`F = container limit − (compiled-component cache bound + residency budget + margin)`, container 2048 MiB (READ `charts/cleat/values.yaml`, the 2Gi limit).

- **Cache bound** 1024 MiB: `--wasm-module-cache-max-mb`, default `engine.DefaultModuleCacheMaxBytes >> 20` (READ `cmd/cleat-worker/config.go:363`; it bounds an *estimated* charge, about 100 MiB live per Python entry, READ `engine/compiled_size_estimate.go:76-88`).
- **Residency budget** `--resident-memory-percent` 20 % of the cgroup limit, computed once at start (READ `config.go:183`, `cmd/cleat-worker/residency.go:58-66`, `residency_memory.go:46`): MEASURED 409.6 MiB, `cleat_resident_memory_budget_bytes` on every row.
- **Margin M**, chosen from the measurement: the compile scratch, which neither bound reserves. `child_max_rss_kib` (563.5 MiB, `kp-compile-child`) minus the compiled artifact (46,307,232 B = 44.2 MiB, which the cache bound already charges) = 519.4 MiB, rounded up to 576 MiB.
  Charging the artifact twice (M = the whole child peak, rounded up) is also 576 MiB, so **F and `F_full` coincide here**.
- **F = 2048 − (1024 + 409.6 + 576) = 38.4 MiB; run as `GOMEMLIMIT=38MiB`.** It is **degenerate** by the pre-set test (F ≤ the unlimited mixed row's max Go in use, 214 MiB): the limit sits below the heap the mixed load already uses.
- **`formula-upper` = 2048 − (1024 + 409.6) = 614.4 MiB, run as 614MiB**, the formula with no margin: its best case. The screen threshold for the large-heap load was fixed at this value before the screen ran.
- `kp` (the known positive) = max(32, min(64, ⌊m/2⌋)) with m = the unlimited mixed row's smallest post-load Go in use (102 MiB) = **51 MiB**. `p90` = 1843 MiB (90 % of 2048).

## 4. Soft and hard limit, and the soft-limit probe

| row | status | runs_started | runs_held | stop_reason | max_ws_ratio_all | share_ws_ge_080 | max_pressure | min_conc_limit | refusals_pressure_delta | soft_crossed | hard_crossed | log_floor | log_hard | burst_done | burst_core_s | cg_peak_mib | window_ok | oom_kill | gc_cycles_during | reason |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| softcross-unset | ok | 17 | 16 | first refusal or no hold: refusals={'window': 0.0, 'count': 0.0, 'pressure': 1.0, 'deadline': 0.0, 'kind': 0.0, 'draining': 0.0, 'code': 0.0, 'memory': 0.0, 'language': 0.0} | 0.84 | 1.0 | 0.30 | 7.0 | 0.00 | True | False | False | False | 1000 | 7.3 | 1823.3 | True | 0 | - | - |
| softcross-formula | ok | 17 | 16 | first refusal or no hold: refusals={'memory': 0.0, 'window': 0.0, 'draining': 0.0, 'count': 0.0, 'kind': 0.0, 'deadline': 0.0, 'pressure': 0.0, 'language': 0.0, 'code': 0.0} | 0.85 | 1.0 | 0.30 | 7.0 | 0 | True | False | False | False | 1000 | 10.5 | 1782.0 | True | 0 | - | - |
| softcross-formula-upper | ok | 17 | 16 | first refusal or no hold: refusals={'memory': 0.0, 'count': 0.0, 'deadline': 0.0, 'kind': 0.0, 'language': 0.0, 'draining': 0.0, 'pressure': 1.0, 'window': 0.0, 'code': 0.0} | 0.86 | 1.0 | 0.42 | 6.0 | 0.00 | True | False | False | False | 1000 | 7.6 | 1841.5 | True | 0 | - | - |

MEASURED. Each `idleheld` run touches a ballast (guest linear memory, not Go heap) and asks to be held once (`--resident-window-floor 280s`, wait 270 s: a re-await every few seconds would be re-refused under pressure, READ `engine/resident.go:450-452`).
The row starts runs one at a time sized from the remaining gap to a ratio of 0.84, then runs the burst, so the burst runs **above the soft limit**. At unset and at `formula` (38 MiB) the soft limit fired at the same point (0.84-0.85), the same pressure (0.30) and
the same cut in concurrency (10 to 7); **a `GOMEMLIMIT` did not change when the soft limit fired.** `softcross` ends on a refusal or a 30 s no-hold wait, both recorded as the stop reason; neither crossed the hard limit nor was OOM-killed, and the hard-limit eviction (READ `cmd/cleat-worker/setup.go:3408-3415`) was never exercised.
In the mixed rows the soft limit never tripped (max ratio 0.19-0.40). In the large-heap rows it tripped at unset (0.81) and at `p90` (0.93), and not at `formula-upper`.

## 5. The mixed load (all at once)

Held Go runs (12, at 24 MiB charged), held Python runs (10, at 11 MiB), one Python compile, and a burst of 1,000 short Go runs, together: 12 × 24 + 10 × 11 = 398 MiB ≤ 409.6 MiB (READ `engine/resident.go:34`, `:41`). Pass condition met in every row of the table: 1000/1000 short runs completed, 0 failed, the held-count solve read 12 Go and 10 Python at all three loaded readings.

| row | rep | status | rss_anon_loaded_mib_min | rss_anon_loaded_mib | go_inuse_loaded_mib_min | go_inuse_loaded_mib | go_held_loaded_mib | nongo_low_loaded_mib | nongo_high_loaded_mib | max_go_inuse_mib | max_rss_anon_mib | max_other_anon_mib | cg_current_loaded_mib | cg_peak_mib | max_ws_ratio_all | soft_crossed | oom_kill | gc_cycles_during | gc_cpu_share_during | gc_cpu_share_with_idle_during | gc_cycles_idle_min | gctrace_pct_cumulative | worker_cpu_s | burst_s | burst_core_s | driver_bound | held_go_max | held_py_max | runs_completed | runs_failed | child_max_rss_kib | compiles_seen | threads_max |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| mixed-child-unset | 1 | ok | 436.1 | 436.3 | 102.2 | 129.8 | 162.6 | 275.3 | 334.0 | 214.0 | 506.3 | 255.6 | 503.6 | 714.4 | 0.25 | False | 0 | 129 | 0.02 | 0.02 | 2 | 0 | 41.9 | 19.6 | 14.7 | False | 12 | 10 | 1001 | 0 | 569788 | 1 | 60 |
| mixed-child-kp | 1 | ok | 288.1 | 288.5 | 40.7 | 41.2 | 49.0 | 239.6 | 247.7 | 77.7 | 315.8 | 386.7 | 341.9 | 639.4 | 0.21 | False | 0 | 2058 | 0.17 | 0.18 | 97 | 1 | 37.1 | 18.7 | 14.8 | False | 12 | 10 | 1001 | 0 | 556224 | 1 | 61 |
| mixed-child-formula | 1 | ok | 335.4 | 335.6 | 76.6 | 76.9 | 86.2 | 249.7 | 258.9 | 142.5 | 357.9 | 341.2 | 390.3 | 616.7 | 0.19 | False | 0 | 3944 | 0.30 | 0.32 | 3631 | 6 | 75.2 | 19.6 | 16.1 | False | 12 | 10 | 1001 | 0 | 537060 | 1 | 62 |
| mixed-child-formula-upper | 1 | ok | 400.1 | 403.1 | 90.6 | 116.6 | 138.1 | 265.0 | 312.5 | 112.6 | 424.7 | 448.7 | 457.6 | 766.7 | 0.29 | False | 0 | 134 | 0.03 | 0.03 | 1 | 0 | 26.9 | 9.3 | 6.4 | False | 12 | 10 | 1001 | 0 | 601568 | 1 | 60 |
| mixed-child-p90 | 1 | ok | 398.3 | 398.6 | 89.7 | 112.0 | 133.7 | 264.9 | 309.0 | 131.7 | 413.1 | 418.2 | 453.9 | 755.4 | 0.27 | False | 0 | 140 | 0.03 | 0.03 | 1 | 0 | 26.7 | 10.6 | 6.7 | False | 12 | 10 | 1001 | 0 | 580220 | 1 | 64 |
| mixed-child-unset-r2 | 2 | ok | 350.4 | 358.5 | 63.4 | 81.5 | 96.9 | 263.1 | 295.0 | 77.9 | 379.0 | 456.1 | 411.6 | 748.4 | 0.29 | False | 0 | 177 | 0.04 | 0.04 | 2 | 0 | 25.2 | 8.7 | 5.9 | False | 12 | 10 | 1001 | 0 | 580564 | 1 | 63 |
| mixed-child-unset-r3 | 3 | ok | 422.5 | 423.9 | 97.9 | 111.8 | 142.4 | 283.1 | 324.7 | 111.5 | 425.6 | 464.0 | 497.8 | 728.1 | 0.29 | False | 0 | 133 | 0.03 | 0.03 | 1 | 0 | 25.1 | 8.6 | 5.5 | False | 12 | 10 | 1001 | 0 | 580124 | 1 | 64 |
| mixed-child-formula-upper-r2 | 2 | ok | 362.6 | 364.5 | 69.1 | 83.1 | 98.9 | 265.8 | 295.4 | 88.8 | 395.9 | 442.0 | 419.2 | 705.2 | 0.26 | False | 0 | 188 | 0.04 | 0.05 | 2 | 0 | 25.1 | 8.9 | 6.2 | False | 12 | 10 | 1001 | 0 | 572844 | 1 | 61 |
| mixed-child-formula-upper-r3 | 3 | ok | 409.2 | 412.6 | 103.3 | 117.4 | 147.2 | 265.4 | 307.9 | 131.2 | 428.1 | 453.2 | 469.8 | 779.4 | 0.29 | False | 0 | 120 | 0.03 | 0.03 | 1 | 0 | 24.8 | 8.7 | 5.5 | False | 12 | 10 | 1001 | 0 | 588628 | 1 | 62 |
| mixed-inproc-unset | 1 | ok | 718.2 | 720.5 | 96.7 | 119.8 | 137.3 | 583.2 | 623.8 | 117.2 | 777.0 | 0.25 | 752.6 | 860.5 | 0.39 | False | 0 | 126 | 0.03 | 0.03 | 1 | 0 | 25.8 | 8.8 | 5.8 | False | 12 | 10 | 1001 | 0 | - | 0 | 61 |
| mixed-inproc-formula-upper | 1 | ok | 757.9 | 759.8 | 107.2 | 133.6 | 155.2 | 607.3 | 650.7 | 122.4 | 783.6 | 1.3 | 809.5 | 898.5 | 0.40 | False | 0 | 122 | 0.03 | 0.03 | 1 | 0 | 24.9 | 8.6 | 5.6 | False | 12 | 10 | 1001 | 0 | - | 0 | 61 |
| mixed-inproc-formula | 1 | ok | 661.7 | 662.4 | 72.7 | 73.1 | 80.2 | 582.2 | 589.3 | 105.8 | 678.0 | 4.9 | 698.7 | 788.9 | 0.35 | False | 0 | 3574 | 0.33 | 0.34 | 3294 | 6 | 64.1 | 16.1 | 13.3 | False | 12 | 10 | 1001 | 0 | - | 0 | 64 |

How to read it. **The split is the worker process's; the container total is `memory.current`; in `mixed-child` rows the compile child is outside both the split and the limit** (`child_max_rss_kib` is 556-577 MiB). In `mixed-inproc` the compile is inside PID 1 and its Go part is under the limit.

- **Go heap against the rest.** Unlimited, after the load: Go in use 81-130 MiB and `go_held` about 160 MiB against `RssAnon` 358-436 MiB, so the non-Go share of the worker process is 275-334 MiB; the container's `memory.peak` is 705-767 MiB, of which the child compile is up to 563 MiB.
  Go in use peaked at 78-214 MiB during the load (sampled).
- **A limit at 614 or 1843 MiB never binds** in this load: GC cycles, GC share and idle-minute cycles read like unset.
- **A limit at 51 or 38 MiB is below the live heap**: cycles during the load 2,058 and 3,944 against 129-188, idle-minute cycles 97 and 3,631 against 1-2, GC share 0.175 and 0.305 against 0.03-0.04, and worker CPU 75 s at 38 MiB against 25-42 s unlimited. Peak memory fell only a little (`memory.peak` 617-639 MiB against 705-748, and the worker's `RssAnon` after the load 288-336 against 358-436); the compile child, 556 MiB of the peak, is untouched.
- **Burst time.** `burst_core_s` (child compile): unset 14.7, 5.9, 5.5 s over three repetitions; `formula-upper` 6.4, 6.2 and (third repetition, in the table); `p90` 6.7; `kp` 14.8; `formula` 16.1. **The first unset row was slow for a reason that is not the limit**: it ran while the host's load average was 12 against 2-4 for most later rows (the `host` rows in `raw.jsonl` hold the readings), and its worker CPU was 42 s against 25. So one sample's noise is as large as the biggest difference above, and `kp` and `formula` (n = 1, load average 5-6) cannot be separated from it by that row alone. What points the same way from rows that ran at a low load average: `mixed-inproc` (n = 1 each) 13.3 s at 38 MiB against 5.8 s unset and 5.6 s at 614 MiB, worker CPU 64 s against 26 s and 25 s, 3,574 cycles during the load and 3,294 in the idle minute. So **at 38 MiB the burst took about 2.3 times as long in both compile modes (n = 1 in each, one of them at a busier host), and worker CPU 2.5 to 3 times**; at 614 and 1843 MiB nothing differs from unset.
- **In-process compile (`mixed-inproc`).** The compile is inside PID 1, so the split sees it: `RssAnon` after the load 662-760 MiB against 358-436 in `mixed-child`, and the non-Go range 582-651 MiB (low-high). The container's `memory.peak` was 789-898 MiB against 705-767 in `mixed-child` (n = 1 each). The in-process compile's kept memory is non-Go, so the 38 MiB limit leaves it alone: `RssAnon` still read 662 MiB at 38 MiB. All 1000 short runs completed and 12 Go and 10 Python were held in all three rows.

## 6. A Go heap that is large for a real reason

**Load.** `longhist`: ten runs, each recording K side effects of about 1 MiB (the generated adapter's output buffer starts at 64 KiB and grows, so the guest retries a value until it fits), then suspending on a 10-minute signal wait (longer than the 10 s hold-window floor, READ `config.go:185`, `engine/resident.go:176-189`, so the run is not held and suspends). Once all ten are suspended, all ten are signalled at once; each resume loads the whole K-MiB history (READ `engine/store_events.go:41`, `LoadEventHistory` returns the whole history as `[]EventRecord`) and replays it. K = 60 stays under the compaction threshold of 100 events (READ `engine/compaction.go:455`). This is "many running instances at the worker's default concurrency" with "a long history replayed" and large values from host calls.
K = 20 and K = 60 were run; K = 40 was not (time).

| row | rep | status | max_go_inuse_mib | max_go_held_mib | max_rss_anon_mib | max_other_anon_mib | go_inuse_loaded_mib | rss_anon_loaded_mib | cg_peak_mib | max_ws_ratio_all | soft_crossed | pressure_seen | oom_kill | gc_cycles_during | gc_cpu_share_during | resume_s | resume_core_s | worker_cpu_s | runs_completed | reason |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| bigheap-k20-unset | 1 | ok | 516.1 | 893.5 | 1061.2 | 2.0 | 455.0 | 909.0 | 1086.1 | 0.52 | False | False | 0 | 1 | 0.00 | 1.5 | 0.17 | 6.5 | 10 | - |
| bigheap-k60-unset | 1 | ok | 672.1 | 1375.1 | 1653.8 | -33.0 | 570.9 | 896.2 | 1900.6 | 0.81 | True | True | 0 | 21 | 0.02 | 1.3 | 0.57 | 19.7 | 10 | - |
| bigheap-k60-formula-upper | 1 | ok | 981.7 | 990.1 | 1180.3 | -70.1 | 475.6 | 749.8 | 1570.9 | 0.57 | False | False | 0 | 59 | 0.05 | 2.6 | 0.27 | 22.8 | 10 | - |
| bigheap-k60-kp | 1 | ok | 1227.0 | 1235.8 | 1538.4 | -165.9 | 79.8 | 251.5 | 1782.7 | 0.76 | False | False | 0 | 158 | 0.12 | 2.6 | 0.20 | 14.5 | 10 | - |
| bigheap-k60-formula | 1 | ok | 1219.3 | 1227.9 | 1399.4 | 6.1 | 21.7 | 192.6 | 1772.0 | 0.69 | False | False | 0 | 156 | 0.13 | 2.6 | 0.17 | 16.8 | 10 | - |
| bigheap-k60-p90 | 1 | ok | 195.6 | 356.4 | 518.8 | 0.23 | 1503.3 | 1675.9 | 1973.4 | 0.93 | True | True | 0 | 47 | 0.01 | 2.4 | 1.4 | 23.0 | 10 | - |
| bigheap-k60-unset-r2 | 2 | ok | - | - | - | - | 615.3 | 1311.9 | 1910.2 | 0.81 | True | True | 0 | 11 | 0.01 | 1.3 | 0.60 | 12.5 | 10 | - |
| bigheap-k60-unset-r3 | 3 | killed | - | - | - | - | - | - | 1418.9 | 0.56 | False | False | 0 | - | - | - | - | 5.7 | - |  oom_kill=0 docker_oom=true|false|137 |
| bigheap-k60-formula-upper-r2 | 2 | ok | 671.5 | 679.7 | 842.6 | 12.3 | 380.5 | 743.8 | 1494.4 | 0.45 | False | False | 0 | 99 | 0.09 | 2.5 | 0.23 | 13.7 | 10 | - |
| bigheap-k60-formula-upper-r3 | 3 | ok | 1255.8 | 1263.9 | 1507.6 | -77.2 | 481.5 | 751.6 | 1572.4 | 0.74 | False | False | 0 | 111 | 0.08 | 2.5 | 0.14 | 22.7 | 10 | - |

- **What makes it large, READ.** Each resume reads the whole history into memory before replay, about 60 MiB per run, ten runs at once: about 600 MiB of history plus its decode and copies. The attribution by `go tool pprof -top -sample_index=inuse_space` is **UNMEASURED**: the driver does not save a heap profile, and the transient lasts 1-2 s; a profile saved at the resume would measure it.
- **MEASURED, no limit (K = 60):** `memory.peak` 1,901 and 1,910 MiB, soft limit crossed (0.81) in both, and in the third repetition **the worker was OOM-killed at 2 GiB** (Docker `OOMKilled=true`, exit 137; `memory.events` read `oom_kill=0` because the cgroup was gone at the final read, so the Docker state is the evidence; the row is a failure row, `killed`). K = 20: `memory.peak` 1,086 MiB, no crossing.
- **The sampled "max Go in use" cannot rank the limits** (section 2): at K = 60 it reads 672 and 615 unlimited, 982, 672 and 1,256 at `formula-upper`, 1,227 at 51 MiB, 195 at `p90`. Compare `memory.peak`: unset 1,901 / 1,910 / killed; **`formula-upper` 1,571 / 1,494 / 1,572 with the soft limit crossed in 0 of 3**; 51 MiB 1,783 and 38 MiB 1,772 (n = 1); `p90` 1,973 (0.93).
- **Cost.** Resume (signal to the tenth completion) 1.3 s unlimited against 2.4-2.6 s with any limit at or below 1843 MiB, i.e. about twice as long; GC share 0.01-0.02 unlimited, 0.05-0.09 at `formula-upper`, 0.12-0.13 at 51 and 38 MiB.
- **Answer to "if no ordinary load makes the heap approach a limit set near the formula, say so":** that is **not** the finding. Both the mixed load (42-214 MiB against F = 38 MiB) and the large-heap load (hundreds of MiB against 614 MiB) exceed a limit set near the formula's value. Whether "ten simultaneous 60-MiB-history resumes at 2 GiB" is an *ordinary* load is a judgement: it is bounded by the compaction threshold (READ above), by concurrency 10, and by the 2 MiB string cap (READ `config.go:398`); it is not a production sizing (UNMEASURED).
- **Large outputs through the entry point (READ).** A core-module guest's entry-point result is copied once from a fixed output area, `--wasm-output-buffer-size`, 1 MiB by default (READ `cmd/cleat-worker/config.go:397`, `engine/backend_wasmtime.go:1352-1354`): about 10 MiB at concurrency 10, far below any limit here. **Large inputs** are bounded by the same area and by the 1 MiB API body (READ `config.go:277`): a bound, not a lever. Neither was run as a row.

## 7. What it means

**(1) Does the Go heap's share justify a limit at all? (MEASURED, with the READ bounds above.)** In the mixed load, no: the Go heap is the smaller part of the worker process (see section 5) and the largest single consumer, the compile child, is outside any Go limit. In the large-heap load the Go heap is the biggest part of the process and a limit changed the outcome: `formula-upper` 614 MiB lowered the container peak by about 350-400 MiB against two unlimited rows and kept the soft limit uncrossed in 3 of 3 where the unlimited rows crossed it in 2 of 2 completed and one was killed. n = 3 against n = 3, one kill: evidence, not a rate.

**(2) Does the formula's value help, hurt or do nothing? (MEASURED.)** The formula's value, 38 MiB, **only costs** here: GC at 0.305 of the machine in the mixed load, CPU 3 times, resume time doubled in the large-heap load, and no lower container peak than 614 MiB gave in the large-heap load (1,772 against 1,494-1,572); the compile child's 556 MiB is where the margin came from, and it cannot be limited. The formula without the margin (614 MiB) did nothing in the mixed load and helped in the large-heap load at about twice the resume time. A limit at 90 % of the container (1843 MiB) did not bind in the mixed load and, in the one large-heap row, did not prevent a 0.93 working-set ratio and a 1,973 MiB peak. Whether anything moves when the soft limit fires: no (`softcross`, section 4). **If the question is whether a limit would only cost throughput, the evidence is: at the formula's value, yes; at 614 MiB, only in the one load with a large Go heap, where it also lowered the peak.**

**(3) Where a worker that read the cgroup limit itself would set it (READ, not built).** The worker already reads the cgroup limit in three places: `probeAvailableMemory` (`cmd/cleat-worker/residency_memory.go:46`), called once at start by `deriveResidencyBudget` (`cmd/cleat-worker/residency.go:66`), which is where the 20 % budget is derived, and the monitor's cgroup discovery (`cmd/cleat-worker/memory_monitor.go:51`, `:82-115`).
A value derived there could use the worker's own flags (`--wasm-module-cache-max-mb`, `--resident-memory-percent`) and would follow a resized limit at start. What a chart-set variable cannot cover (READ): it does not reach the compile child, whose environment is empty by design (`engine/component_precompile_cgo.go:180-181`, `:276`), so a limit for the child would need a code change; a value fixed at deploy time does not follow a `--wasm-module-cache-max-mb` or `--resident-memory-*` override set elsewhere, or a resize of the container limit; with no container limit the worker falls back to physical memory (`config.go:183`) and a chart value knows neither; and `charts/cleat/values.yaml:160-215` documents what the chart's memory figures assume.

## 8. Time, cuts and what was not run

Time used: the aids took about 40 minutes, the rows about 100 (28 rows that ran, plus failed driver attempts removed as listed under Deviations); each `mixed` row is about 125 s, each `bigheap` row 40-60 s, each `softcross` row 160-190 s, plus up to 15 minutes of gate waiting before some rows (host memory pressure level 2, disk below 55 GiB, another session's second PostgreSQL container), which the batch re-checked every 60 s.

Not run, UNMEASURED, each with its reason:

- `bigheap` at K = 40 (time; K = 20 and 60 bracket it), and the `bigheap` rows at K = 20 beyond `unset`.
- `bigheap` at `--concurrency 30`, `mixed-inproc` at `p90` and `kp`, `softcross` at `p90` and `kp` (P5: cut first).
- Repetitions of `p90`, `kp` and `formula` in every load: **those rows are n = 1**. `softcross` rows are n = 1. `mixed-inproc` rows are n = 1.
- A C# held row (the C# guest build is heavy and was not built).
- A pprof attribution of the large heap (the driver saves no heap profile).
- `bigheap` limit rows at K = 20 (the screen showed K = 60 is the step that reaches the threshold).


## 9. Not done

Setting `GOMEMLIMIT` anywhere; any change to `cmd/cleat-worker`, the chart or the Dockerfile; `debug.SetMemoryLimit`; amd64; a production cluster's sizing; changing `--memory-soft-limit`, the residency charge or the cache bound; Java, Rust, JavaScript, TypeScript and C# guests; `go tool pprof` attribution of the large heap; a `--concurrency 30` row; `p90` and `kp` repetitions and `softcross` at `p90`/`kp`; and the rows listed in section 8.

## 10. Deviations

- The worker image is the CI image of the base sha, pulled, not built from the `Dockerfile` locally (free disk was 52-57 GiB at the time and the disk gate needs 55); the label and digest above are the provenance.
- `heldpy` instead of `hello_workflow.py` (the latter calls an unregistered service).
- `GOMEMLIMIT` appears in `testdata/gomemlimit-mixed/gml_row.py` (`-e GOMEMLIMIT=...` on the measured container only) and in this document; `git grep -n GOMEMLIMIT -- ':!docs/benchmarks/gomemlimit-mixed-load*' ':!testdata/gomemlimit-mixed'` prints nothing.
- Host memory gate: macOS "free" pages are near zero by design, so the gate reads available = free + inactive + speculative + purgeable ≥ 3 GiB, `kern.memorystatus_vm_pressure_level` < 2 to **start** a row, swap growth ≤ 1 GiB; **a row already running is torn down only at level 4**, because a first version tearing down at level 2 refused a row that the host was not harmed by (`mixed-child-kp`, rerun). The gate waited up to 15 minutes before each row.
- `softcross` rows run with `--resident-window-floor 280s` and `wait_s=270` so that each run asks to be held once.
- Failed rows removed from `raw.jsonl` because they were bugs in the driver or guest, not worker behaviour: a `bigheap` guest whose first 1 MiB value overflowed the adapter's 64 KiB output buffer, a suspension check that looked for the string `suspended` (a suspended run reads `ready` with a far wake time), a driver baseline read after the 19 MB upload, a PostgreSQL readiness check that passed against the init server, a compile-log parser that missed the JSON form, and gate refusals. Failed and killed rows that are the worker's behaviour (`bigheap-k60-unset-r3`) stay.
