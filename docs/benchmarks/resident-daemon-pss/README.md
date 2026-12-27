# The resident charge against the real `cleat-worker` daemon's Pss (cleat#4426)

Follow-up to PR #5025, which measured Pss only in an engine test process (`testdata/residentcharge-pss/`). Here the quantity is the Pss of the
**`cleat-worker` daemon itself** (PID 1 of its own container), while its resident set holds real Go runs that the worker claimed and executed through
its own API and database. Nothing here changes production code, a charge or an allowance.

**Status of the data (review rounds 1 and 2).** Two earlier campaigns were discarded and are not carried. The first ran under a run-alone check of three snapshots.
The second ran under an event stream that was attached asynchronously, was judged over the whole of its lifetime (including a wait before the passing sample),
and was stopped without proof that it had delivered the events up to the last snapshot. **Every number below is from a third campaign, taken on 2026-12-15 at
commit `2c7a92e2`**: the stream is started with `--since` (the daemon replays what happened before the subscription), only events from the passing
pre-row sample on are judged, and a row is usable only after its own end marker was read back (see "Run-alone rule"). **That campaign's verdict differs from the
second one's on live16 T2** (below): it is reported as measured, not reconciled.

Labels: **MEASURED** = a command run on 2026-12-15 (re-derive with the command given); **DERIVED** = arithmetic on those; **READ** = from code at the
built SHA; **UNMEASURED** = not run. Every number below is MEASURED or DERIVED unless marked otherwise.

## Verdicts

| | idle (mb=0) | live16 (mb=16) |
|---|---|---|
| T1 no under-charge: `min s_charge >= max s_pss` | **PASS** (4.750 vs 2.201 MiB/run) | **PASS** (21.500 vs 17.672 MiB/run) |
| T2 `mean s_charge - mean s_pss <= 4 MiB` | **PASS, gap 3.02 MiB** (4.750 - 1.732) | **FAIL, gap 4.22 MiB** (21.500 - 17.283), 0.22 MiB over |

DERIVED from `fit.py` over the eight selected rows (command below; it exits 1 because of the live16 T2). T1 holds for both guests against the **daemon's** Pss.
**live16 T2 is a FINDING: the charge exceeds the daemon's Pss slope by 4.22 MiB, above the 4 MiB bound.** The engine-process live16 gap was 4.02 MiB (accepted by the task
owner, recorded on #4426); in the daemon it is 4.22 MiB here. **The second campaign (not carried) read 3.88 MiB for live16 and 3.42 for idle**, so the live16 verdict
moved from PASS to FAIL between two campaigns of the same configuration, and idle moved by 0.40 MiB. Read T2 as "at the bound, on either side of it", not as a pass or a
fail with margin: the slope pairings of one campaign already differ by 0.78 MiB for live16 (16.89 to 17.67) and 0.92 for idle (see "Noise"). The absolute-basis gap
(Pss read in absolute terms, not held minus baseline; reported, not gated) is 2.80 MiB for idle and 3.46 for live16.

## Slopes (MiB per held run, `s = (x16 - x4) / 12`, over the four pairings a-c, a-d, b-c, b-d)

| guest | quantity | a-c | a-d | b-c | b-d | mean |
|---|---|---|---|---|---|---|
| idle | delta Pss (held - baseline) | 1.282 | 1.263 | 2.201 | 2.181 | 1.732 |
| idle | charge (`cleat_resident_memory_charged_bytes`) | 4.750 | 4.750 | 4.750 | 4.750 | 4.750 |
| idle | measured size (charge - 1 MiB per run, DERIVED) | 3.750 | 3.750 | 3.750 | 3.750 | 3.750 |
| live16 | delta Pss | 16.894 | 16.972 | 17.594 | 17.672 | 17.283 |
| live16 | charge | 21.500 | 21.500 | 21.500 | 21.500 | 21.500 |
| live16 | measured size (DERIVED) | 20.500 | 20.500 | 20.500 | 20.500 | 20.500 |

The charge matches the engine-process rows exactly (idle 4.75, live16 21.50 MiB per run), so the same wasm produced the same measured size in the
daemon. (`judge.py` ties the per-run charge to those figures within 3 MiB to catch the 24 MiB table fallback; a daemon charge that really differed by
more than 3 MiB would therefore show as a readiness **stop** with no T1/T2 numbers, not as a finding. It did not happen: the charge is identical.)

## Rows (all eight usable at the first attempt; no row waited, none was retried)

| row | Pss base to held (MiB) | charge (MiB) | working set base to held (MiB) |
|---|---|---|---|
| idle N=4 a | 205.5 to 233.1 | 19.0 | 189 to 210 |
| idle N=4 b | 185.8 to 202.3 | 19.0 | 170 to 182 |
| idle N=16 c | 193.3 to 236.3 | 76.0 | 180 to 219 |
| idle N=16 d | 203.3 to 246.0 | 76.0 | 186 to 225 |
| live16 N=4 a | 189.8 to 287.2 | 86.0 | 178 to 271 |
| live16 N=4 b | 197.4 to 286.4 | 86.0 | 184 to 269 |
| live16 N=16 c | 205.1 to 505.2 | 344.0 | 180 to 477 |
| live16 N=16 d | 200.3 to 501.4 | 344.0 | 186 to 484 |

