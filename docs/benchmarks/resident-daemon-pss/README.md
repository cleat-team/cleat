# The resident charge against the real `cleat-worker` daemon's Pss (cleat#4426)

Follow-up to PR #5025, which measured Pss only in an engine test process (`testdata/residentcharge-pss/`). Here the quantity is the Pss of the
**`cleat-worker` daemon itself** (PID 1 of its own container), while its resident set holds real Go runs that the worker claimed and executed through
its own API and database. Nothing here changes production code, a charge or an allowance.

**Status of the data (review round 1).** The first eight rows were taken under a harness whose run-alone check was three snapshots, with no
evidence between them. That did not meet the contract, so **they were discarded and all eight rows were re-run on 2026-12-15 under the fixed harness**
(commit `ae4a4744`), whose run-alone check also covers the whole of each row with a `docker events` stream. Every number below is from that re-run.

Labels: **MEASURED** = a command run on 2026-12-15 (re-derive with the command given); **DERIVED** = arithmetic on those; **READ** = from code at the
built SHA; **UNMEASURED** = not run. Every number below is MEASURED or DERIVED unless marked otherwise.

## Verdicts

| | idle (mb=0) | live16 (mb=16) |
|---|---|---|
| T1 no under-charge: `min s_charge >= max s_pss` | **PASS** (4.750 vs 1.874 MiB/run) | **PASS** (21.500 vs 18.188 MiB/run) |
| T2 `mean s_charge - mean s_pss <= 4 MiB` | **PASS, gap 3.42 MiB** (4.750 - 1.331) | **PASS, gap 3.88 MiB** (21.500 - 17.624) |

