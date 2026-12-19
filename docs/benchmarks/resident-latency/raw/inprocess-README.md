# The in-process baseline rows (`inprocess-*.jsonl`)

Rows from `cleat/wasmtest/idle_wake_cost_test.go`, behind the `wakecost` build tag. They are **a
different quantity** from every `latency-*.jsonl` and `breakdown-*.jsonl` file in this directory, and
are never compared with them as if they were the same. What this instrument counts: module
instantiate and replay to the wait point, against a compiled, cached module, with in-memory stores,
on wasmtime. What it excludes: component compilation, the claim, the history load and finalize —
all of which the worker rows include. The test's own header (`:11-21`) is the authority; the note
that reads these rows is `docs/benchmarks/resident-latency.md` §5.

**A row cannot say which cell it belongs to, which is why the file name does.** `IDLESCALE_INPUT`
is not recorded in the row, `entry` is hardcoded per language, and the module is the same bytes at
every K. So one file per K, `inprocess-<guest>-k<K>.jsonl`, and the name carries the cell:

| file | guest that ran | `entry` field | K | events in history |
|---|---|---|---:|---:|
| `inprocess-go-k{0,10,100,500}.jsonl` | `testdata/chaosscript` (`IDLESCALE_GO_GUEST`) | `script` (correct) | 0, 10, 100, 500 | K+3 |
| `inprocess-python-k{0,10,100,500}.jsonl` | the chaosscript component, built by `cleat build --target python` | **`idle_updates` — does not describe what ran** | 0, 10, 100, 500 | K+3 |
| `inprocess-go-default-fixture.jsonl` | `testdata/updatelongwait` (the fixture's own guest) | `update_in_a_long_wait` | none | 1 |
| `inprocess-python-idle-fixture.jsonl` | `testdata/idle-scale`'s `idle_updates` fixture | `idle_updates` (correct) | none | 1 |

**The Python rows' `entry` field is wrong by construction.** The test hardcodes `idle_updates` for
the Python arm (`:145`) because that was the fixture it was written for, but the component path
dispatches on the component's own single `run` export and ignores the entry label
(`engine/component_cgo.go:1805`). Passing the chaosscript component through `IDLESCALE_PY_WASM`
therefore runs the benchmark's task, and the row still says `idle_updates`. The two contrast rows
are the check: their p50 medians are 8.967 ms (`idle_updates` fixture) and 9.104 ms (the benchmark
guest), a gap of **0.137 ms** — inside one run's own spread, which is what says the **component
build** sets Python's floor and not the guest. `resident-latency.md` §5.3 states the same comparison
as "within 0.4 ms", one run's spread; the two documents agree.

**The two control runs per cell are folded into the K = 0 and K = 500 files.** The series was run
K = 0, 10, 100, 500 twice each, then K = 500 twice and K = 0 twice again as controls; the control
rows are appended to the cell they repeat, so those two files hold four rows and the other two hold
two. `n` in the note's tables is therefore 4, 2, 2, 4. The rows carry their own `utc`, so the repeat
is visible without trusting this paragraph.

**The op list** is the benchmark's own minus its trailing `call B`, which never executes because the
run suspends at the await: `call A`, K × `call H`, `call Z`, `await_signal go` at 8 s. The history is
K+3 events, the same count the per-wait breakdown's store proxy gates on. Reproduce with the block
in `docs/benchmarks/resident-latency.md` §10.

**No load field.** The test does not record the host load; `sysctl -n vm.loadavg` was read before and
after every run and the set was taken at **1.64–2.97** on 10 cores. That reading is in the session's
own log, not in any file here, and cannot be re-derived from the rows — re-check it by re-running.
The range is stated in `docs/benchmarks/resident-latency.md` (its "The baseline at the benchmark's
own wait task"), not in a row: the row format has no key for it and
adding one would mean editing the test, which this child does not do.
