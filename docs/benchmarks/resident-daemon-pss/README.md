# The resident charge against the real `cleat-worker` daemon's Pss (cleat#4426)

Follow-up to PR #5025, which measured Pss only in an engine test process (`testdata/residentcharge-pss/`). Here the quantity is the Pss of the
**`cleat-worker` daemon itself** (PID 1 of its own container), while its resident set holds real Go runs that the worker claimed and executed through
its own API and database. Nothing here changes production code, a charge or an allowance.

Labels: **MEASURED** = a command run on 2026-12-15 (re-derive with the command given); **DERIVED** = arithmetic on those; **READ** = from code at the
built SHA; **UNMEASURED** = not run. Every number below is MEASURED or DERIVED unless marked otherwise.

## Verdicts

| | idle (mb=0) | live16 (mb=16) |
|---|---|---|
| T1 no under-charge: `min s_charge >= max s_pss` | **PASS** (4.750 vs 1.218 MiB/run) | **PASS** (21.500 vs 17.893 MiB/run) |
| T2 `mean s_charge - mean s_pss <= 4 MiB` | **PASS, gap 3.97 MiB** (4.750 - 0.779) | **PASS, gap 3.92 MiB** (21.500 - 17.582) |

DERIVED from `fit.py` over the eight selected rows (command below). Both guests pass T1 and T2 against the **daemon's** Pss. The engine-process
live16 gap was 4.02 MiB (accepted by the task owner, recorded on #4426); in the daemon it is 3.92 MiB. **The idle T2 margin is 0.03 MiB, inside this
measurement's noise** (see "Noise"): read idle T2 as "at the edge", not as a comfortable pass.

## Slopes (MiB per held run, `s = (x16 - x4) / 12`, over the four pairings a-c, a-d, b-c, b-d)

| guest | quantity | a-c | a-d | b-c | b-d | mean |
|---|---|---|---|---|---|---|
| idle | delta Pss (held - baseline) | 1.000 | 0.341 | 1.218 | 0.559 | 0.779 |
| idle | charge (`cleat_resident_memory_charged_bytes`) | 4.750 | 4.750 | 4.750 | 4.750 | 4.750 |
| idle | measured size (charge - 1 MiB per run, DERIVED) | 3.750 | 3.750 | 3.750 | 3.750 | 3.750 |
| live16 | delta Pss | 17.691 | 17.272 | 17.893 | 17.474 | 17.582 |
| live16 | charge | 21.500 | 21.500 | 21.500 | 21.500 | 21.500 |
| live16 | measured size (DERIVED) | 20.500 | 20.500 | 20.500 | 20.500 | 20.500 |

The charge matches the engine-process rows exactly (idle 4.75, live16 21.50 MiB per run), so the same wasm produced the same measured size in the
daemon. Absolute-basis gaps (Pss read in absolute terms rather than held minus baseline, reported not gated): idle 2.93 MiB, live16 4.19 MiB.

## Rows (all eight usable at the first attempt; `live16-16-z` is a dry run, no schedule slot)

| row | Pss base to held (MiB) | charge (MiB) | working set base to held (MiB) |
|---|---|---|---|
| idle N=4 a | 194.7 to 223.4 | 19.0 | 175 to 202 |
| idle N=4 b | 190.4 to 216.5 | 19.0 | 179 to 198 |
| idle N=16 c | 199.4 to 240.1 | 76.0 | 185 to 224 |
| idle N=16 d | 210.8 to 243.6 | 76.0 | 192 to 222 |
| live16 N=4 a | 207.8 to 300.2 | 86.0 | 184 to 275 |
| live16 N=4 b | 199.5 to 289.5 | 86.0 | 187 to 269 |
| live16 N=16 c | 200.7 to 505.5 | 344.0 | 170 to 474 |
| live16 N=16 d | 199.8 to 499.5 | 344.0 | 186 to 482 |

Per row, every recorded field (both smaps readings with `Swap`/`SwapPss` raw, all `/metrics` readings, the `memory.events` of both containers, the
neighbour snapshots, stored guest input per run, hashes) is in `raw.jsonl` (one line per classified attempt, usable or dropped, with `usable`, `class`,
`reasons`, `selected`). Re-derive: `python3 -I testdata/resident-daemon-pss/fit.py "$RDPSS_DIR" --export raw.jsonl`.

## Baselines (reported, not gated)

- **The worker's fixed baseline Pss (absolute intercept) is about 213 MiB (idle fits) to 226 MiB (live16 fits).** This is above the 16 MiB
  finding threshold in the contract and is reported as a finding for the owner. The budget is a sum of per-run charges, so it is not gated; the
  charge does not claim to cover it. For comparison the engine-process rows' baseline is in PR #5025 (UNMEASURED here: not re-read).
- Mean Pss at the baseline reading (after the warm-up run) was 198.8 MiB (idle rows) and 202.0 MiB (live16 rows). ΔPss intercepts 24.3 and 20.9 MiB.
- Cgroup working set at the baseline: mean 182.8 / 181.9 MiB (`B_w`); the plan assumed 600 MiB, so the row bound `L` has more headroom than planned.
- The `cleat_memory_*` gauges are **last dispatch-tick** values (the monitor caches for 2 s and the gauges are written at the top of each dispatch
  tick; an idle worker sleeps k x `--poll` up to about 3 s, longer under by-pass: READ at the built SHA, `setup.go`), so they corroborate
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
  wasm hashes; the run-alone check (below). Anything else is dropped and re-run once; a stop-class failure is a readiness stop. **No row was dropped.**
- **`L`** (DERIVED): the soft limit is a fraction of the worker's cgroup working set. One constant `L = 2304 MiB` for every row (a per-N limit would bias the
  slope). Soft limit `0.80 x L = 1844 MiB`; the largest held working set was **482.5 MiB** (live16 N=16), a factor of 3.8 below it, and no row saw
  pressure above 0. The plan's assumed baseline of 600 MiB was high; the measured worker baseline working set is about 182 MiB.