DERIVED from `fit.py` over the eight selected rows (command below). Both guests pass T1 and T2 against the **daemon's** Pss. The engine-process
live16 gap was 4.02 MiB (accepted by the task owner, recorded on #4426); in the daemon it is 3.88 MiB. **The live16 T2 margin is 0.12 MiB and the idle
margin 0.58 MiB; both are smaller than the spread between the four slope pairings** (see "Noise"), so read T2 as "at the edge for live16", not as a
comfortable pass. The absolute-basis gap for idle (Pss read in absolute terms rather than held minus baseline; reported, not gated) is 4.96 MiB.

## Slopes (MiB per held run, `s = (x16 - x4) / 12`, over the four pairings a-c, a-d, b-c, b-d)

| guest | quantity | a-c | a-d | b-c | b-d | mean |
|---|---|---|---|---|---|---|
| idle | delta Pss (held - baseline) | 1.300 | 1.874 | 0.788 | 1.362 | 1.331 |
| idle | charge (`cleat_resident_memory_charged_bytes`) | 4.750 | 4.750 | 4.750 | 4.750 | 4.750 |
| idle | measured size (charge - 1 MiB per run, DERIVED) | 3.750 | 3.750 | 3.750 | 3.750 | 3.750 |
| live16 | delta Pss | 17.059 | 17.690 | 17.557 | 18.188 | 17.624 |
| live16 | charge | 21.500 | 21.500 | 21.500 | 21.500 | 21.500 |
| live16 | measured size (DERIVED) | 20.500 | 20.500 | 20.500 | 20.500 | 20.500 |

The charge matches the engine-process rows exactly (idle 4.75, live16 21.50 MiB per run), so the same wasm produced the same measured size in the
daemon. (`judge.py` ties the per-run charge to those figures within 3 MiB to catch the 24 MiB table fallback; a daemon charge that really differed by
more than 3 MiB would therefore show as a readiness **stop** with no T1/T2 numbers, not as a finding. It did not happen: the charge is identical.)

## Rows (all eight usable at the first attempt)

| row | Pss base to held (MiB) | charge (MiB) | working set base to held (MiB) |
|---|---|---|---|
| idle N=4 a | 212.3 to 237.6 | 19.0 | 185 to 207 |
| idle N=4 b | 205.7 to 237.2 | 19.0 | 185 to 210 |
| idle N=16 c | 197.1 to 238.0 | 76.0 | 185 to 221 |
| idle N=16 d | 184.0 to 231.8 | 76.0 | 174 to 216 |
| live16 N=4 a | 185.2 to 283.4 | 86.0 | 175 to 268 |
| live16 N=4 b | 200.0 to 292.1 | 86.0 | 187 to 275 |
| live16 N=16 c | 201.9 to 504.8 | 344.0 | 206 to 507 |
| live16 N=16 d | 190.4 to 500.9 | 344.0 | 178 to 482 |

Per row, every recorded field (both smaps readings with `Swap`/`SwapPss` raw, all `/metrics` readings, the `memory.events` of both containers, the
neighbour snapshots and the event-stream summary, stored guest input per run, hashes) is in `raw.jsonl` (one line per classified attempt, eight scheduled rows and the control, with `usable`,
`class`, `reasons`, `selected`; `class` is the one the **current** `judge.py` gives the recorded row, which is what `fit.py` re-judges). The control
row (`live16-4-x`, unusable) is the ninth line. Re-derive: `python3 -I testdata/resident-daemon-pss/fit.py "$RDPSS_DIR" --export raw.jsonl`.

## Baselines (reported, not gated)

- **The worker's fixed baseline Pss (absolute intercept) is about 238 MiB (idle fits) to 216 MiB (live16 fits).** This is above the 16 MiB
  finding threshold in the contract and is reported as a finding for the owner. The budget is a sum of per-run charges, so it is not gated; the
  charge does not claim to cover it.
- **Comparison with the engine-process baseline (DERIVED).** #5025's `docs/benchmarks/resident-measured-charge/raw.jsonl` at `5858c803` carries
  `pss_base_kb` per row: eight rows, 194.7 to 210.0 MiB, mean 204.7 MiB (anon part 158 to 174 MiB, mean 168 MiB). The daemon's baseline reading here is
  184.0 to 212.3 MiB, mean 197.1 MiB (eight rows). **The daemon's fixed baseline is about the same as the engine test process's** (the means differ by
  7.6 MiB, less than the 20 to 28 MiB spread between rows of one configuration in either set). Not recomputed: an engine-process intercept by the
  same fit, and the daemon's anon part (it was not recorded).

- Mean Pss at the baseline reading (after the warm-up run) was 199.8 MiB (idle rows) and 194.4 MiB (live16 rows). ΔPss intercepts 23.1 and 24.7 MiB.
- Cgroup working set at the baseline: mean 182.0 / 186.6 MiB (`B_w`); the plan assumed 600 MiB, so the row bound `L` has more headroom than planned.
- The `cleat_memory_*` gauges are **last dispatch-tick** values (the monitor caches for 2 s and the gauges are written at the top of each dispatch
  tick; an idle worker sleeps k x `--poll` for the first five empty passes, then `--idle-pass-period`, **default 30 s**, when it claims across tenants: READ at the built SHA, `setup.go` `idleSleep`, `config.go`), so they corroborate
  (`under_soft_limit`: pressure 0 at three readings; `monitor_total`) and never detect a crossing by themselves.

## What was measured, and how

- **Build** (MEASURED): `cleat-worker` built from `5858c8031c386fda701e031ae4ed83bdfc44af97` (PR #5025's head at fetch time), `go1.27.4 linux/arm64`,
  CGO on, in `golang:1.27.4-bookworm` (image ID `sha256:ce59b41415e2…`, RepoDigest `golang@sha256:ce59b41415e2…`), worker sha256
  `18809203bd12783cdff239ed1e08119bc65e0b72afd4aadbff2c528bd14f04a4`. Every row records and the judge checks `worker_sha256_row` (hash of `/proc/1/exe`
  inside the row's container) equals it, and the guest's wasm hash equals the built one (`7efb1c25158b…`; the unpatched build is `b7377458…`).
- **Guest**: the `residentheld` fixture, built as `testdata/residentcharge-pss/` builds it (`buildFixtureWasmWithMemoryProbe`, metadata copied).
  **One staged change** (`staging.diff`, one hunk): the fixture's `field()` reads digits right after `"key":`, and the worker passes the input as
  PostgreSQL `jsonb` renders it (`{"mb": 16, ...}` with a space), so the unpatched guest reads `mb` and `ms` as 0. `field()` now skips spaces. This is
  a Deviation: the wasm differs from the engine-process rows' by that hunk; its per-run charge is identical (4.75 / 21.50 MiB).
- **Row** (one fresh pair of containers per row): `pg` (`postgres:16`, 512 MiB, `--network none`) and `w` (the worker, PID 1, joined to `pg`'s network
  namespace, `--memory = --memory-swap = 2304 MiB` so no swap, `--cgroupns=private` so the worker's memory monitor reads its own cgroup). Worker flags
  (the command line is recorded and checked per row): `--driver=postgres --migrate-on-start --api-addr=127.0.0.1:8080 --require-auth=false
  --resident-memory-budget-mb=1024 --resident-window-floor=5m --resident-window-cap=5m`, everything else default (`--memory-soft-limit` 0.80).
  The window floor and cap of 5 minutes hold the 120 s sleep (a wait due within the window is held; READ `config.go`).
- **Drive**: deploy the definition (`POST /api/definitions`), then one **warm-up** run (`mb=0`; holds 120 s then completes), then 700 ms settle and the
  **baseline** reading, then N starts, then wait until the worker's own `cleat_resident_runs == N`, 700 ms, the **held** reading. Every start sends
  `{"entry_point":"hold_then_sleep","input":{"mb":<0|16>,"ms":120000}}`: the fixture exports three entry points and the pinned worker rejects an
  unselected multi-entry module at execution while accepting the HTTP start. The harness reads the stored `input` of the warm-up and of every held run
  back (`guest_requested`), so an accepted start alone is never taken as proof the requested guest ran. (The warm-up's wire `result` is the plain string
  `{"p0":60,"p1":60,"p2":60}`; recorded, never gated. Workflow status when finished is `done`.)
- **Pss**: `cat /proc/1/smaps_rollup` through `docker exec` into the worker's container, baseline and held; `Swap` and `SwapPss` recorded raw at both
  and must be 0. The reader's own Pss is in neither reading's delta (it is a separate process; its shared pages are the only thing it could add and they
  cancel in the delta). **Working set** read directly: `memory.current - inactive_file` (`memory.stat`) at both readings.
- **Charge**: `cleat_resident_memory_charged_bytes` from the worker's `/metrics`, read twice (`m3` before the Pss, `m4` after) and required equal.
- **A usable row** (all checked by `judge.py`, 18 named clauses, each with a known-positive case in `judge_test.py`): held count == N at both readings
  and 0 at baseline; charge equal at both readings and non-zero; the charge is the measured one (not the 24 MiB table figure) and within 3 MiB of the
  engine rows' per-run figure; budget 1 GiB; `cleat_memory_total_bytes == L`; no refusals or evictions; pressure 0; Pss, working set present; swap 0;
  no cgroup `max`/`oom`/`oom_kill` for either container at baseline, held and the end; the worker did not restart; the exact command line, binary and
  wasm hashes; the run-alone check (below). Anything else is dropped and re-run once; a stop-class failure is a readiness stop. **No row was dropped** (eight scheduled rows, eight attempts).
- **`L`** (DERIVED): the soft limit is a fraction of the worker's cgroup working set. One constant `L = 2304 MiB` for every row (a per-N limit would bias the
  slope). **Derivation, as planned**: the peak is live16 N=16, assumed `B_w + 16 x 48 MiB` (48 MiB per run is twice the Go table figure; the engine live16 Pss
  slope is about 17.5), with `B_w` **assumed 600 MiB** before any measurement: 600 + 768 = 1368 MiB; times a safety factor 1.25 = 1710 MiB, which must be at
  most `0.80 x L`, so `L >= 2138 MiB`; `L = 2304 MiB` (`0.80 x L` = 1843.2, 1.35 x the assumed peak). The database is bounded separately at 512 MiB,
  so a row's limit is 2816 MiB. **Observed**: the largest held working set was about **507 MiB** (live16 N=16; `fit.py` prints 506.9),
  a factor of 3.6 below the 1844 MiB soft limit, and no row saw pressure above 0. The assumed baseline was high; the measured worker baseline working
  set is about 182 to 187 MiB.
- **Run-alone rule** (the task owner's decision of 2026-12-14): a row is usable when no *transient* database container (started under 24 h before
  the check) other than this run's own was running at the pre-row, baseline and post-held samples, the neighbours' summed CPU was under 100%, and the
  VM's `MemAvailable` was at least the row's limit (2816 MiB, the sum of the two containers' limits). **Fail-closed, and over the whole window**: every
  `docker ps`, `inspect`, `stats` and `info` read has its status checked and a failed read makes the sample incomplete (never an empty, clean one), and a
  `docker events` stream (container lifecycle) runs from before the first preflight sample to the end of the row. The row is usable only if that stream was
  alive at the end, delivered this row's own pg `create` event (the marker: it proves the stream was attached before the first container the row made), and
  carried no `create`/`start`/`die`/`destroy` of a database or unclassifiable image other than the row's own (`alone_interval`, `judge.py`). **Six standing
  neighbour containers were present at every sample** (four `postgres:17`, one other service and one worker image; ages 1 to 7 days): left untouched; only
  counts, age buckets and image repositories are recorded. Across the eight selected rows (MEASURED, `raw.jsonl`): neighbours' summed CPU 0.4% to 23.5%
  (`alone_pre`/`alone_base`/`alone_post`), `MemAvailable` at the held reading 6.10 to 6.37 GiB, **no neighbour lifecycle event in any row's window**
  (`neighbour_events` is `{}` in all eight), and every row's stream alive with its marker. No row waited.
- **Deadlines** (one monotonic deadline per phase, carried into every docker call): the preflight wait ends at the earlier of `RDPSS_WAIT_S` and the start
  cutoff and is never reset; the row has `RDPSS_ROW_S` (480 s) once the memory gate passes; the scheduler stops after a preflight expiry instead of
  redispatching. Not measured on a real row: no row hit either deadline (see "Not measured").
- **Ledger and cleanup**: every container and directory was written to `ledger/<invocation>` before it was created; each container carried
  `cleat.task`, `cleat.session`, `cleat.run` labels; cleanup removes an entry only when its `cleat.run` label equals the recorded invocation, then
  requires docker to say "No such". Every row's cleanup read `verified`.

## Re-run (from the repository checkout)

```
export RDPSS_DIR=<a scratch directory> RDPSS_DISK_LOW_FLAG=<a path; if it exists the harness stops> CLEW_SESSION=<tag> RDPSS_SHA=<40-hex>
testdata/resident-daemon-pss/run.sh --build        # git archive of RDPSS_SHA, a container build; no pull (both images must be local)
export RDPSS_START_CUTOFF_EPOCH=$(( $(date +%s) + 3600 ))   # no row starts after this
testdata/resident-daemon-pss/run.sh --rows                  # the eight scheduled rows, one retry each
testdata/resident-daemon-pss/run.sh --row live16 4 x --control-unpatched   # the control
python3 -I testdata/resident-daemon-pss/fit.py "$RDPSS_DIR" --export raw.jsonl
testdata/resident-daemon-pss/run.sh --cleanup              # removes only what the ledgers recorded; the recovery after ANY kill of --row/--rows (a TERM is forwarded and cleaned, a KILL is not)
testdata/resident-daemon-pss/selftest.sh                   # no Docker: bash -n, shellcheck, judge_test.py, fit.py --self-test, interrupt_test.sh (shim docker)
testdata/resident-daemon-pss/mutate.sh                     # rule-6 mutants on a copy
```

## Noise, and what the margin means

Baseline Pss moves by up to about 28 MiB between rows with the same configuration (idle N=4: 212.3 and 205.7 MiB; idle N=16: 197.1 and 184.0 MiB; live16 N=16:
201.9 and 190.4 MiB; all eight rows 184.0 to 212.3), while the whole idle signal at N=4 is 25 to 32 MiB. The idle ΔPss slope ranges from 0.79 to 1.87 MiB/run
across the four pairings (spread 1.09), larger than idle T2's **0.58 MiB** margin; live16 slopes range 17.06 to 18.19 (spread 1.13), larger than its **0.12 MiB** margin.
Both T2 verdicts are therefore inside the measurement's noise. T1 holds with a wide margin for both guests (idle 2.9 MiB, live16 3.3 MiB between the charge and
the largest slope). Two reps per cell cannot separate "at the bound" from "just under"; more reps at each N would be needed to say more, and were not run.

## Control

`--row live16 4 x --control-unpatched` deploys the unpatched wasm. It was **unusable, as expected** (re-run 2026-12-15 under the fixed harness):
`abort=held_timeout`, reasons `phases_complete, guest_effective, charge_measured`, class `retry`, cleanup `verified`. The unpatched guest reads `mb` and
`ms` as 0 from the jsonb-rendered input, so it never sleeps and never reaches the held count of 4. This is what shows the staged `field()` change is what
makes the guest hold. Its record is the `live16-4-x` line of `raw.jsonl`.

## Deviations from the contract and the task's plan (stated, not smoothed over)

- **Reduced harness.** The reviewed plan specified about 1,700 lines of code and a fake-Docker end-to-end suite (`fake_docker.py`, cases for worker exit, locks,
  `rows-term`, `build-success`). What shipped is `run.sh`, `drive.py`, `judge.py`, `fit.py`, `judge_test.py`, `interrupt_test.sh` (a shim `docker`: a live
  scheduled row sent TERM, with a removable and with an unremovable container), `selftest.sh` and `mutate.sh`. The row phases and the worker-exit,
  blocked-memory-gate, cleanup-failure and `--rows` progress/cutoff paths are therefore exercised only by the real rows (where none of them fired) and, for
  interrupt and cleanup failure, by the shim test; the pure parts have known-positive cases. **Not run: the contract's `--probe` mode and the fake-Docker
  suite.**
- **Event stream by `docker events` read on a thread**, with the row's own pg `create` as the marker, rather than the planned `WINCH` marker (not measured).
  The stream is attached shortly after the process starts and before the first preflight sample; the sliver between process start and attach is covered by
  the pre-row sample only.
- **No frozen per-mode copies.** Harness files ran from the committed checkout (`ae4a4744`), not from frozen copies.
- A first set of eight rows, taken under a snapshot-only run-alone check, was **discarded** after review and re-run in full; its dry-run and judge history
  is not carried.
- No upstream `fit.py` existed at the built SHA, so `fit.py` is new; `--require-auth=false` on a loopback API (the harness's own client is `curl` inside
  the container); constant `L` rather than the per-N formula; the staged one-hunk guest change above; extra read-only `docker` calls for the run-alone
  samples.

## Not measured

x86-64; non-Go guests; mixed languages; live traffic; signals and promises; other worker sizes or counts (only N = 4 and 16); a real row hitting the row or
preflight deadline; a real worker exit or boot refusal (the classification has unit cases, no real row ever exited); `kill -9` of the scheduler (only
TERM is handled; `--cleanup` is the recovery and was exercised by `interrupt_test.sh` and on a clean ledger).

## Rule-6 mutations (`mutate.sh`)

`bash testdata/resident-daemon-pss/mutate.sh` (MEASURED 2026-12-15): **38 mutants, 38 RED, 0 survived, 0 not applied, 0 broke**; the unmutated run afterwards
printed `judge_test: all passed`, `self-test: all passed`, `interrupt_test: all passed`. Each is a `sed` on a copy; the red line must name the designated case
(a parse error is `BROKE`, not `RED`). Two of the first 26 had survived and were fixed (`guest_effective off`, `fit: rep not distinct`).

The 26 mutants of the first round (every judge clause listed in `mutate.sh`'s `clause` lines, the run-alone classifier, the start envelope, four `fit.py`
guards, disposition re-judging) are unchanged. The twelve added in review round 1:

| mutant (one guard broken in a copy) | the test that went red, and why |
|---|---|
| judge: stability mask off | `FAIL restart_masks_charge`: a restart no longer hides the charge-derived clauses |
| judge: dependency mask off | `FAIL abort_masks_held_inputs`: an abort no longer explains missing inputs |
| clause alone_interval off | `FAIL alone_interval_blocked`: a blocked event window passes |
| judge: a pending attempt no longer stops the cell | `FAIL disposition: a started attempt with no outcome` |
| drive: row guard off | `FAIL row args: N=160 is refused` |
| drive: a failed docker read counts as an empty sample | `FAIL alone: a failed docker read` |
| drive: a neighbour database event does not block | `FAIL events: a database that started and died between snapshots` |
| drive: boot refusal needs no evidence | `FAIL boot_refusal: exit 1 with an unrelated log` |
| drive: dispatch ignores other invocations' ledger entries | `FAIL may_dispatch: a ledger entry` |
| drive: dispatch ignores unresolved attempts | `FAIL may_dispatch: an unresolved started attempt` |
| run.sh: the lock is released although cleanup failed | `FAIL stuck: the lock is KEPT` (the shim test) |
| drive: a child's ledger is not cleaned with its parent | `FAIL stuck: exit 2 (got 143)` (the shim test) |

`resolved-not-rejudged` is the same guard as "disposition trusts the recorded class" in the first round. **Not mutated** (named, since no mutation was run
for them): `blind-first-dispatch` beyond the ledger/pending guards above, `progress-check-off` and `cutoff-optional` (the scheduler's no-progress and
cutoff stops in `cmd_rows`), `exec-refusal-off`, `blocked-unverified` (the memory-gate cleanup check) and `exit-abort-any`: these live in the row/scheduler
code that only a real row or a fake-Docker suite exercises, and neither was run for them. `build_retryable` and the timeout paths are likewise unmutated.

## Guards that ran

- `bash -n` and `shellcheck` on `run.sh`, `selftest.sh`, `mutate.sh`, `interrupt_test.sh`: clean. `selftest.sh`: `judge_test.py` and `fit.py --self-test` pass.
- `scripts/check-doc-consistency.sh`: OK. No Go file is added (the `.txt` is not compiled), so no skip-ledger fragment applies; no production file changed.
