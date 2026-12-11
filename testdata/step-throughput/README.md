# step-throughput (cleat#4885)

The harness behind `docs/benchmarks/step-throughput.md`: one WASM guest's durable-step loop, through a stock
`cleat-worker`, against PostgreSQL 17 in this script's own container. Read the doc first; it says what the numbers are
and are not.

| path | what |
|---|---|
| `guest/main.go` | the guest: N sequential `SideEffect` steps, timed from inside, summary returned as the result |
| `rtt/main.go` | a round-trip probe (the flush's statements, 8 round trips over lib/pq, counted on the socket), run from the host and from inside the container, to size the path to PostgreSQL |
| `run.py` | the driver (Python 3.9+, stdlib only) |
| `raw.jsonl` | every row the doc quotes, one JSON object per line |
| `report.py` | prints the doc's tables from `raw.jsonl` (computes medians and the derived split; measures nothing) |
| `goroutine_sample.py`, `goroutine-sample.txt` | samples goroutine dumps from a worker started with `--pprof-addr` (a non-stock flag) to see where the flush waits; the committed file is one run's output |

## Prerequisites (once per checkout or worktree)

    WASMTIME_ARCHIVE_OBJCOPY=<an objcopy, e.g. rustup's rust-objcopy> make wasmtime-archive   # only if the plain target reports no objcopy
    mkdir -p "$TMPDIR/st4885/bin"
    go build -o "$TMPDIR/st4885/bin/cleat-worker" ./cmd/cleat-worker
    go build -o "$TMPDIR/st4885/bin/cleat" ./cmd/cleat

`run.py` builds the guest and the probe itself, into `$TMPDIR/st4885/`. The `.wasm` is not committed; every row records
its sha256. Docker must be running. `TMPDIR` must be set.

## Run

    python3 testdata/step-throughput/run.py --role headline --label H-fresh --n 5000 --runs 5   # one invocation, its own container
    python3 testdata/step-throughput/run.py --suite [--skip-optional]                             # the doc's sequence, one container
    python3 testdata/step-throughput/run.py --self-test                                           # fixtures only, no Docker

`--role headline` and `--role diagnostic` refuse (exit 2) unless the guest, probe and `run.py` are committed, because
every row records the commit it measured. `--role check` is for mutation and control runs: it refuses the committed
`raw.jsonl` as `--out`. Rows are appended to `--out`, which **defaults to `$TMPDIR/st4885/raw.jsonl`**, so a re-run never
merges into the committed rows (the committed rows were written with `--out testdata/step-throughput/raw.jsonl`;
`report.py <file>` prints any rows file). `--rtt-only` runs the probe alone (no worker, no guest) against a fresh container.

## Exit status

`0` every measured row `ok`. `1` a row `failed`, or the harness failed. `2` a row `unmeasured` (a check could not
establish what it measures), or a gate refused. The two non-zero statuses are different on purpose: `1` sends you to the
failure, `2` says the number is not one to quote.

## What it starts, and what it removes

One container named `cleat-st4885-pg-<suffix>-<8 hex>` (`<suffix>` is `$CLEW_SESSION`, else `local`), image
`postgres:17`, published on `127.0.0.1:<ephemeral>`, no memory cap. It is removed with `docker rm -f -v` on every exit
path. One `cleat-worker` process at a time, started and stopped by pid. It never uses `pkill` and never touches a
container it did not start.

## Batch-mode smoke (cleat#4919)

    python3 testdata/step-throughput/run.py --smoke batch      # its own container; exit 0 / 1 / 2 as below

One stock `cleat-worker` as `cleat_app` with `--batch-flush-enter-rate 1`, which forces adaptive batch mode within the
first second at any workload speed, and one 3000-step run. It is a regression test, not a measurement: it records no
benchmark row, ignores `--role`, and writes one JSON row to `$TMPDIR/st4885/smoke.jsonl` (`--out` overrides it; the
committed `raw.jsonl` is refused). Its worker log is scanned from the byte offset of the start request, so nothing the
worker did before the run counts. Eight assertions, each printed with its preconditions in brackets:

| id | asserts | fails when |
|---|---|---|
| A1 | the run completed | the outcome is not `done`, or the result lacks `steps == n`, or carries `error` |
| A2 | **batch mode was entered** (the `adaptive flusher entered batch mode` line is present) | it never is: a smoke that passes without entering the mode is worthless |
| A3 | no `cleat.tenant_id is not set` anywhere in the run's log | any line carries it |
| A4 | no `retrying event flush`, no event-write failure line | any of `P4A_WRITE` or `adaptive flush failed` appears |
| A5 | row count: `event_history` held every step (`audit_steps == event_count == n`) | either differs |
| A6 | every step was written **during the run**, none rescued by finalize | `pre_final_steps != n` |
| A7 | the **batch path itself** committed at least one step | `batch_steps == 0` |
| A8 | the worker's connections ran as `cleat_app`, which is neither a superuser nor `BYPASSRLS` (a superuser bypasses the RLS this smoke exists to exercise) | either attribute is set; UNMEASURED (exit 2) when no worker session was visible as `cleat_app` |

**Why A5 is not enough.** `finalize_workflow_status` deletes a finished run's `event_history`, so the rows cannot be
counted afterwards; the smoke installs `AFTER INSERT/DELETE/UPDATE` triggers in **its own scratch database only** that
record each first insert, the statement text it came from, and its transaction id. And on a `done` run finalize
re-inserts the whole segment in its own transaction and sets `event_count` to the highest step + 1, so
`audit_steps == event_count == n` holds even where no per-step write succeeded. A5 proves what finalize guarantees
anyway. A6 proves the per-step paths wrote every step before finalize; A7 proves the batch path was one of them. A
finalize transaction is any transaction carrying a `workflow_payloads` UPDATE: a `done` finalize also deletes the history, and a
`ready` (suspend) finalize appends events and updates the payload without the DELETE, so it is a rescue too. A transaction with
only a DELETE is not finalize.

**A7 keys on the batch statement's text** (`SMOKE_BATCH_MARKERS`: `jsonb_populate_recordset`, and `batch_flush_events`
for a flush routed through the stored function). A rewrite of that statement that carries neither turns A7 **red, not
silently green**; update the marker list then, to text only that statement carries.

