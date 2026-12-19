# resident-latency raw rows

The raw JSON-lines rows behind the resident-run latency rows of cleat#4187, written by
`tests/chaos/residency_bench_test.go` (PostgreSQL) and `tests/chaos/residency_bench_dialects_test.go` (MySQL, SQL Server). One file per
dialect × guest cell, named `latency-<dialect>-<guest>.jsonl` — so a file's name says which cell it is and a missing one says which cell was not
measured.

The `breakdown` row (the per-wait split into claim, WASM load, replay and finalize, plus the store-side history-load proxy) is written by the
same two files into `breakdown-<dialect>-<guest>.jsonl`, with the same header discipline plus the eight breakdown keys
(`breakdown_windows`, `metrics_source`, `history_proxy`, `history_proxy_events`, `replay_includes`, `instantiation_status`, `debug_timing`,
`replay_fit`). Read those rows with `docs/benchmarks/resident-latency-breakdown.md`; this file describes the format they share. Which cells are present, and which are UNMEASURED with the reason, is stated in `docs/benchmarks/resident-latency.md` and the breakdown note, not here: a
list in this file would go stale the moment a cell is re-run.

## The `inprocess-*.jsonl` family is a different quantity

`inprocess-<guest>-k<K>.jsonl` holds the **in-process baseline** from `cleat/wasmtest/idle_wake_cost_test.go` (`-tags wakecost`): module
instantiate and replay **to the wait point**, compiled module cached, in-memory stores, on wasmtime, 101 samples per row. It **excludes**
component compilation, the claim, the history load and finalize — all of which every `latency-*.jsonl` and `breakdown-*.jsonl` row
includes. It is therefore **never compared with a worker row as if it were the same quantity**; the note that reads it says which worker
rows it may be put beside, and why. Its rows do not record their own K, guest or input, so there is one file per K and the guest is in
the name: `inprocess-README.md` is the manifest, and the Python arm's `entry` field reads `idle_updates` whatever component ran.

    # one cell: 2 runs per K, then 2 controls. $I is a scratch build dir, $OUT this directory.
    IDLESCALE_GO_GUEST=testdata/chaosscript IDLESCALE_GO_ENTRY=script \
    IDLESCALE_INPUT="$(cat "$I/ops-100.json")" IDLESCALE_RAW="$OUT/inprocess-go-k100.jsonl" \
      go test ./cleat/wasmtest/ -tags wakecost -run 'TestIdleWakeCost/go' -count=1 -timeout 10m

    # the Python arm runs whichever component IDLESCALE_PY_WASM names; the row's `entry` is hardcoded
    IDLESCALE_PY_WASM="$I/py-chaos/chaos_script.wasm" IDLESCALE_INPUT="$(cat "$I/ops-100.json")" \
    IDLESCALE_RAW="$OUT/inprocess-python-k100.jsonl" \
      go test ./cleat/wasmtest/ -tags wakecost -run 'TestIdleWakeCost/python' -count=1 -timeout 10m

Each row carries `lang`, `entry`, `backend`, `n`, `samples`, `p50_ms`, `p99_ms`, `min_ms`, `max_ms`, `wasm_bytes`, `compiled`, `db`, `utc`
and `samples_ms` — no load field, no K and no input, which is why the manifest exists. The full command block, the op lists and the fit
are in `docs/benchmarks/resident-latency.md` §5 and §10.

**Format of the campaign rows.** Line 1 is the cell's configuration header (`"kind":"config"`): tree SHA, dialect, guest, the knobs, the server's own version string,
the container image and digest, the role the rows ran as, whether RLS was applied, the `queries` counter and **the quantity it counts**, and the
known-positive that validated it. A C# cell also carries `guest_build_platform` and `guest_sdk_image` — the platform the pinned SDK container
built for and the image and digest it is pinned to — and those two keys are **required** on a C# row (a Go or Python row records `n/a`: its
compiler is the checkout's own, which `tree_sha` already names). Every following line is one cell of one rep of one arm: the row name, the
samples, the rep's load before and after, whether it was marked `NOISY`, and an `extra` map with the row's own numbers. `samples_ms` are the
latencies in milliseconds; the `queries` row has no `samples_ms` — its quantity is the store counter, in `extra`, with its `summary` line beside
it. A cell whose rows were produced while the harness was uncommitted carries a `tree_note` in its header saying which committed tree its
content corresponds to and why `tree_sha` was re-stamped; `latency-pg-go.jsonl` is such a cell.

**Read a cell only with its load.** A cell above the core count is marked `noisy: true` at the sample level and counted per rep in the run's
output. A noisy cell is not evidence of anything and is excluded from any published claim; it is kept in the file because deleting it would
hide the machine the row was taken on.

**The `queries` quantity is per dialect and is never equated across them.**

| dialect | counter | quantity |
|---|---|---|
| PostgreSQL | `pg_stat_statements` calls, filtered to the worker's own role | statements |
| MySQL | `SHOW GLOBAL STATUS Questions` (client statements, instance-wide) | statements |
| SQL Server | `sys.dm_os_performance_counters`, `Batch Requests/sec` (cumulative, instance-wide) | batches |

