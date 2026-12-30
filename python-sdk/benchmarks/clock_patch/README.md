# clock_patch: cleat#5313 measurement harness

Measures a *prototype* guest-side clock patch for Python. Nothing here is imported by the SDK and
no patch lands in `cleat_sdk`. The verdict and the numbers are in
[`docs/design/python-clock-patch-measurement.md`](../../../docs/design/python-clock-patch-measurement.md).

`measure.py` replaces `time.monotonic`, `monotonic_ns`, `perf_counter`, `perf_counter_ns`,
`process_time`, `process_time_ns` with a clock read from a host, and `time.sleep` with the host's
sleep, then runs each workload in its own child process with its own time cap.

```sh
# from the repo root; no venv is needed, only PYTHONPATH
PYTHONPATH=python-sdk python3.14 python-sdk/benchmarks/clock_patch/measure.py \
    --all --out "$TMPDIR/cp-314.jsonl"

# one cell, e.g. an asyncio sleep under the proposed clock, capped at 3 s
PYTHONPATH=python-sdk python3.14 python-sdk/benchmarks/clock_patch/measure.py \
    --cell a1 --model M1 --host engine --cap 3 --params '{"t":0.5}'
```

`--all` took 315 s on 3.14.6 and 333 s on 3.12.15 on one macOS arm64 machine (the (b) block is most of it); `--only a`, `--only b`,
`--only cd` run one block. It writes one JSON line per cell and a final `{"verdict": ...}` line.
Clock models: `M0` unpatched, `M1` the recorded clock (the proposal), `M2` a step-per-read
counter, `M3` a durable-sourced clock that jumps per read.

A cell that could not establish its precondition is `status: UNMEASURED` with a reason. It is
never counted as a pass.