The smoke prints, and records in its row, which `cleat-worker` binary it tested (sha256 and the `vcs.revision` / `vcs.modified` stamp
from `go version -m`): `run.py`'s own checkout commit says nothing about a binary built from another tree.
The row also carries `pg_image_digest`, and `harness_dirty` (non-empty when the harness had uncommitted changes, in which case the
row's `run_py_blob` is not the file that ran).

One green run (2026-12-11, macOS host) measured `e2e_s=19.906` against the 180 s `SMOKE_RUN_TIMEOUT`, and `event_count == n`
(so `SMOKE_EXTRA_EVENTS = 0`). That is one run, recorded to justify the bound, not a timing to quote.

The triggers cost one extra INSERT per row, so the smoke's timings mean nothing and must not be quoted. Batch mode
flaps under this configuration (the exit rate stays at its default), so a run writes some steps through each path; the
counts per path are recorded, not bounded.

Exit status: `0` every assertion PASS, `1` a FAIL or a harness failure, `2` an assertion UNMEASURED (the audit read
failed, a precondition such as the finalize marker did not hold, the log was unreadable, or no worker session was visible for A8) or a gate refused. A
`done` run needs the finalize marker to have fired before A5, A6 and A7 can say anything; without it they are
UNMEASURED, never PASS.

`ST4885_PG_IMAGE` overrides the PostgreSQL image (default `postgres:17`); the scheduled workflow
(`.github/workflows/step-throughput-smoke.yml`, nightly and on demand, not a merge gate) pins a digest through it.
`run.py --self-test` holds the verdict fixtures, one per FAIL row, and the workflow runs it before the smoke.
