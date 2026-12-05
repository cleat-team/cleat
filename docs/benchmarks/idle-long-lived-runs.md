# Idle long-lived runs: p99 update latency, idle CPU, and wake-up cost (cleat#4554)

**A report, not a gate.** The ceiling in §4 is an acceptance bar for the "one run per business object"
profile. Nothing fails CI on it.

Measured 2026-12-04/05 by `testdata/idle-scale/row.py` and `idle_wake_cost_test.go` (`-tags wakecost`;
it has since moved from `tests/scale/` to `cleat/wasmtest/`, see §7) at
`38268ed786ade633fc7169edac0fc0848007b8fd`. Every claim carries **READ** (read in
code or a document at a named place, not run), **MEASURED** (run here; the command and its output are in
the PR body and re-derivable from §8), or **UNMEASURED** (not measured; what would measure it is named).
Rows that could not establish their preconditions are published as UNMEASURED with the reading that
stopped them, never as a pass.

**The machine was shared and busy.** The 1-minute load average was 7.4 to 10.5 during these rows (10 CPUs,
24 GiB, several other tasks running). Every latency here is therefore **inflated by contention** and is
not a quiet-host figure; the comparison across N and the "nothing polls" conclusion are unaffected, and
the ceiling derived in §4 is correspondingly conservative. The load at each row is in the raw rows.

---

## 0. The answers, short

1. **p99 time-to-settled-promise, N = 1000, database clock** — **Go 635 ms**, **Python 566 ms**; p50 57 ms
   and 94 ms. 200 of 200 updates settled in both, 0 pending, 0 unaccounted, 0 update errors.
2. **Worker CPU at idle, N = 1000 suspended** — **0.16 CPU-s per 60 s for Go** (0.27% of one core;
   9.6 CPU-s per hour per 1,000 runs) and **0.11 CPU-s per 60 s for Python** (0.18%; 6.6 CPU-s/h/1,000).
   `cleat_resident_runs` was **0 and readable** in every sample: nothing is held, so nothing polls.
3. **Wake-up cost** (instantiate + replay to the wait point, 101 samples, warmed module, wasmtime) —
   **Go p99 1.33 ms**, **Python p99 17.8 ms**; the extreme replay was 1.34 ms and 19.9 ms (at n = 101 the
   nearest-rank p99 is the **2nd** slowest, not the maximum).
4. **The ceiling** — an acceptance bar of **1,300 ms for Go** and **1,150 ms for Python** (2 x the
   N = 1000 update-latency p99, rounded up to a multiple of 50 ms). **Not a gate.**
5. **Does the p99 grow with N?** No growth was observed, in either direction consistently: the Go control
   measured **higher** (1,268 ms at N = 100 against 635 ms at N = 1000) and the Python control **lower**
   (353 ms against 566 ms). Both controls are noisier than the rows they control — the same 200 samples
   over a tenth of the runs, and the host load moved between them — so the honest statement is
   "no growth was observed", not "p99 is flat".
6. **N = 10,000 — UNMEASURED.** The task's rule needs a quiet host (1-minute load below ~3) when the row
   would start; the reading at that moment was **load 8.3** with 90 GiB free. Disk was not the constraint;
   load was. `row.py --lang <l> --n 10000 ...` would measure it on a quiet host.
7. **The #4511 behaviour measured**: with a one-hour wait — far beyond `--resident-window-cap` — every run
   is **suspended in the store** (`cleat_resident_runs` = 0, readable), the update's `NOTIFY` wakes it, the
   handler runs at the same wait, and the promise carries the handler's own JSON. See §5.

---

## 1. Known positives, first

**(a) A run suspended in one hour-long wait IS woken and handled by an update on this commit.** READ:
cleat#4511 was fixed by #4536 (`ce6dec1`, 2026-11-28, shipped 0.6.1). MEASURED here: each row's
precondition puts every one of the N runs in `workflow_leases` with `status='ready'` and `next_wake_at`
30–80 minutes out, and after the trickle the promises carry the handler's **own JSON** (`{"n": k}`) in
`workflow_promises.result`, not merely the `resolved` status. The result is what says the handler ran at
the wait; a promise settled by a sweep or a replay at a different point would not carry it. On the
1,000-run rows each touched run got exactly one update, so the shape there is `{"n":1}`; the N = 100
controls are where a run is touched about twice and the value is `k >= 1`. Every row reports
`handler_results_checked = 5, handler_results_bad = []`.