Per row, every recorded field (both smaps readings with `Swap`/`SwapPss` raw, all `/metrics` readings, the `memory.events` of both containers, the
neighbour snapshots and the event-stream summary, stored guest input per run, hashes) is in `raw.jsonl` (one line per classified attempt: the dry run
`idle-4-y`, the eight scheduled rows and the control `live16-4-x`, ten lines, with `usable`, `class`, `reasons`, `selected`; `class` is the one the **current**
`judge.py` gives the recorded row, which is what `fit.py` re-judges). Neighbour image names other than databases are collapsed to `other` in the export.
Re-derive: `python3 -I testdata/resident-daemon-pss/fit.py "$RDPSS_DIR" --export raw.jsonl`.

**Dry run** (`--row idle 4 y --dry-run`, run first, usable, in no schedule and never scored): it exercised the new stream path on a real daemon (820 event lines, both
markers) and recorded the full `cleat_resident_*` and `cleat_memory_*` metric lines (`metric_lines`, 61 lines) that only a dry run keeps.

## Baselines (reported, not gated)

- **The worker's fixed baseline Pss (absolute intercept) is about 210 MiB (idle fits) to 215 MiB (live16 fits).** This is above the 16 MiB finding threshold in the contract
  and is reported as a finding for the owner. The budget is a sum of per-run charges, so it is not gated; the charge does not claim to cover it. The intercept is an
  extrapolation of the absolute readings to N=0 and inherits their row-to-row noise (the baseline reading alone moves by up to 20 MiB between rows of one
  configuration, below); the usable comparison figures are the baseline reading itself (mean 197.6 MiB over the eight rows, 185.8 to 205.5) and the delta-Pss intercepts
  (15.2 MiB idle, 24.0 live16).
- **Comparison with the engine-process baseline (DERIVED).** #5025's `docs/benchmarks/resident-measured-charge/raw.jsonl` at `5858c803` carries
  `pss_base_kb` per row: eight rows, 194.7 to 210.0 MiB, mean 204.7 MiB (anon part 158 to 174 MiB, mean 168 MiB). The daemon's baseline reading here is
  185.8 to 205.5 MiB, mean 197.6 MiB (eight rows). **The daemon's fixed baseline is about the same as the engine test process's** (the means differ by
  7.1 MiB, less than the spread between rows of one configuration in either set). Not recomputed: an engine-process intercept by the
  same fit, and the daemon's anon part (it was not recorded).
- Mean Pss at the baseline reading (after the warm-up run) was 197.0 MiB (idle rows) and 198.1 MiB (live16 rows).
- Cgroup working set at the baseline: mean 181.3 / 182.1 MiB (`B_w`); the plan assumed 600 MiB, so the row bound `L` has more headroom than planned.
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
- **A usable row** (all checked by `judge.py`, 19 named clauses (`len(judge.CLAUSES)`), each with a known-positive case in `judge_test.py`): held count == N at both readings
  and 0 at baseline; charge equal at both readings and non-zero; the charge is the measured one (not the 24 MiB table figure) and within 3 MiB of the
  engine rows' per-run figure; budget 1 GiB; `cleat_memory_total_bytes == L`; no refusals or evictions; pressure 0; Pss, working set present; swap 0;
  no cgroup `max`/`oom`/`oom_kill` for either container at baseline, held and the end; the worker did not restart; the exact command line, binary and
  wasm hashes; the run-alone check (below). Anything else is dropped and re-run once; a stop-class failure is a readiness stop. **No row was dropped** (eight scheduled rows, eight attempts).
- **`L`** (DERIVED): the soft limit is a fraction of the worker's cgroup working set. One constant `L = 2304 MiB` for every row (a per-N limit would bias the
  slope). **Derivation, as planned**: the peak is live16 N=16, assumed `B_w + 16 x 48 MiB` (48 MiB per run is twice the Go table figure; the engine live16 Pss
  slope is about 17.5), with `B_w` **assumed 600 MiB** before any measurement: 600 + 768 = 1368 MiB; times a safety factor 1.25 = 1710 MiB, which must be at
  most `0.80 x L`, so `L >= 2138 MiB`; `L = 2304 MiB` (`0.80 x L` = 1843.2, 1.35 x the assumed peak). The database is bounded separately at 512 MiB,
  so a row's limit is 2816 MiB. **Observed**: the largest held working set was about **484 MiB** (live16 N=16; `fit.py` prints 483.7),
  a factor of 3.8 below the 1844 MiB soft limit, and no row saw pressure above 0. The assumed baseline was high; the measured worker baseline working
  set is about 181 to 182 MiB.
