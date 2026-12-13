# PostgreSQL wake latency and held-run capacity

See [the benchmark report](../../docs/benchmarks/wake-latency.md) for the trigger
definitions and results. The driver uses Python 3's standard library, Docker,
PostgreSQL 17, and the repository's Go and Wasmtime toolchain. Run from the
repository root on macOS. The report script runs anywhere with Python 3.

```sh
make wasmtime-archive
wake_bin="$(mktemp -d "${TMPDIR:-/tmp}/cleat-wake4885.XXXXXX")"
go build -o "$wake_bin/" ./cmd/cleat ./cmd/cleat-worker
"$wake_bin/cleat" build --target go -o "$wake_bin/wasm" ./testdata/wake-latency/guest
python3 testdata/wake-latency/run.py --self-test
python3 testdata/wake-latency/report.py --self-test
go test ./testdata/wake-latency/guest
python3 testdata/wake-latency/run.py --bin "$wake_bin" --role check --cell smoke --out "$wake_bin/checks.jsonl"
python3 testdata/wake-latency/run.py --bin "$wake_bin" --role check --cell ST-idle --cycles 1 --out "$wake_bin/checks.jsonl"
```

Each invocation creates a fresh database in a dedicated container with an
ephemeral loopback port, starts a native worker by PID, and removes the
container and its anonymous volume on exit. The worker's API and capacity-only
pprof listener also bind ephemeral loopback ports. Run cells serially on a
shared host. The host gate requires at least 55 GiB free and one-minute load at
most twice the number of cores. Capacity sampling also caps worker RSS at 4 GiB.

Run these cells from a checkout with the harness committed. The default
image is `postgres:17`. To repeat with the recorded digest, export
`ST4885_PG_IMAGE=postgres@sha256:b8faeff7712663c2773a190181e1246e37e364b887611c04658c28b44e2408fe`
before running the driver. Leave enough time
for both 40-cycle parked timer cells, which each take about seven minutes before
setup and teardown.

```sh
for wake_cell in S-held-idle S-park-idle T-held-idle T-park-idle ST-idle \
    D-notify-off-signal D-notify-off-start D-res-0 D-timer-late \
    S-held-busy S-park-busy T-held-busy T-park-busy ST-busy \
    C-16 C-64 C-128 C-default-limit C-count-32 C-memory-512 C-signal-hold; do
    python3 testdata/wake-latency/run.py --bin "$wake_bin" --cell "$wake_cell" \
        --out "$wake_bin/results.jsonl"
done
python3 testdata/wake-latency/report.py "$wake_bin/results.jsonl"
python3 testdata/wake-latency/report.py testdata/wake-latency/raw.jsonl
```

The output is append-only. Use a new output file for a new campaign.
A non-headline role permits trial sample counts via `--cycles` and `--requested`.
The driver exits 0 for a measured cell, 1 for a harness failure, 2 for an
unestablished measurement precondition, 3 for usage or a dirty headline
harness, and 130 for an interrupt. Failed cells retain their observations in
JSONL and receive no latency percentile. Dedicated diagnostic cells have
different worker settings or deliberately delayed timers. Their names identify
them in the report.

## Capacity preconditions

For the stock 24 GiB host, the default 20% memory share and 24 MiB Go charge
give a derived 204-run ceiling. The driver reads the budget from the worker
at runtime and uses the lower of the charge and count limits.

| Cell | Starts requested | Expected held on this host | Expected refusal |
|---|---:|---:|---|
| C-16 | 16 | 16 | none |
| C-64 | 64 | 64 | none |
| C-128 | 128 | 128 | none |
| C-default-limit | derived ceiling + 16 | 204 | memory |
| C-count-32 | 48 | 32 | count |
| C-memory-512 | 37 | 21 | memory |
| C-signal-hold | 64 | 64 | none |

C-default-limit, C-memory-512, and C-signal-hold use a 60-second observation
window. The remaining windows are 20 seconds. A plateau must reach the
expected count. For the median, the driver tolerates momentary dips as
individual waits wake and re-enter residency. The raw rows retain the ramp,
observation series, refusal deltas, SQL activity, and probe result.
