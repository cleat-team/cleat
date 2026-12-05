# idle-scale — the cleat#4554 release check (a report, not a gate)

Measures the thing a "one run per business object" app depends on: **N runs suspended in a long wait**,
the worker's CPU while they sit there, and the p50/p99 time from an update request to its settled promise.
The numbers are published in `docs/benchmarks/idle-long-lived-runs.md`; nothing fails CI on them.

## What a row measures

One row (`row.py`) is:

1. **one** fresh PostgreSQL container (`postgres:16`, ephemeral host port),
2. **one** local `cleat-worker` process, started and stopped by pid (never `pkill`),
3. N runs of one fixture, each in **one hour-long `await_signals`** — far beyond `--resident-window-cap`
   (5 min), so every run is **suspended in the store**, not held on the worker,
4. a 60 s idle window (worker CPU from `ps -o time=`, RSS, `cleat_resident_runs`),
5. a trickle of `POST /api/workflows/<id>/update/bump` requests at a fixed rate, round-robin over
   **distinct** runs,
6. **one** SQL read of `workflow_promises.resolved_at − workflow_update_requests.created_at` after the
   trickle — both timestamps are the database's, so no client clock is in the number.

A promise still pending at the 30 s settle bound is a **censored tail**, not a settled sample: the row
records `pending` and the report prints `p99 >= 30 000 ms` beside the settled p99 rather than shortening
the distribution silently.

`row.py --gate-only` reads the host gates and writes nothing except its own `$TMPDIR/idlescale/swap-baseline`
marker, which `gate()` creates on first use (0 open, 2 closed with the reason printed).

`row.py --n 10000` refuses on a host whose 1-minute load is above 3 (exit 2, UNMEASURED): the quiet-host
condition in the report's §6 is enforced by the harness, not only described.

### Preconditions that make a row mean what it says

The row is UNMEASURED (appended, never rendered as a pass) unless every one of these holds:

- every one of the N runs has `workflow_leases.status = 'ready'` and `next_wake_at` between 30 and 80
  minutes out (at least half the requested hour remains);
- `cleat_resident_runs` is **0 and readable** — an unreadable gauge is UNMEASURED, never 0;
- the start burst started all N runs (a half-failed burst is not measured);
- the handler's own JSON (`{"n":k}`) is in a labelled few promises' `result`, not just `resolved`.

## The two fixtures

| language | guest | entry | why |
|---|---|---|---|
| Go | `testdata/updatelongwait` (**reused**) | `update_in_a_long_wait` | already registers the `bump` update handler and waits an hour in a single `AwaitSignals`; a second Go fixture would buy nothing and would need an entry in `cmd/cleat`'s fixture table |
| Python | `guests/idle_updates.py.txt` | `idle_updates` | the same shape in Python; kept `.txt` so no tree scanner reads it as source and `cmd/cleat`'s fixture table does not claim it |

The Python guest is built inside `cleat-py-toolchain` because `componentize-py` cannot run on darwin
(`WORKSTREAM.md`); the resulting component **runs and replays on darwin**, so the Python half needs no
containerised worker.

## Re-running

Every checkout that builds Go needs the wasmtime archive once. On this host plain `make wasmtime-archive`
exits 2 (no `objcopy` on `PATH`); the override is required:

```bash
WASMTIME_ARCHIVE_OBJCOPY=$HOME/.rustup/toolchains/stable-aarch64-apple-darwin/lib/rustlib/aarch64-apple-darwin/bin/rust-objcopy \
  make wasmtime-archive
```

Then, with `I=${TMPDIR:-/tmp}/idlescale`:

```bash
mkdir -p "$I/bin"
CGO_ENABLED=1 go build -o "$I/bin/cleat-worker" ./cmd/cleat-worker
CGO_ENABLED=1 go build -o "$I/bin/cleat" ./cmd/cleat
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o "$I/bin/cleat-linux" ./cmd/cleat
"$I/bin/cleat-worker" --verify-backend        # must print "verify-backend: OK: wasmtime backend available"

bash testdata/idle-scale/build.sh go
bash testdata/idle-scale/build.sh python      # writes $I/wasm/py/idle_updates.wasm

python3 testdata/idle-scale/parse.py --self-test
python3 testdata/idle-scale/row.py --gate-only
python3 testdata/idle-scale/row.py --lang go --n 1000 --label go-n1000 \
  --updates 200 --update-seconds 100 --idle-seconds 60 --wait-ms 3600000 \
  --out docs/benchmarks/idle-long-lived-runs/raw.jsonl
python3 testdata/idle-scale/parse.py --table docs/benchmarks/idle-long-lived-runs/raw.jsonl
```

The wake-up cost is a separate, in-process measurement (no database, no container). The test lives in the
`cleat/` module — the root module must not import the SDK, which is what `scripts/check-go-mod-tidy.sh`
enforces — so it runs from `./cleat/wasmtest/`, not `./tests/scale/`:

```bash
# The test runs with CWD=cleat/wasmtest, so IDLESCALE_RAW must be ABSOLUTE.
IDLESCALE_PY_WASM="$I/wasm/py/idle_updates.wasm" \
IDLESCALE_RAW="$PWD/docs/benchmarks/idle-long-lived-runs/raw.jsonl" \
  go test ./cleat/wasmtest/ -tags wakecost -run TestIdleWakeCost -count=1 -timeout 10m -v
```

**No CI job passes `-tags wakecost`,** so this file is compiled and run by no CI job and can rot silently
after this PR. The commands that do compile it are the one above and the guards in the PR body
(`go vet ./cleat/wasmtest/ -tags wakecost`, `go test ./cleat/wasmtest/ -tags wakecost -run '^$'`).

## Safety gates the harness enforces

- **Disk**: refuses to start a container below 55 GiB free; a mid-row reading below 50 GiB tears the row
  down. The mid-row check runs on the same 5 s cadence as the idle/residency samples and every ~5 s during
  the update trickle, so the 50 GiB stop line is enforced while the row writes (`--gate-only` prints the
  start reading).
- **One database container**: refuses when more than one other **database** container is running — any
  engine (PostgreSQL, MySQL, SQL Server, MariaDB, …), because the machine's budget is two database task
  containers in all, not two PostgreSQL ones. It never stops a container it did not create, and every
  container it creates is named `cleat-cleat-4554-scale-report-<random>`.
- **Ephemeral ports only**: PostgreSQL publishes `-p 127.0.0.1::5432`; the worker binds
  `--api-addr 127.0.0.1:0` and the driver reads the bound port back from the worker's own log line.
- **Cleanup on every exit path**, a failed row included: the worker gets `SIGTERM` by pid (`SIGKILL` only
  that pid if it outlives 20 s), and the container is removed with `docker rm -f -v` (the `-v` removes its
  anonymous volume). The removal is checked, so a failed one is recorded as `cleanup: failed: …` in the row
  rather than reported as `ok`.
- **Never `pkill -f`** and never a container that is not this task's.
- The **database password and the API key** are scrubbed from everything the driver prints or records.

## Notes a reader of the numbers needs

- The worker runs with `--rate-limit 0` (a 1,000-run burst is 429'd at the 100/s default) and as the
  `cleat_app` role, so row-level security is real; the driver reads as the `cleat` superuser, which is why
  its own SQL is not filtered.
- The worker's `/metrics` has **no** process CPU collector, which is why CPU is read with
  `ps -o time=` from outside a local process.
- The empty-worker CPU baseline is sampled at **+20 s and +40 s** after start-up and is the 20 s delta: the
  first 20 s includes start-up work and would inflate the baseline, biasing the per-N figure downward.
- `python_compile_s` is the elapsed time of step 9's own poll (first start → the lease reads as waiting),
  not a log line: the worker prints no per-compile duration.