- **Run-alone rule** (the task owner's decision of 2026-12-14): a row is usable when no *transient* database container (started under 24 h before
  the check) other than this run's own was running at the pre-row, baseline and post-held samples, the neighbours' summed CPU was under 100%, and the
  VM's `MemAvailable` was at least the row's limit (2816 MiB, the sum of the two containers' limits). **Fail-closed, and bracketed at both ends**: every
  `docker ps`, `inspect`, `stats` and `info` read has its status checked and a failed read makes the sample incomplete (never an empty, clean one). A
  `docker events` stream (container lifecycle) covers the gaps between the snapshots:
  - **Start**: the stream is started with `--since` a daemon-clock time read before the first preflight sample, so the daemon replays anything between that
    time and the subscription (a transient database that started and stopped in the attach delay cannot be lost). The row's window opens at the **passing**
    pre-row sample (its own `docker info` time, read with the daemon's UTC offset applied); events before it belong to a window that was waited out, are counted
    (`events_before_window`) and not judged. On a row that waits, the neighbour that caused the wait therefore does not make the row unusable.
  - **End**: after the post-held snapshot the row runs `echo rdpss-end-<inv>` in its own pg container and waits (20 s) for that `exec_create` event to come back
    through the stream; only then is the stream stopped. The stream is ordered, so the end marker read back means every earlier event, up to the snapshot,
    reached the reader; a live process alone proves nothing about that.
  - The row is usable only if the stream was alive at the end, delivered this row's own pg `create` (start marker) and the end marker, and carried no
    `create`/`start`/`die`/`destroy` of a database or unclassifiable image other than the row's own in the window (`alone_interval`, `judge.py`).

  **Six standing neighbour containers were present at every sample** (four `postgres:17`, two other images, collapsed to `other` in `raw.jsonl`; ages 1 to 7
  days): left untouched; only counts, age buckets and image repositories are recorded. Across the eight selected rows (MEASURED, `raw.jsonl`): neighbours'
  summed CPU 0.3% to 8.8% (`alone_pre`/`alone_base`/`alone_post`), `MemAvailable` at the held reading 6.07 to 6.36 GiB, **no neighbour lifecycle event in any
  row's window** (`neighbour_events` is `{}` in all eight), and every row's stream alive with both markers. No row waited. Seven of the eight rows show
  `events_before_window` 4: the previous row's own die/destroy events, replayed from just before this row's start; the first row shows 0.
  **Not exercised on a real row: the wait path** (no row waited). It is covered by `judge_test.py` ("a database that came and went BEFORE the passing sample does not
  block") and not by a run with a real neighbour.
- **Deadlines** (one monotonic deadline per phase, carried into every docker call): the preflight wait ends at the earlier of `RDPSS_WAIT_S` and the start
  cutoff and is never reset; the row has `RDPSS_ROW_S` (480 s) once the memory gate passes; the scheduler stops after a preflight expiry instead of
  redispatching. **A docker call that times out is translated at the driver boundary** (`Row.docker`): a call the deadline clipped is `preflight_expired` (not
  counted as a try) or `row_deadline` (retry); any other timeout is `exec_timeout` (retry). It never reaches `finish` as a bare `TimeoutExpired`, which would be a
  permanent `harness_exception`. Exercised by `drive_test.py` through `cmd_row`, cleanup and `--decide`; no real row hit a deadline.
- **Ledger and cleanup**: every container and directory was written to `ledger/<invocation>` before it was created; each container carried
  `cleat.task`, `cleat.session`, `cleat.run` labels; cleanup removes an entry only when its `cleat.run` label equals the recorded invocation, then
  requires the daemon's own not-found reply (`absent()`, see "Recovery lock"). Every row's cleanup read `verified`; no `rdpss-` container remained afterwards.
- **The recovery lock** (what it records, how a stale one is recovered, and what the harness refuses to guess): the next section.
- **Frozen provenance**: the 2026-12-15 rows ran from commit `2c7a92e2` of this branch, with the working tree clean at the time (`git status --short` empty, checked
  immediately before the dry run); `fit.py`'s export changes (collapsing neighbour repositories) came after the rows and do not touch what a row runs.

## Re-run (from the repository checkout)

**UNMEASURED: no real `docker` has run under the gate** (see "Not measured"). The commands below are the intended path; the first real use should be the dry run, which is never scored.

```
export RDPSS_DIR=<a scratch directory> RDPSS_DISK_LOW_FLAG=<a path; if it exists the harness stops> CLEW_SESSION=<tag> RDPSS_SHA=<40-hex>
testdata/resident-daemon-pss/run.sh --build        # git archive of RDPSS_SHA, a container build; no pull (both images must be local)
export RDPSS_START_CUTOFF_EPOCH=$(( $(date +%s) + 3600 ))   # no row starts after this
testdata/resident-daemon-pss/run.sh --row idle 4 y --dry-run              # the dry run (rep y; never scored)
testdata/resident-daemon-pss/run.sh --rows                  # the eight scheduled rows, one retry each
testdata/resident-daemon-pss/run.sh --row live16 4 x --control-unpatched   # the control
python3 -I testdata/resident-daemon-pss/fit.py "$RDPSS_DIR" --export raw.jsonl
testdata/resident-daemon-pss/run.sh --cleanup              # the recovery after any kill: README, Recovery lock (never edit a ledger by hand)
python3 -I testdata/resident-daemon-pss/check_rows.py      # the rows' scoring files and the eight selected rows are what they were scored with (rc 0; T2 printed, never gated)
testdata/resident-daemon-pss/selftest.sh                   # no Docker: bash -n, shellcheck, judge_test.py, drive_test.py (scripted docker), fit.py --self-test, interrupt_test.sh (shim docker)
testdata/resident-daemon-pss/mutate.sh                     # rule-6 mutants on a copy
```

## Recovery lock, ledger and absence (rounds 8-12 of the review)

**Why this section exists.** The first harness (`ec913b40`) took the eight rows' outcomes but left gaps in what a kill could leave behind: a child could start before its
pid was recorded, the ledger was rewritten in place, absence of a container was read from the text "no such", and a recorded start time read in one time zone could be
compared in another. The code below closes those; **no real row was taken under it** (UNMEASURED, see "Not measured"): the shim cases show ordering and recovery, not a real
`docker create` under a gate, a TERM or a killed CLI.

- **Lock files** (`$RDPSS_DIR/lock/`): `pid` (the shell, `pid|start time`), `kids` (the scheduler, the row and every `drive.py` worker: processes that may dispatch or rewrite a
  ledger), `clients` (docker CLIs that may create: `create`, `start`, the build's `run -d`), `observers` (the `docker events` reader), `token` (the invocation), `format`
  (`rdpss-lock-utc-1`, written last). A row's own cleanup checks `clients` only (the reader is live during the blocked memory gate, which must still clean up); the scheduler's
  interrupt path checks `kids` and `clients`; the shell's exit and recovery check all four.
- **A launch gate** (`gate.sh`, `drive.gated_popen`): every such child is started behind a wrapper that reads `go` from a FIFO; the parent records the child's `pid|start time`,
  re-checks that the lock is still its own, writes `inflight` for a create (fsynced) and only then sends `go`. A parent that dies, or cannot record, never sends it: the wrapper
  reads EOF and exits 5. **A TERM never abandons a released creator**: the client is waited for (`TERM deferred`) and its outcome settled before the process exits.
  **Measured while writing the test** (bash 3.2.57): a function call with a redirection (`f 4>&-`) *saves* fd 4 and keeps the FIFO's writer open for the duration, so a
  `trap` that runs `exec 4>&-` inside that call does not close it; the test-only hold therefore puts `4>&-` on its `sleep`, not on the call.
- **Launcher name.** `run.sh` re-executes itself as `rdpss-launcher[<canonical RDPSS_DIR>]` (argv[0] lasts for the process's life), so a paused launcher is findable by
  `pgrep -fl`; `RDPSS_DIR` is canonicalized (`pwd -P`) and limited to `[A-Za-z0-9/._-]` because step 1 below searches with it as a pattern.
- **Process identity is `pid|start time` read with `TZ=UTC LC_ALL=C`** by the shell (`lstart`), by Python (`_ps`) and by the tests, because `ps -o lstart=` prints the caller's
  zone. MEASURED 2026-12-15, a stopped `sleep 60`: ambient `TZ=UTC` `Tue Dec 15 11:08:29 2026`, New York `06:08:29`, Tokyo `20:08:29`; pinned, every reader reads `11:08:29`.
  UTC rather than a TZ-free identity because this host's `ps` has no absolute start field (`etime` drifts); UTC has no DST (DERIVED). **Provenance is marked, not inferred**:
  `lock/format` holds `rdpss-lock-utc-1`, and **only a marked lock is judged by start time**. An unmarked lock (a pre-pin local build's five files, or `ec913b40`'s): `--force-cleanup`
  refuses (`lock/format is not ...` or `an unreadable lock file`), and `lock-verdict` treats it as legacy and frees it only on `No such process`, so a *stopped* launcher's lock is
  kept (case `identity-agrees`, `z3`). **Residual:** an edit that drops the pin but keeps the marker writes marked records in another zone; the case and `selftest.sh`'s `lstart-pin`
  catch it, run time does not.
- **Three-state liveness** (`proc_state`): `dead` only on `No such process` or a start time that was READ, is well formed and differs, of a well-formed record; anything else is
  `unknown` and holds the lock (a failing or timed-out `ps`, a truncated or non-UTF-8 record, `EPERM` with an unreadable start time). The shell and Python share one rule; case
  `pid-parity` runs both on the same bytes (16 fixtures).
- **Ledger.** `format gated-1` is the first line of every ledger this harness writes (published whole: tmp, fsync, link); an unmarked ledger is `ec913b40`'s, where "no
  `inflight`" proves nothing. A create writes `inflight` (fsynced) before `go` and `settled` only when the client never ran, exited 0, or the daemon answered, or the dial failed
  on a socket path that does not exist (`NOT_SENT_RE`, MEASURED). `Cannot connect ...` is **not** treated as not-sent (UNMEASURED: it may follow a sent request), so a create
  against a stopped daemon ends `UNRESOLVED` by design. Rewrites are atomic (tmp + fsync + rename + directory fsync) and re-check the lock at commit.
- **Absence is the daemon's reply, nothing else.** `absent(rc, err, name)` accepts rc 1 and the line `Error response from daemon: No such container: <name>`. **MEASURED**
  (CLI and daemon 29.8.2, read-only, `drive.py capture-absent` -> `inspect-absent.json`): both production argvs, `docker inspect --type container -f '{{index .Config.Labels "cleat.run"}}' <n>`
  and `docker inspect --type container <n>`, print exactly that line on stderr and exit 1 (the second also prints `[]` on stdout); without `--type` the client answers
  `error: no such object` (not accepted); a missing socket prints `failed to connect to the docker API at unix://...: no such file or directory`; a socket with no listener
  prints `Cannot connect to the Docker daemon at unix://...`. The fixture holds no host path. Every row run first checks both replies for a fresh name (`absent-probe`): drift
  refuses the run (`ABSENCE TEXT DRIFT`), a daemon that does not answer is `DOCKER NOT ANSWERING`.
- **`UNRESOLVED` (cleanup rc 3).** A released create whose reply was lost or whose client timed out may still be processed while the process table, `docker events` and `inspect`
  are all quiet. Such an entry is kept (never dropped by a timer, an event or a hand edit); if the container appears, `--cleanup` checks the `cleat.run` label and removes it. In an
  unmarked ledger every `container` line is treated this way.
- **The end marker** is waited for at most until the row deadline (and 20 s); a late marker is a retryable `row_deadline`. Teardown of the events reader is cleanup (`finish()`).

**Recovery after any kill** (`LOCKED:`/`STALE LOCK`/`UNRESOLVED` tell you which). `kill -TERM <shell pid>` to stop a run, never Ctrl-C (SIGINT reaches a released `docker create`).
A named live process: stop it, then `run.sh --force-cleanup`. **When no killable pid is named** (`an unreadable lock file`, `lock/format is not ...`, `no single well-formed
launcher record`, `an unreadable entry`, `identity unreadable`, `a lock file that kept changing`):

0. **One operator serializes every recovery and launch per directory.** From the start of any recovery until it exits, no other `run.sh` runs there and no second recovery
   (`--force-cleanup` frees and re-makes a lock in two steps). A stated residual.
1. **Quiescence** (necessary, never sufficient; each must exit **1**; 0 means wait and re-read): (a) `D=$(cd "$RDPSS_DIR" && pwd -P)`; `pgrep -fl "^rdpss-launcher\[$D\]"`;
   (b) `pgrep -fl 'drive\.py|rdpss-gate'`; (c) `pgrep -fl 'docker (create|start|run) .*rdpss-'`; (d) `pgrep -fl 'docker events --since [0-9]+ --filter type=container --format'`
   (another session's reader matches too: toward waiting). **No search finds a paused legacy (`ec913b40`) launcher** (MEASURED; case `legacy-paused`), which is why step 3 exists.
2. **Reconcile listing**: `docker ps -a --filter label=cleat.task=resident-daemon-pss --format '{{.Names}} {{.Label "cleat.run"}}'`; each line must match a `container <name> <inv>`
   ledger line with that `cleat.run`, or is **not ours**: left alone, reported.
3. **The launcher's exit, positively**: `python3 -I testdata/resident-daemon-pss/drive.py lock-verdict "$RDPSS_DIR"`. **Only** on rc 0 `REMOVABLE:`: `rm -rf "$RDPSS_DIR/lock"`, then
   `run.sh --cleanup` (rc 0, and step 2 shows none of the reconciled names). `NO LOCK` proves nothing; `KEEP:` means step 4.
4. **No ledger line is deleted by hand, on any evidence.** On `KEEP`, leave the old directory and its lock alone and use a new `RDPSS_DIR`; `--cleanup` there only after step 3's
   removal. The rows already exist: this costs nothing.

`RDPSS_TEST_HOLD`, `RDPSS_TEST_CRASH` are test-only (inert unless set to a point and an existing directory). **Residuals:** a manual `rm -rf` of the lock between a create's ownership
check and the create (the fsynced `container` line covers it); overlapping recoveries (above).

**Rows and scoring.** The eight rows were taken at `2c7a92e2` and scored at `ec913b40`; `judge.py` (`fc03358d9a4b`), `fit.py` (`30d4e1365deb`) and `raw.jsonl` (`4f09dc96b11b`) are
byte-identical in this harness (`git hash-object`), and the changes here are process control, ledger records no judge clause reads, the absence test and `harness_commit`
(provenance on new rows, read by no judge). **The rows were not re-run.** `python3 -I testdata/resident-daemon-pss/check_rows.py` re-derives this (rc 0).

## Noise, and what the margin means

Baseline Pss moves by up to about 20 MiB between rows with the same configuration (idle N=4: 205.5 and 185.8 MiB; idle N=16: 193.3 and 203.3 MiB; live16 N=4: 189.8
and 197.4 MiB; live16 N=16: 205.1 and 200.3 MiB; all eight rows 185.8 to 205.5), while the whole idle signal at N=4 is 17 to 28 MiB. The idle ΔPss slope ranges from 1.26 to
2.20 MiB/run across the four pairings (spread 0.94), larger than idle T2's **0.98 MiB** margin; live16 slopes range 16.89 to 17.67 (spread 0.78), larger than its
**-0.22 MiB** margin (a fail). Both T2 verdicts are therefore inside the measurement's noise, and the live16 one has already changed sign between two campaigns
(3.88 earlier, 4.22 here). T1 holds with a wide margin for both guests (idle 2.5 MiB, live16 3.8 MiB between the charge and the largest slope). Two reps per cell
cannot separate "at the bound" from "just over or under"; more reps at each N would be needed to say more, and were not run.

## Control

`--row live16 4 x --control-unpatched` deploys the unpatched wasm. It was **unusable, as expected**: `abort=held_timeout`, reasons `phases_complete,
guest_effective, charge_measured`, class `retry`, cleanup `verified`. The unpatched guest reads `mb` and `ms` as 0 from the jsonb-rendered input, so it never
sleeps and never reaches the held count of 4. This is what shows the staged `field()` change is what makes the guest hold. Its record is the `live16-4-x` line of
`raw.jsonl`. (Rep `x` is accepted only with `--control-unpatched` and rep `y` only with `--dry-run`, so neither can share a scheduled cell's attempt history or
be scored: `validate_row_args`.)

## Deviations from the contract and the task's plan (stated, not smoothed over)

**These items are accepted as disclosed deviations by the contract revision of 2026-12-15 (round 8); they are recorded here, not described as delivered.** They are stated in the PR body too.

- **`--probe` (the throwaway mechanism probe): not delivered.** No probe mode exists. The mechanisms it was to check cheaply (the `--since` replay, the exec marker, the
  `lstart` pid identity) were instead checked by hand on this host and by the real dry run, which is not the same evidence.
- **The dry-run row: delivered, once.** `idle-4-y` ran first, was usable, and is the first line of `raw.jsonl`. It is a single row of one configuration, not a sweep
  of every mode; the history of the earlier campaigns' dry runs is not carried.
- **Frozen per-mode copies: not delivered.** Harness files ran from the committed checkout (`2c7a92e2`, clean tree), not from frozen copies of only the files a mode reads.
- **The fake-Docker suite: partly delivered.** What shipped is `drive_test.py` (a scripted `docker`: one call's timeout translation, preflight expiry through
  `cmd_row`, a health-phase worker exit with the log read timing out, with an unrelated log, and with a log naming a refused flag, each through cleanup, the
  attempt record and `--decide`; an exec timeout with the worker running; and the gated harness's ownership, identity, liveness, ledger, absence, gate and end-marker units) and
  `interrupt_test.sh` (a shim `docker`; 29 cases: TERM, a container that cannot be removed, KILL of the shell, KILL of the shell or scheduler at the launch boundary, a hung and a
  delayed create, TERM while a create is released, a stopped launcher read through a `ps` that fails or answers wrongly, a time zone that differs between writer and reader, a
  killed reconciliation worker, a left-over events reader, a paused legacy launcher, shell/Python parity on 16 lock fixtures). **Not covered by either**: the warm-up and held phases, the blocked-memory-gate loop beyond its cleanup, the start-envelope validation against a fake
  worker (the envelope is checked against the real worker by the real rows), and the end-marker wait inside a whole row.
- **`--rows` does not require a usable dry run** first. The dry run (`idle-4-y`) was taken, once, and is in `raw.jsonl`.
- **Mutations the contract names and that were not run (no mutation run):** `blind-first-dispatch`, `progress-check-off`, `cutoff-optional`, `exec-refusal-off`,
  `blocked-unverified`, `exit-abort-any`. They live in row/scheduler code neither the scripted docker nor a real row exercises; none is described as delivered.
- **Reduced harness.** The reviewed plan specified about 1,700 lines of code; what shipped is `run.sh`, `drive.py`, `judge.py`, `fit.py`, `judge_test.py`,
  `drive_test.py`, `interrupt_test.sh`, `selftest.sh` and `mutate.sh`. The row phases beyond the ones above are exercised only by the real rows.
- **Event stream by `docker events` read on a thread**, with `--since` replay, the row's own pg `create` as the start marker and an `exec` in the row's own pg as
  the end marker, rather than the planned `WINCH` marker (not measured).
- A first and a second set of eight rows were **discarded** after review and re-run in full; their dry-run and judge history is not carried.
- No upstream `fit.py` existed at the built SHA, so `fit.py` is new; `--require-auth=false` on a loopback API (the harness's own client is `curl` inside
  the container); constant `L` rather than the per-N formula; the staged one-hunk guest change above; extra read-only `docker` calls for the run-alone
  samples.
- `docker info` prints the daemon's local time with an offset; the earlier harness read it as UTC, which skews neighbour ages by the offset (conservatively:
  younger). Fixed (`docker_time_ns`); no recorded verdict depended on it, since every neighbour is days old.

## Not measured

x86-64; non-Go guests; mixed languages; live traffic; signals and promises; other worker sizes or counts (only N = 4 and 16); a real row hitting the row or
preflight deadline; a row that waits for a neighbour; a real worker exit or boot refusal (the classification has scripted-docker cases, no real row exited); the
`--probe` mode (not built); **a real row under the gated harness** (no row was taken after the gate, lock and ledger changes: the shim cases show ordering and recovery,
not a real `docker create` under a gate, a TERM or a killed CLI); `fsync` durability of the ledger (the crash cases kill the process, not the machine); the time-zone pin on Linux `ps`
(not used: the rows ran in a container and this host is macOS).

## Rule-6 mutations (`mutate.sh`)

`bash testdata/resident-daemon-pss/mutate.sh`. **How the original 99 was produced (MEASURED 2026-12-15): one full run of the script as it then stood, plus a separate `MUT_ONLY` run of the 13 later `O`
mutants; `mutate.sh` as committed has never been run to completion in a single invocation, and the full run predates the later mutants and the test edits made with them.** Per run: all red, 0 survived,
0 not applied, 0 broke; the unmutated run afterwards printed `judge_test: all passed`, `drive_test: all passed`, `self-test: all passed`, `interrupt_test: all passed`. After review round 1, five more
mutants (O29-O33, one per fix of that round) and, after review round 2, two more (O34, O35) were run with `MUT_ONLY='^O(29|30|31|32|33|34|35)'` only, **at a revision the task's artifacts do not record**
(it was "this head" of that branch, with no sha written down). **The counts are derived, not carried** (the figures this paragraph used to state, 106 mutants and "18 the optional `O` set", were a census of a growing population,
and the second was wrong beside the 20 `O` rows the table listed): `grep -c '^lit "O[0-9]' mutate.sh` (the optional `O` set), `grep -c '^lit "M' mutate.sh` (the round 8-12 `M` set), `grep -Ec '^(mutant|clause) ' mutate.sh`
(the earlier rounds' `sed` and `clause` mutants) and `grep -c '^lit ' mutate.sh` (every literal-replacement mutant). At `cc206d084` they print 21, 38, 48 and 59, that is 107 mutants (cleat#5063 added O36, a gated create that does not
forward the row's deadline, which `drive_test.py` pins with the `deadline:` rows). (`MUT_ONLY=<regex>` runs the mutants whose name matches, `sed` and `lit` alike.) A mutated copy that does not parse (`bash -n`, `compile()`) is `BROKE` before any test runs, for `lit` and `sed` mutants alike
(until round 1 only the `sed` ones were screened, so a `lit` mutant that did not parse could score `RED` whenever the designated case name appeared: which of the `lit` mutants that happened to, if any, is UNMEASURED).
The red line must name the designated case (a parse error or a crash is `BROKE`, not `RED`: **O25 was BROKE
once** (its first form removed the guard and crashed on `int("abc")`), and was rewritten to return `dead` instead, which went red on `liveness: a malformed record and a truncated start are unknown`).

**Round 8-12 mutants (`M`), each red for the stated reason** (a case or unit that exists only for that guard; `lit` replaces one literal, and a literal that occurs other than once is `NOT APPLIED`):

| mutant | red line (why) |
|---|---|
| M1 no launch gate for `kids` / M2 dispatch ungated | `launch-shell`, `launch-sched`: the child ran before it was recorded |
| M3 release before record | `gated: recorded before release`: the command wrote before its pid was in the lock |
| M4 create ungated / M14 no `inflight` / M16 no `inflight` before `go` (shell) | `create-hang`, `late-create`, `gate-inflight`: a hung or late create was not visible to recovery |
| M5 lock read once / M12 incomplete snapshot / M11, M13 `unknown` read as dead / M22 `ps` status ignored / M35 malformed fresh identity | `kids-reread`, `lock-file-missing`, `ps-fails-live`, `liveness:`: the lock was judged free on a read that could not prove it |
| M7 TERM abandons the client / M26 TERM not deferred / O20 settle not deferred | `gated: TERM waits for the client`, `TERM after release`, `TERM during settle` |
| M8, M9 marker wait fixed at 20 s / late lines counted / O13 sleep not injected | `end marker: late, capped`, `late, oversleep`, `on time` |
| M10 `fwd` keeps the gate writer | `term-gate-clients: the driver exits within 5 s` |
| M15 unresolved create dropped / M31 pre-gate ledger read as gated / M25 absence by substring / O16 / O18 | `cleanup: unresolved`, `legacy ledger`, `transport error`, `not sent settles`, `lock lost before commit` |
| M17 handler ignores `LIVE` / M18 shell launcher guard off / M19 scheduler guard off / M23 observer not recorded / M24 reconciliation ungated / M21 row cleanup counts observers | `term-after-go`, `kill-sched-after-go`, `rows: descendant guard`, `observer-left`, `recon-orphan`, `cleanup: observer live` |
| M20 ledger rewritten in place | `ledger-crash mid_write: byte-identical` |
| M27, M29 launcher not findable / directory not canonical / O22 name not enforced | `launch-shell` (and `(b)`) |
| M28 no drift probe / M30 fault probes unpinned / O21, O23 | `absent-probe:`, `capture-absent: (a)`, `(b)` |
| M32 unreadable pid removable / M33, M34 pid or truncated record / O27, O28 | `legacy-paused (a)`, `pid-parity` (16 fixtures on both paths; the non-UTF-8 row must not crash; an unreadable token is refused) |
| **M36, M37 identity unpinned (shell / Python) / M38, M39 marker ignored** | `identity-agrees`: the round-12 TZ finding. M36/M37 go red on (a) (this host's ambient zone is not UTC) and on (c) `R = R'`; M38/M39 on `z3` |
| O14, O15, O25, O26 | `eperm-recycled`, `liveness:`, `identity:` |

Earlier (review round 2) mutants, kept:

| mutant (one guard broken in a copy) | the test that went red, and why |
|---|---|
| a deadline-clipped docker timeout is not the deadline | `FAIL docker: a call clipped by the preflight deadline ... is preflight_expired`: it came out as something else |
| an ordinary docker timeout is not translated | `FAIL docker: an ordinary timeout ... is a retryable exec_timeout`: a bare `TimeoutExpired` escaped (the permanent `harness_exception` path) |
| a failed log read replaces the recorded worker exit | `FAIL health-phase worker exit, exit with the log read timing out`: the exit was lost to the log's exception |
| a worker exit is never upgraded to a boot refusal | `FAIL health-phase worker exit, exit with a log that names a refused flag`: stayed a retry |
| events before the passing sample count | `FAIL events: a database that came and went BEFORE the passing sample`: a waited-out neighbour blocked the row |
| the end marker is not required (`interval_ok`) | `FAIL alone_interval_no_end_marker`: a stream with no end marker passed |
| the end marker is never matched | `FAIL events: both markers`: a present end marker was not seen |
| a daemon-local offset is ignored | `FAIL docker_time`: the offset was dropped |
| a scheduled rep accepts a mode flag | `FAIL row args: a control or a dry run under a scheduled rep` |
| fit: a dry run is selected for scoring | `FAIL 13` in `fit.py --self-test` |
| run.sh: the lock reads only the shell's pid | `FAIL kill: --force-cleanup refuses while they live` (KILL of the shell) |
| O29 scheduler attempt id from a whole-second clock | `FAIL scheduler: two fast failures in one clock second`: two attempts shared a key, a third was dispatched |
| O30 build directory records dropped beside an unresolved container | `FAIL cleanup: unresolved build container`: the removed directory's record was dropped |
| O31 the ledger writer does not re-prove ownership | `FAIL ledger_add: under a lock that does not name this writer` |
| O32 the shell's ledger writer released before it is recorded | `FAIL ledger-writer (a)`: the writer was not in `lock/kids` (also refused by `assert_owner`, so (a) fails on the missing entry as well: the red is not for the recording alone) |
| O33 a client released after its deadline | `FAIL run(): a gated create whose registration eats the budget` |
| O34 directory records checked before the containers | `FAIL cleanup: a delayed create lands before the container's first inspect`: the bind source the late create recreated was left behind |
| O35 the gate ignores the caller's absolute deadline | `FAIL run(): the caller's absolute deadline already passed`: the create was released |
| O36 a gated create does not forward the row's deadline | `FAIL deadline: a gated create before the gate passes carries the preflight deadline`: `Row.docker` dropped `kw["deadline"] = d`, so `run()` was never told the absolute deadline (the O35 case covers `run()` itself; this one covers the call that feeds it) |

**no mutation run** (named, since none was run): `blind-first-dispatch`, `progress-check-off`, `cutoff-optional`, `exec-refusal-off`, `blocked-unverified`, `exit-abort-any` (the six the
contract revision of round 8 accepted as not run; they live in row/scheduler code neither the scripted docker nor a real row exercises). Not mutated either: **M6** (retired: `lstart`'s
empty check is gone, `entry_ok` refuses `pid|`; M35 covers it), **O17, O19, O24** (their cases, `identity-agrees (b)`, `legacy-paused (c)`, were not written: time), the end-marker
emission inside `Row.execute`, and `build_retryable`.

## Guards that ran

- `bash testdata/resident-daemon-pss/selftest.sh` (rc 0): `bash -n` and `shellcheck` on `run.sh`, `gate.sh`, `selftest.sh`, `mutate.sh`, `interrupt_test.sh` (clean); `lstart-pin` (every `-o lstart=` read is pinned
  to `TZ=UTC` or marked `# unpinned on purpose`; it enumerates with `git ls-files -co` so a new file is read, requires `gate.sh`, `drive.py` and `interrupt_test.sh` in the set, and its
  known-positive is a temp file it must report); `check_rows.py`; `judge_test.py`; `drive_test.py`; `fit.py --self-test`; `interrupt_test.sh` (29 cases).
- `bash testdata/resident-daemon-pss/mutate.sh`: above. **Run to completion once, in one invocation, on this tree (MEASURED 2026-12-27, revision `cc206d084`, the commit that added O36; macOS, 704 s):**
  `rc=0`, 107 `RED` lines (`grep -cE '^RED' `), none `SURVIVED`, `NOT APPLIED` or `BROKE`, and the unmutated block after the mutants printed `judge_test: all passed`, `drive_test: all passed`, `self-test: all passed`,
  `interrupt_test: all passed` and `restore: working tree identical to the index`. Any later edit to `drive.py`, `drive_test.py` or `mutate.sh` makes that a statement about `cc206d084`, not about the head. **A deliberately failing
  baseline prints `BASELINE RED` and exits non-zero (MEASURED 2026-12-27, in a copy with one added `chk("...", False)` in `drive_test.py`, `MUT_ONLY='^$' bash mutate.sh`):** `drive_test: FAIL deliberately failing baseline assertion`,
  `BASELINE RED (rc=1): python3 -I "$here/drive_test.py"`, script `rc=1`; the same copy with the assertion removed exits `rc=0`. (Before this, the `BASELINE RED` branch had never been exercised.)
- `bash scripts/check-doc-consistency.sh`: OK. No Go file is added (the `.txt` is not compiled), so no skip-ledger fragment applies; no production file changed.
- `grep -cE 'no owner revision records|requires docker to say "No such"|The lock covers the scheduler' docs/benchmarks/resident-daemon-pss/README.md` -> **0** (3 on `ec913b40`'s README, MEASURED).