The result column is plaintext because the worker runs with no `--encryption-key-file`
(`cmd/cleat-worker/config.go`); with no cipher the store passes the value through
(`engine/sensitive_column_encryption.go:67-77`). A worker run with sealing on would make that read a
ciphertext comparison and fail loudly in the row's `unmeasured` status — it does not silently compare the
wrong thing.

**(b) The preconditions that make a row mean what it says.** MEASURED: N settled of N, 0 not ready,
`cleat_resident_runs` = 0 **and readable**, in all four rows (table in §3). The residency gauge is the
second reading: an unreadable gauge is UNMEASURED rather than zero (the `(n, ok)` reader is the shape
`tests/chaos/a_kill_while_held_test.go:51-81` uses; a real metrics page with the series absent is 0, per
cleat#4474).

**(c) The wake-cost test refuses a guest that does not wait, and refuses a run without a wasmtime
backend.** MEASURED by the M4 and M7 mutants in the PR body: pointing the Go arm at a guest that returns
at once fails with `the history ends in [], not await_signals`; with that assertion deleted the same
override passes and prints a "wake cost" of 1.596 ms for a guest that never waited. With `CGO_ENABLED=0`
the backend probe fails loudly **before the first WAKE row**, naming the constructor error.

---

## 2. Method

- **N**: 1,000 per language (the task's floor), plus an N = 100 control per language so the growth
  question is measurable at all. N = 10,000 was not run (§6).
- **Wait**: one `await_signals` of 3,600,000 ms per run. That is far beyond `--resident-window-cap`
  (5 min, `cmd/cleat-worker/config.go:186`), so every run is **suspended in the store**, never held on the
  worker. There is **no slicing** — unlike the app in the issue that saturated a worker at 8 open requests
  with 1 s slices.
- **Updates**: 200 requests at 2/s over 100 s, round-robin over **distinct** runs, handler `bump`. The
  percentiles are nearest-rank (`parse.py`): p99 of 200 samples is the 3rd worst.
- **Origin and resolution**: the update request's `created_at` and the promise's `resolved_at`, both the
  database's clock, so no client clock is in the number. The promise is created a few milliseconds after
  the request, so the instrument includes the API's own work — it is not subtracted.
- **Denominator**: `settled of issued`, printed with every p50/p99. A promise still pending at the 30 s
  settle bound is a **censored tail**: the report would print `p99 >= 30 000 ms (n pending)` beside the
  settled p99 rather than shortening the distribution. No row hit that case — all 200 settled in each,
  and the last promise settled within 0.08–0.23 s of the final update (`trickle.settle_s` is 0.1701 s
  for go-n100, 0.0767 s for go-n1000, 0.2318 s for py-n100 and 0.1187 s for py-n1000). `unaccounted` (an update that
  answered 202 but whose promise row is absent, because `CreatePromise` is warn-only at
  `cmd/cleat-worker/server.go`) is reported as a finding; it was 0 in every row.
- **Idle CPU**: `ps -o time=` on the local worker process, across a 60 s window with N runs suspended and
  no other work started by this harness. The empty-worker baseline is sampled at **+20 s and +40 s** after
  start-up and is the 20 s delta — the first 20 s includes start-up work and would inflate the baseline,
  biasing the per-N figure downward.
- **Worker**: one local `cleat-worker` process per row, started and stopped by pid, `--rate-limit 0` (the
  100/s default 429s a 1,000-run burst), `--api-addr 127.0.0.1:0` with the bound port read back from its
  own `HTTP API listening` log line. It runs as the `cleat_app` role, so row-level security is real; the
  driver reads as the `cleat` superuser, which is why its own SQL is not filtered.
- **Database**: PostgreSQL only, one `postgres:16` container per row on an ephemeral host port, removed
  with `docker rm -f -v` on every exit path. The table's `cleanup` is `ok` in all four rows and no
  container of this task's name remains.
- **Machine and date**: Apple M4, 10 CPUs, 24 GiB, macOS 27.2.1 (Darwin 27.2.0), Go 1.27.4, wasmtime
  48.0.10, PostgreSQL 16; rows run 2026-12-05T03:38Z–03:50Z at load 7.4–10.5 (shared machine).
- **What the latency instrument includes**: the API's request insert, the promise creation, the `NOTIFY`
  wake, the claim, the history load, the replay to the wait, the handler, finalize and the promise's
  `resolved_at` write. The wake-up-cost instrument in §3 excludes all but instantiate + replay.

---

## 3. The numbers

Generated by `python3 testdata/idle-scale/parse.py --table docs/benchmarks/idle-long-lived-runs/raw.jsonl`
(rows are the numbers; the raw JSON lines are committed beside this document).

| row | lang | n | status | settled/issued | p50_ms | p99_ms | max_ms | censored | idle_cpu_s | idle_cpu_pct | baseline_pct | peak_rss_mib | samples | reason |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| go-n100 | go | 100 | ok | 200/200 | 69.4 | 1267.9 | 1848.3 | - | 0.1 | 0.2 | 0.2 | 316.9 | 200 | - |
| go-n1000 | go | 1000 | ok | 200/200 | 56.7 | 635.1 | 762.5 | - | 0.2 | 0.3 | 0.2 | 110.3 | 200 | - |
| py-n100 | python | 100 | ok | 200/200 | 89.9 | 353.1 | 469.4 | - | 0.1 | 0.2 | 0.1 | 583.8 | 200 | - |
| py-n1000 | python | 1000 | ok | 200/200 | 94.0 | 566.2 | 679.8 | - | 0.1 | 0.2 | 0.1 | 720.1 | 200 | - |

| lang | entry | samples | p50_ms | p99_ms | max_ms | min_ms | backend | wasm_bytes |
|---|---|---|---|---|---|---|---|---|
| go | update_in_a_long_wait | 101 | 0.894 | 1.332 | 1.337 | 0.794 | wasmtime | 4888618 |
| python | idle_updates | 101 | 12.493 | 17.844 | 19.856 | 10.594 | wasmtime | 20097794 |

Derived from the raw rows (not in the generated table, so that the reader can check the arithmetic):

| row | start_201 / N | settled precondition | resident_runs (readable) | python_compile_s | CPU-s per hour per 1,000 runs | load_avg_1m |
|---|---|---|---|---|---|---|
| go-n100 | 100/100 | 100 settled, 0 not ready | 0 (yes) | – | 84.0 | 7.41 |
| go-n1000 | 1000/1000 | 1000 settled, 0 not ready | 0 (yes) | – | 9.6 | 10.51 |
| py-n100 | 100/100 | 100 settled, 0 not ready | 0 (yes) | 7.63 s | 54.0 | 7.89 |
| py-n1000 | 1000/1000 | 1000 settled, 0 not ready | 0 (yes) | 8.97 s | 6.6 | 8.31 |

Two readings need a caution rather than a conclusion:

- **The N = 100 CPU figures are quantised.** `ps -o time=` reports 10 ms steps, so 0.09–0.16 CPU-s over
  60 s is one or two ticks. The per-1,000-run derivation from an N = 100 row multiplies that quantisation
  by ten (84 and 54 CPU-s/h); **read the N = 1000 rows** (9.6 and 6.6 CPU-s/h) and treat the controls as
  an upper bound, not a measurement of the same precision.
- **Peak RSS is not monotonic in N on one run.** 316.9 MiB at N = 100 Go against 110.3 MiB at N = 1000 is
  a Go heap/GC timing artefact of the 60 s sampled window, not evidence that 100 runs use more memory than
  1,000. The Python rows (583.8 and 720.1 MiB) are the shape one expects. The report makes no memory
  claim from two samples; `peak_rss_mib` is published so a reader can see the raw reading.
- **`python_compile_s` is the elapsed time of the step-9 poll** (the first start to the lease reading as
  waiting), not a log line: the worker prints no per-compile duration. It includes the compile and the
  run's first suspension, and it is 7.6–9.0 s on this host.

### What the wake-up-cost instrument includes, in words

At n = 101 the nearest-rank p99 (`idx = ceil(0.99 x 101) - 1 = 99`) is the **2nd slowest** of 101
replays; `max_ms` is the extreme and is a different number. The instrument is instantiate + replay to the
wait point, against a **compiled, cached** module, with in-memory stores, **on wasmtime** (proved before
any timing by `requireWasmtime`, and carried in each row's `backend` field). It excludes component
compilation, the claim, the history load and finalize — which the end-to-end promise latency above does
include. That is why the two numbers are reported side by side and not compared as the same quantity. A
Python wake measured **end to end** would additionally carry the ~7–9 s component compile on a cold
worker; the rows record that separately as `python_compile_s`.

---

## 4. The ceiling

Per language, from the N = 1000 row's **update-latency p99** (not the wake-cost p99):

- **Go**: p99 635.1 ms x 2 = 1,270.2 ms → **bar 1,300 ms** (rounded up to a multiple of 50 ms; 2.05x).
- **Python**: p99 566.2 ms x 2 = 1,132.4 ms → **bar 1,150 ms** (rounded up to a multiple of 50 ms; 2.03x).

The multiplier (2x) is the margin and the rounding is the bar; both are written down so a reader computes
the same margin the report names. Both p99s were taken on a machine at load 8–10, so the bar is
**conservative** (a quiet host would measure lower).

**This is the profile's acceptance bar: a report, not a gate. Nothing fails CI on it.** A maintainer may
adjust either number; nothing enforces them.

---

## 5. The #4511 behaviour measured

READ: post-#4536, a wait far beyond `--resident-window-cap` leaves the run **suspended in the store**, the
update's `pg_notify` (in the same transaction as the update request, `engine/store_promises.go:369-380`)
wakes the claim loop, the handler runs at the same wait, and the run returns to it. Two exceptions remain,
READ at their places: a wait the worker **holds** is not woken by an update, and a `WaitForEvent` /
`await_event` wait is not. The fixture avoids both — the wait is an hour, and it is `await_signals`.

MEASURED: the rows' preconditions (§1b) plus the handler's own result (§1a), with every run suspended
(`resident_runs` = 0 in all 12 samples of every idle window) and every update settled. The p99 of 566–635 ms
is far below `--idle-pass-period` (30 s), so these updates were woken by `NOTIFY` and **not** by the idle
pass; a row whose p99 landed near 30 s would be the finding that the listener was not waking the run, and
none did.

---

## 6. What this did not measure

- **N = 10,000 — UNMEASURED.** The task's rule requires a quiet host (1-minute load below ~3) when the row
  would start; the reading was **load 8.3**, with 90.4 GiB free. Disk was not the constraint. The command
  is §8's, with `--n 10000` and a `--label` of `go-n10000` / `py-n10000`; it needs a host with nothing else
  running.
- **A quiet host at all.** Load was 7.4–10.5 throughout; see the preamble. Every latency here is inflated.
- **MySQL and SQL Server**: PostgreSQL only. `--idle-pass-period` has no effect on MySQL
  (`cmd/cleat-worker/config.go:90`), so the tail's mechanism differs there.
- **A second worker**, and the 1 s-slice contrast from the issue: not run.
- **A cold component compile inside the wake-cost instrument**: that instrument reuses a compiled, cached
  module. The rows do record `python_compile_s` (7.63 s and 8.97 s).
- **Anything a row marked UNMEASURED**: none of the four rows did; each reports its precondition in §3.

---

## 7. Deviations and Not done

**Deviations**

1. **The Go fixture is reused, not new.** `testdata/updatelongwait` is already the shape wanted (a `bump`
   update handler and one hour-long `AwaitSignals`) and is already in `cmd/cleat`'s fixture table. Adding a
   second Go fixture would buy nothing and would need a table entry; the Python guest is new because no
   Python equivalent exists.
2. **The report lives in `docs/benchmarks/`, not a new `docs/performance/`.** `docs/performance/` does not
   exist; the repository's four measurement reports are under `docs/benchmarks/`, and this follows that
   convention.
3. **The Python component is built in `cleat-py-toolchain`** because `componentize-py` cannot run on darwin;
   the component itself runs and replays on darwin, so the Python rows use a local worker like the Go rows.
4. **The wake-cost test lives in `cleat/wasmtest/`, not `tests/scale/`.** It uses `wasmtest.WasmTestEnv`,
   and `tests/scale` is in the root module, which must not import the SDK module — importing it there made
   `scripts/check-go-mod-tidy.sh` demand `github.com/cleat-team/cleat/cleat` in the root `go.mod` (the very
   thing the root `go.mod` header and `engine/sdk_resolution_test.go` forbid). The `cleat/` module already
   requires the root module, so no `go.mod` changed. The measurement is unchanged; the row's `backend`
   field now records the constructed backend's own `Name()` instead of a string literal (same value,
   `wasmtime`), so `parse.wake_check` can disagree with it.
5. **The four rows were measured before the mid-row disk guard was wired.** That guard is a safety check
   (it takes a host reading every ~5 s during the idle and trickle phases and tears the row down below
   50 GiB); it changes no measured quantity and no row here was torn down. It is listed as a deviation
   rather than silently described as part of the measurement.

**Not done**

- N = 10,000 (§6), and the cross-dialect and second-worker variants (§6).
- No changelog fragment: this adds a measurement harness, fixtures and a report, with no shipped behaviour
  change (`no-changelog:` in the PR body).

---

## 8. Re-derivation

Every command from a clean worktree, with the wasmtime override this host needs (plain
`make wasmtime-archive` exits 2 here: no `objcopy` on `PATH`):

```bash
WASMTIME_ARCHIVE_OBJCOPY=$HOME/.rustup/toolchains/stable-aarch64-apple-darwin/lib/rustlib/aarch64-apple-darwin/bin/rust-objcopy \
  make wasmtime-archive
I=${TMPDIR:-/tmp}/idlescale
CGO_ENABLED=1 go build -o "$I/bin/cleat-worker" ./cmd/cleat-worker
CGO_ENABLED=1 go build -o "$I/bin/cleat" ./cmd/cleat
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o "$I/bin/cleat-linux" ./cmd/cleat
"$I/bin/cleat-worker" --verify-backend

bash testdata/idle-scale/build.sh go
bash testdata/idle-scale/build.sh python
python3 testdata/idle-scale/parse.py --self-test
python3 testdata/idle-scale/row.py --gate-only
python3 testdata/idle-scale/row.py --lang go --n 100  --label go-n100   --updates 200 \
  --update-seconds 100 --idle-seconds 60 --wait-ms 3600000 --out docs/benchmarks/idle-long-lived-runs/raw.jsonl
python3 testdata/idle-scale/row.py --lang go --n 1000 --label go-n1000 --updates 200 \
  --update-seconds 100 --idle-seconds 60 --wait-ms 3600000 --out docs/benchmarks/idle-long-lived-runs/raw.jsonl
python3 testdata/idle-scale/row.py --lang python --n 100  --label py-n100   --updates 200 \
  --update-seconds 100 --idle-seconds 60 --wait-ms 3600000 --out docs/benchmarks/idle-long-lived-runs/raw.jsonl
python3 testdata/idle-scale/row.py --lang python --n 1000 --label py-n1000 --updates 200 \
  --update-seconds 100 --idle-seconds 60 --wait-ms 3600000 --out docs/benchmarks/idle-long-lived-runs/raw.jsonl
# The test lives in the cleat/ module (the root module must not import the SDK) and runs with
# CWD=cleat/wasmtest, so IDLESCALE_RAW must be absolute.
IDLESCALE_PY_WASM="$I/wasm/py/idle_updates.wasm" \
IDLESCALE_RAW="$PWD/docs/benchmarks/idle-long-lived-runs/raw.jsonl" \
  go test ./cleat/wasmtest/ -tags wakecost -run TestIdleWakeCost -count=1 -timeout 10m -v
python3 testdata/idle-scale/parse.py --table docs/benchmarks/idle-long-lived-runs/raw.jsonl
```

Each `row.py` invocation prints one summary line, e.g. `row go-n1000: status=ok reason=None wall=236s`.