One batch may carry more than one statement, so a SQL Server figure is not a MySQL or PostgreSQL figure in different units — it is a different
quantity. The instance-wide counters count every session on the server, which is why the row measures the **wake window** (the counter is read
just before the signal and again at the guest's next step) and subtracts both the counter's own read (`read_overhead`, one per cycle) and the
idle rate over each cycle's own length. The PostgreSQL row also keeps its older per-**run-cycle** figures under their old key names; those are a
different quantity over a different window and are not comparable with the per-wake figure in the same row.

**The wake window ends at the guest's first step after the wake**, so a per-wake figure covers the claim, the history load, the replay and the
instantiation, and does **not** cover the finalize that follows that step.

## Reproducing a cell

One cell per invocation. The binary's working directory is `tests/chaos`, so `CLEAT_BENCH_OUT` must be absolute.

    # PostgreSQL × Go (needs shared_preload_libraries=pg_stat_statements on the server)
    CLEAT_CRASH_DB='postgres://…' CLEAT_BENCH_IMAGE='postgres@sha256:…' \
    CLEAT_BENCH_OUT=$PWD/docs/benchmarks/resident-latency/raw/latency-pg-go.jsonl \
      go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchResidencyLatencyOnPostgres$' -count=1 -timeout 170m -v

    # MySQL or SQL Server × Go — CLEAT_BENCH_DIALECTS also decides which of the two a run is
    CLEAT_TEST_MYSQL='root:<pw>@tcp(127.0.0.1:<port>)/mysql?tls=false&parseTime=true&multiStatements=true' \
    CLEAT_BENCH_DIALECTS=mysql CLEAT_BENCH_IMAGE='mysql@sha256:…' \
    CLEAT_BENCH_OUT=$PWD/docs/benchmarks/resident-latency/raw/latency-mysql-go.jsonl \
      go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchResidencyLatencyAcrossDialects$' -count=1 -timeout 170m -v

    # a Python cell: CLEAT_CHAOS_GUEST and CLEAT_CHAOS_GUEST_WASM are a PAIR (the override builds nothing and cannot say what it built)
    CLEAT_CRASH_DB='postgres://…' CLEAT_CHAOS_GUEST=python CLEAT_CHAOS_GUEST_WASM=/abs/path/chaos_script.wasm \
    CLEAT_BENCH_IMAGE='postgres@sha256:…' \
    CLEAT_BENCH_OUT=$PWD/docs/benchmarks/resident-latency/raw/latency-pg-python.jsonl \
      go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchResidencyLatencyOnPostgres$' -count=1 -timeout 170m -v

    # a C# cell on each dialect: CLEAT_CHAOS_GUEST=csharp builds testdata/chaosscript_cs in the digest-pinned .NET SDK container (docker and
    # the image are required), and the header records the platform and the image digest it used
    CLEAT_CRASH_DB='postgres://…' CLEAT_CHAOS_GUEST=csharp CLEAT_BENCH_IMAGE='postgres@sha256:…' \
    CLEAT_BENCH_OUT=$PWD/docs/benchmarks/resident-latency/raw/latency-pg-csharp.jsonl \
      go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchResidencyLatencyOnPostgres$' -count=1 -timeout 170m -v

    CLEAT_TEST_MYSQL='root:<pw>@tcp(127.0.0.1:<port>)/mysql?tls=false&parseTime=true&multiStatements=true' \
    CLEAT_CHAOS_GUEST=csharp CLEAT_BENCH_DIALECTS=mysql CLEAT_BENCH_IMAGE='mysql@sha256:…' \
    CLEAT_BENCH_OUT=$PWD/docs/benchmarks/resident-latency/raw/latency-mysql-csharp.jsonl \
      go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchResidencyLatencyAcrossDialects$' -count=1 -timeout 170m -v

    CLEAT_TEST_MSSQL='sqlserver://sa:<pw>@127.0.0.1:<port>?database=master&encrypt=disable' \
    CLEAT_CHAOS_GUEST=csharp CLEAT_BENCH_DIALECTS=mssql CLEAT_BENCH_IMAGE='mcr.microsoft.com/mssql/server@sha256:…' \
    CLEAT_BENCH_OUT=$PWD/docs/benchmarks/resident-latency/raw/latency-mssql-csharp.jsonl \
      go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchResidencyLatencyAcrossDialects$' -count=1 -timeout 170m -v

`CLEAT_BENCH_IMAGE` is required on the PostgreSQL cell as well as on MySQL and SQL Server: that cell has always written `image` into its
header, and it now enforces it, so a PostgreSQL row that does not name its server is refused rather than published.

The knobs, the arms, the rows and what each row means are in `tests/chaos/README.md` (section "Residency latency benchmark" and the subsection
after it). The benchmark changes no residency constant and tests none: every number here is an observation, and the tuning recommendation that
reads them lives with the note, `docs/benchmarks/resident-latency.md`, not here.
