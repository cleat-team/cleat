cleat#4403: the Python vet warns on `time.sleep` in an entry point — it cannot be interrupted by the instance timeout — and points at `h.sleep()`, with the determinism page saying why

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `python-sdk/cleat_sdk/vet.py` and its tests (`python-sdk/tests/test_vet.py`, `test_vet_monotonic_clock.py`), the cmd/cleat wrapper that runs the Python vet only if the warning must surface there, `docs/determinism.md` (beside its monotonic-clock section), and `python-sdk/README.md` only where the vet is documented. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4403 (measured for #4396): a 0.5 s `time.sleep` under a 150 ms instance timeout ran for **524 ms**, and the run failed only after the sleep returned. The sleep is a host-side wait on a WASI preview2 pollable, and epoch interruption fires only while guest code executes — so `time.sleep(3600)` holds an execution slot for an hour whatever `--wasm-instance-timeout` says. The durable sleep is `h.sleep()` (Python), replayable and virtual-time, and `docs/determinism.md` already documents it beside the monotonic-clock known issue. **This task is option B from #4396:** make the vet tell the author, at build time, before a workflow ships with an hour-long slot.

**Read at your head, and quote what you find:** `python-sdk/cleat_sdk/vet.py` and its existing rules (especially the monotonic-clock rule and `test_vet_monotonic_clock.py` — follow their shape: what a finding looks like, the message, and whether the vet warns or refuses); how the vet is invoked (`cleat vet`'s Python path in `cmd/cleat`, and `python-sdk/tests/test_vet.py`); `docs/determinism.md`'s "The monotonic clock is real elapsed time" section (the table and the `h.DurableSleep()`/`h.sleep()` row) and the known-issues it sits beside; the issue's "Not measured" list (C# `Thread.Sleep`/`Task.Delay`, other blocking pollables) — do not claim more than the issue does.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4403` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **A vet rule for `time.sleep`** (including `import time; time.sleep(...)` and `from time import sleep` forms) in a Python entry point, with a message that says what is wrong (it is a host-side wait the instance timeout cannot interrupt) and what to use (`h.sleep()`, the durable sleep). Follow the existing vet rules' severity: if the vet's contract is "refuse what would be wrong at build time", this is wrong at build time for a durable-workflow author — match the monotonic rule's choice and say why; do not invent a new exit code or a third severity.
2. **Tests, in the monotonic rule's shape:** a fixture with `time.sleep` warns with the message naming `h.sleep()`; a fixture using the durable sleep is silent; the existing vet tests stay green; a mutant that removes the rule turns the first red.
3. **The documentation:** one entry beside the monotonic-clock known issue in `docs/determinism.md` — what `time.sleep` does under the wall-clock budget (the 524 ms/150 ms measurement, cited to #4396/#4403), and that `h.sleep()` is the replayable form. A sentence in `python-sdk/README.md` only where the vet is documented.
4. **State plainly what this does not fix:** the timeout still cannot interrupt a host-side wait; C# `Thread.Sleep`/`Task.Delay` and other blocking pollables are unmeasured and not covered.

**Not for this task:** the wasmtime instance timeout or the pollable path (options A/C in #4396), C# behaviour, any host-call or ABI change, any migration.

## Acceptance

- The rule warns (or refuses, per the vet's own contract, with the reason stated) on `time.sleep` and names `h.sleep()`; the durable form is silent; the mutant is red.
- The determinism-page entry cites the measurement and the issue; no claim about C# or other pollables that the issue does not support.
- `gofmt`, `go vet`, the Go tests, the Python vet tests (`python-sdk/tests/`), the doc guards; per-dialect not applicable — say so.

CONTRACT.md is binding and wins where this file and it disagree.