- **Run-alone rule** (the task owner's decision of 2026-12-14): a row is usable when no *transient* database container (started under 24 h before
  the check) other than this run's own was running at the pre-row, baseline and post-held samples, the neighbours' summed CPU was under 100%, and the
  VM's `MemAvailable` was at least the row's limit (2816 MiB, the sum of the two containers' limits). **Six standing neighbour containers were present
  at every sample** (four `postgres:17`, one other service and one worker image; ages 1 to 7 days; summed CPU 0.4% to 8.5%): left untouched; only
  their counts, age buckets and image repositories are recorded. `MemAvailable` at the held reading was 6.2 to 6.5 GiB. No row waited.
- **Ledger and cleanup**: every container and directory was written to `ledger/<invocation>` before it was created; each container carried
  `cleat.task`, `cleat.session`, `cleat.run` labels; cleanup removes an entry only when its `cleat.run` label equals the recorded invocation, then
  requires docker to say "No such". Every row's cleanup read `verified`.

## Re-run (from the repository checkout)

```
export RDPSS_DIR=<a scratch directory> RDPSS_DISK_LOW_FLAG=<a path; if it exists the harness stops> CLEW_SESSION=<tag> RDPSS_SHA=<40-hex>
testdata/resident-daemon-pss/run.sh --build        # git archive of RDPSS_SHA, a container build; no pull (both images must be local)
export RDPSS_START_CUTOFF_EPOCH=$(( $(date +%s) + 3600 ))   # no row starts after this
testdata/resident-daemon-pss/run.sh --row live16 16 z --dry-run   # optional first row; z, y and x are in no schedule
testdata/resident-daemon-pss/run.sh --rows                  # the eight scheduled rows, one retry each
testdata/resident-daemon-pss/run.sh --row live16 4 x --control-unpatched   # the control
python3 -I testdata/resident-daemon-pss/fit.py "$RDPSS_DIR" --export raw.jsonl
testdata/resident-daemon-pss/run.sh --cleanup              # removes only what the ledgers recorded
testdata/resident-daemon-pss/selftest.sh                   # no Docker: bash -n, shellcheck, judge_test.py, fit.py --self-test
testdata/resident-daemon-pss/mutate.sh                     # rule-6 mutants on a copy
```

## Noise, and what the margin means

Baseline Pss moves by up to about 20 MiB between rows with the same configuration (idle N=4: 194.7 and 190.4 MiB; idle N=16: 199.4 and 210.8 MiB; all
eight rows 190.4 to 210.8), while the whole idle signal at N=4 is 26 to 29 MiB. The idle ΔPss slope therefore ranges from 0.34 to 1.22 MiB/run across the four pairings, and **idle T2's 0.03 MiB
margin is smaller than that spread**. T1 holds with a wide margin for both guests (idle 3.5 MiB, live16 3.6 MiB between the charge and the largest
slope); the T2 verdict for live16 is steadier (slopes 17.27 to 17.89, spread 0.6 MiB/run) and passes with 0.08 MiB to spare. Two reps per cell cannot
separate "at the bound" from "just under"; more reps at each N would be needed to say more, and were not run.

## Control

`--row live16 4 x --control-unpatched` deploys the unpatched wasm. It was **unusable, as expected**: `abort=held_timeout`, reasons `phases_complete, guest_effective, charge_measured`. The unpatched guest reads `mb` and
`ms` as 0 from the jsonb-rendered input, so it never sleeps and never reaches the held count of 4 (the worker's own `cleat_resident_runs` stayed 0).
This is what shows the staged `field()` change is what makes the guest hold; the stored input of the control run is in `raw.jsonl` (`live16-4-x`).

## Deviations from the contract and the task's plan (stated, not smoothed over)

- **Reduced harness.** The reviewed plan specified about 1,700 lines of code, a fake-Docker end-to-end suite (`fake_docker.py`, `selftest.sh` cases for
  worker exit, locks, `rows-term`, `build-success`, and so on) and a Docker event stream. What shipped is `run.sh`, `drive.py`, `judge.py`,
  `fit.py`, `judge_test.py`, `selftest.sh` (no Docker) and `mutate.sh`. The row logic of `drive.py` is therefore exercised only by the real rows that
  ran, not by an isolated test; the pure parts (judge clauses, parsers, run-alone classifier, start envelope, disposition, fit) have known-positive cases.
- **No Docker event stream.** The run-alone check is three read-only samples (`docker ps`/`inspect`/`stats`; before pg exists, at baseline, after the
  held reading), not a continuous stream, so a neighbour that started and stopped between samples is not seen. `docker events` shape and the
  `WINCH` marker were not measured.
- **No `--probe` mode and no frozen per-mode copies.** The mechanism probe was not run (its checks were exercised by the rows themselves: the `smaps`
  read, `memory.events`, the `container:` network join, the cgroup namespace `private` read, `MemTotal`). Harness files were run from the committed
  checkout (commit `74f4c225`), not from frozen copies, and `fit.py` was edited after the rows (only to report, not fail on, a re-judged dry run).
- **A judge defect found by the dry run and repaired.** `alone` required this run's two containers to be excluded at the pre-row sample, before either
  existed. The dry run (`live16-16-z`, recorded `retry`) re-judges `usable` under the repaired `judge.py`; it is in no schedule and `fit.py` reports it as
  a note. Two earlier dry-run attempts (`live16-16-y`) were harness defects (the health poll gave up on a booting worker; the workflow's finished status
  is `done`, not `completed`), fixed before any scheduled row. No scheduled row was recorded under a defective judge.
- No upstream `fit.py` existed at the built SHA, so `fit.py` is new; `--require-auth=false` on a loopback API (the harness's own client is `curl` inside
  the container); constant `L` rather than the per-N formula; the staged one-hunk guest change above; extra read-only `docker` calls for the run-alone
  samples.

## Not measured

x86-64; non-Go guests; mixed languages; live traffic; signals and promises; other worker sizes or counts (only N = 4 and 16); the harness's behaviour
under worker exit, interrupt or cleanup failure (no fault-injection test ran; `--cleanup` was exercised only on a clean ledger and after one
case-sensitivity defect in the first build's cleanup).

## Rule-6 mutations (`mutate.sh`)

`bash testdata/resident-daemon-pss/mutate.sh` (MEASURED 2026-12-15): 26 mutants, **26 RED, 0 survived, 0 not applied, 0 broke**. Each is a `sed` on a copy;
the run is of the designated case and the red line must name that case (a compile or parse error is reported `BROKE`, not `RED`). Two mutants first
SURVIVED and were fixed before the table below: `guest_effective off` (the clause's `True or` bound only the first arm of a conditional expression, so
the clause was moved into a function and the mutant re-applied) and `fit: rep not distinct` (case 1 gave every rep identical values; case 5b now gives rep
b different values and asserts the slope pairing). The unmutated run afterwards printed `judge_test: all passed` and `self-test: all passed`.

| mutant (one guard broken in a copy) | result | the test that went red, and why |
|---|---|---|
| clause held_count off | RED | `FAIL held_count: want ['held_count']/retry got []/usable |
| clause charge_stable off | RED | `FAIL charge_stable: want ['charge_stable']/retry got []/usable |
| clause budget_fixed off | RED | `FAIL budget_wrong: want ['budget_fixed']/stop got []/usable |
| clause charge_measured off | RED | `FAIL charge_fallback_live16: want ['charge_measured']/stop got []/usable |
| clause guest_effective off | RED | `FAIL charge_fallback_idle: want ['guest_effective', 'charge_measured']/stop got ['charge_measured']/stop |
| clause swap off | RED | `FAIL swap: want ['swap']/retry got []/usable |
| clause cgroup_max off | RED | `FAIL cgroup_max: want ['cgroup_max']/retry got []/usable |
| clause alone off | RED | `FAIL alone: want ['alone']/retry got []/usable |
| clause ws_present off | RED | `FAIL ws_missing_base: want ['ws_present']/retry got []/usable |
| clause pss_present off | RED | `FAIL pss_missing_held: want ['pss_present']/retry got []/usable |
| clause identity_config off | RED | `FAIL binary_hash_differs: want ['identity_config']/stop got []/usable |
| clause guest_requested off | RED | `FAIL stored_input_wrong: want ['guest_requested']/stop got []/usable |
| clause monitor_total off | RED | `FAIL monitor_total_vm: want ['monitor_total']/stop got []/usable |
| clause no_refusals off | RED | `FAIL evicted_mid_row: want ['no_refusals']/retry got []/usable |
| clause under_soft_limit off | RED | `FAIL pressure_m4: want ['under_soft_limit']/retry got []/usable |
| clause worker_restart off | RED | `FAIL restart_final_only: want ['worker_restart']/retry got []/usable |
| own containers not excluded from neighbours | RED | `FAIL alone: own busy containers and standing old postgres are not neighbours that block |
| alone: transient DB window 24h -> 0 | RED | `FAIL alone: a 5-minute-old postgres blocks (transient_db |
| start envelope loses entry_point | RED | `FAIL start_body: byte-exact envelope |
| start envelope flat (no nested input) | RED | `FAIL start_body: byte-exact envelope |
| fit: T1 comparison off | RED | `FAIL 2 under-charge: T1 idle FAIL, T2 idle PASS gap -0.25, exit 1 |
| fit: T2 bound 4 -> 99 | RED | `FAIL 3 over-charge: T2 idle FAIL gap 5.00, T1 idle PASS, live16 PASS, exit 1 |
| fit: slope divisor 12 -> 11 | RED | `FAIL 1 both pass, gaps 3.25/3.50, baseline 100.0, exit 0 |
| fit: rep not distinct (first row of any rep) | RED | `FAIL 5b distinct reps: slopes pair a and b with c and d separately |
| fit: swap field unchecked | RED | `FAIL 8 a non-zero SwapPss is UNMEASURED, exit 2 |
| judge: disposition trusts the recorded class | RED | `FAIL disposition: a recorded usable row that fails now is re-judged, not done |

**Not mutated** (no test exists for them; see Deviations): the cleanup, lock, ledger, scheduler, `build_retryable`, timeout and abort-classification
paths of `run.sh`/`drive.py`, and the `row` phase sequence itself. Those ran only in the real rows.

## Guards that ran

- `bash -n` and `shellcheck` 0.11.0 on `run.sh`, `selftest.sh`, `mutate.sh`: clean. `selftest.sh`: `judge_test.py` and `fit.py --self-test` pass.
- `scripts/check-doc-consistency.sh`: OK. No Go file is added (the `.txt` is not compiled), so no skip-ledger fragment applies; no production file changed.
