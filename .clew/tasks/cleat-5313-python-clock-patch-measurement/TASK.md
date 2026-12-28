cleat#5313 (measurement only): measure a guest-side clock patch for Python (time.monotonic and friends on the recorded clock, time.sleep on the durable sleep) against the failures of cleat#1300 and cleat#1386

Read cleat#5313, cleat#1300 and cleat#1386 (the two failed attempts: a step-per-read counter made a 500 ms sleep take 62.5 s; a durable-sourced clock ran 3 GC cycles instead of 17 and reached a 256 MB heap against a 32 MB limit), the python-sdk's time handling (python-sdk/cleat_sdk/host_calls.py, sdk start-up in python-sdk/cleat_sdk/, and the existing determinism tests), and the local harness (python-sdk/cleat_sdk/local_host.py). One PR; measurement only — no product behaviour change.

**Measure the idea.** A guest-side patch at SDK start: replace time.monotonic/monotonic_ns/perf_counter/perf_counter_ns/process_time/process_time_ns with functions built on the recorded clock (h.now() / the durable clock) and time.sleep with the durable sleep, so pure-Python dependencies are covered and not only workflow source. C-level callers would bypass it — say which library paths are Python-level only.

**What to measure (record numbers and method):** (a) an asyncio loop or any code that polls a patched clock while really waiting — does it busy-loop/wedge or stretch a 500 ms wait (the #1300 failure)? (b) GC cycles, heap high-water and wall time of a bounded replay workload under the patch vs unpatched (the #1386 failure: 3 vs 17 GC cycles, 256 MB vs 32 MB); (c) sleep/timer correctness under replay; (d) whether the step-per-read counter problem returns. Say what the patch would and would not cover, and give a go/no-go with the evidence. Do not land any patch code into the SDK; the harness or script used may live in the PR (name it) or under a testdata/benchmark path.

Not in scope: building the virtual clock, a host-side monotonic clock, PY016 (#5310), the quorum wait (#5312).

PR: READY; `Closes #5313` on its own line; `Refs #1300`, `Refs #1386`; body Summary, Verification (the commands, the numbers, the method), Deviations (or none), Not done; branch `feature/cleat-5313-python-clock-patch-measurement`; merge by the agent; never merge on red.
