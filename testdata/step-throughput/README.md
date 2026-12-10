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
