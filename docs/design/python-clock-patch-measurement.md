# A guest-side clock patch for Python: measurement and verdict (cleat#5313)

**Verdict: NO-GO for the patch as proposed** (`time.monotonic` and the other five clocks return the
recorded clock, `time.sleep` becomes the durable sleep). It fails the pre-registered criterion (a):
five of six required M1 rows never return, on both interpreters. Criteria (b), (c) and (d) pass, so
the failure is the wait/poll one and not the GC/heap one. This is a **measurement only**: no patch
lands in the SDK, and nothing here changes product behaviour.

Every number below is **MEASURED** unless labelled DERIVED, READ FROM THE CODE or UNMEASURED.
Measured 2026-12-28 on macOS arm64 (kqueue), CPython 3.14.6 and 3.12.15 (no venv, `PYTHONPATH=python-sdk`),
develop `be1d2c3d8`. The harness is `python-sdk/benchmarks/clock_patch/measure.py`; the raw rows are
reproduced with the commands under "Reproduce".

## What was tried, and what it is NOT

The prototype is `install_patch` in `measure.py`. It saves the originals, then replaces six
clocks (`monotonic`, `monotonic_ns`, `perf_counter`, `perf_counter_ns`, `process_time`,
`process_time_ns`) with the model's clock and `time.sleep(s)` with `host.sleep_ms(int(s*1000))`.
`time.time` is left alone (PY005 owns it). The host's own waiting needs a re-entrancy carve-out,
which `install_patch` has: `LocalHostCalls.sleep_ms` calls the *module attribute* `time.sleep`
(`python-sdk/cleat_sdk/local_host.py:571`), so an uncarved patch recurses. A real patch needs it too.

Four clock models, so that the failures this task is measured against are reproduced as
known-positives rather than assumed:

| id | the clock returns | stands for |
|---|---|---|
| M0 | the real clocks | baseline, negative control |
| M1 | `host.now()` (recorded clock, ms, flat between events) | **the proposal** |
| M2 | `host.now()` + 1 ms per patched read | the step-per-read counter of #1300 |
| M3 | `host.now()` + J per read, J = 1 s and 1 h | the durable-sourced jump of #1386 |

**Not the wasm guest.** Rows are native CPython: kqueue rather than WASI `poll_oneoff`, 3.14.6
against the guest's 3.14.0 (`python-sdk/README.md:275`), and the host is a Python model of the engine
clock (`EngineClockHost`), not the engine. UNMEASURED with it: the per-read cost of a real host call
across the component boundary, the instance timeout, and parking. No wasm-component leg was built.

**The host model, from engine code (READ FROM THE CODE, not measured).**

- `now()` records no event and returns the later of two anchors (`engine/lifecycle.go:401`,
  `:421-428`).
- Both anchors are seeded from one workflow start time (`engine/engine.go:1168`, `seedNowMs`).
- A sleep records no event (`engine/durablecalls.go:961`). It sets `nowMs = anchor + duration` and
  completes at once if that is not after real now (`:999-1002`).
- A fresh sleep on a worker with a wake source parks; with none it suspends (`engine/park.go:156-167`,
  `:174`). The model simulates neither: every fresh-sleep row says so.
- So **"0 events recorded" on `EngineClockHost` is a property of the model**, not a result, and is
  kept out of the verdict. `LocalHostCalls`, whose `now()` records one event per read
  (`local_host.py:381-387`), is measured as the opposite case.

## (a) Code that polls the patched clock while really waiting: **fails**

One child process per row, one cap per row. "Reached its cap" means the child's own timer expired
(`finished=false`). Requested wait is 0.5 s for every row below. Wall time is from the saved original clock.

| cell | workload | M0 wall | M1 wall (3.14.6) | M1 wall (3.12.15) | M1 patched reads (3.14.6) |
|---|---|---:|---:|---:|---:|
| a1 | `asyncio.run(asyncio.sleep(0.5))` | 0.526 s | **cap, 10 s** | **cap, 10 s** | 48 in 28 selector wakeups |
| a3a | `asyncio.wait_for(fut, 0.5)` | 0.520 s | **cap, 10 s** | **cap, 10 s** | 49 |
| a3b | `loop.call_later(0.5, ...)` | 0.521 s | **cap, 10 s** | **cap, 10 s** | 48 |
| a4 | `while monotonic() < deadline: pass` | 0.500 s | **cap, 5 s** | **cap, 5 s** | 7,744,263 (CPU 4.89 s of 5.0 s) |
| a5 | the same with `time.sleep(0.01)` per pass | 0.500 s | 0.501 s | 0.509 s | 52 (about 50 durable sleeps) |
| a6l | `queue.get(timeout=0.5)`, `queue` first imported **after** the patch | 0.510 s | **cap, 10 s** | **cap, 10 s** | 21 |

- **The mechanism for a1, a3a, a3b (READ FROM THE CODE).** `loop.time()` is `time.monotonic()`
  looked up as an attribute at call time (`BaseEventLoop.time` in `asyncio/base_events.py`: line 773 on 3.14.6 and 745 on 3.12.15, `grep -n 'time.monotonic()'` on the installed file). A flat
  recorded clock never makes the timer due. The selector really blocks, wakes, and finds the same
  "now". The counts are measured; the per-wakeup split (some are zero-timeout passes) was not
  separated out.
- **a4** is the pure busy-loop: 100% CPU for the whole cap, 7.7 million patched reads.
- **a5 finishes**, because every `time.sleep` is a durable sleep that advances the recorded clock by
  10 ms. That is only on the model host: on a worker each fresh sleep would park or suspend
  (DERIVED, UNMEASURED on the engine), and a poll loop around `time.sleep` becomes about 50 parks.
- **a6l is the (a) wedge for code the patch *does* reach**, and the one that no source rule on a workflow's own code sees, because the stdlib call has no `time.` text in it:
  `queue` bound `monotonic` at import, so a module first imported after the patch binds the patched,
  flat clock while its lock wait really blocks in C for 0.5 s per pass. Precondition,
  `'queue' not in sys.modules` before `install_patch`, was recorded in the row (it held: importing
  `cleat_sdk.local_host` does not load `queue`, measured on both interpreters).
- **Known-positive for the stretch (a2, M2).** The step-per-read counter of #1300, `asyncio.sleep(0.1)`:
  2.615 s on 3.14 (2.600 s on 3.12), DERIVED 2.5 s. The same counter at 0.5 s (a1/M2): **62.94 s**
  (62.93 s on 3.12) against DERIVED 0.5²/(0.002·2) = 62.5 s. That reproduces the 62.5 s figure
  quoted for #1300 within 0.7%, so the instrument can see the stretch it is looking for. M3 (1 s per
  read) returns at 0.027 s: it ends the wait early instead.
- **Caveat on a4/a1 caps.** A capped row says "does not return in N s", not how long it would take.
  For a flat clock the answer is never.

**What M1 would need to pass** is a clock that advances with real elapsed time between recorded
events, which is a virtual clock, and out of scope (see "What would be needed").

## (b) GC cycles, heap high-water, wall time (the #1386 failure): **no difference**

Workload: one `host.sleep_ms(500)` at iteration 0, then N = 2,000,000 iterations, each building and
dropping a two-list reference cycle and reading `time.monotonic()` once. Replay legs are measured:
the record leg really waits 0.5 s and its `start_ms` is passed to the replay child, whose deadline
is then behind real time. Five arms × three runs (forward, reversed, forward). Plain legs give
collections, `ru_maxrss` and wall; separate `tracemalloc` legs give the peak (tracemalloc costs about 3.3× wall time on this loop, measured
once: 9.9 s against 3.0 s for the same replay cell, so it is kept out of the timing legs).

| arm (3 runs each) | collections per generation, 3.14.6 (gen0/1/2) | `tracemalloc` peak | `ru_maxrss` | replay wall (plain) |
|---|---|---:|---:|---:|
| M0 unpatched | 1760 / 160 / 1 (all three runs) | 183,189 B | 44-45 MB | 0.68-1.09 s |
| **M1 recorded clock** | **1760 / 160 / 1** | **184,013 B** | 44 MB | 1.38-1.70 s |
| M3, +1 s per read | 1760 / 160 / 1 | 184,013 B | 44-45 MB | 1.56-2.03 s |
| M3, +1 h per read | 1760 / 160 / 1 | 184,013 B | 44-45 MB | 1.60-2.72 s |
| M2, +1 ms per read | 1760 / 160 / 1 | 184,013 B | 44-45 MB | 1.60-1.77 s |

3.12.15: M0 4688 / 426 / 1 and M1 4689 / 426 / 1 (three runs each); peak 125,229 B against 125,757 B.
On 3.12.15 the plain replay wall is 0.43-0.57 s for M0 and 1.20-2.66 s for M1, and `ru_maxrss` 42.0-42.2 MB for M0 against 41.9-42.2 MB for M1 (re-run 2026-12-28 for the review; the 3.14.6 re-run gave 0.62-0.90 s against 1.35-1.62 s, and 44.7-44.8 MB against 44.8-45.2 MB, so the 3.14 table's ranges are one run's and vary by run). The re-run reproduced both NO-GO verdicts.

- **#1386's failure does not return at this layer.** 3 collections against 17 and 256 MB against
  32 MB came from Go's wasip1 GC pacer reading the WASI monotonic clock (a host-side clock on every
  runtime read). CPython's collector is allocation-count driven (thresholds 2000/10/10 on 3.14), with no clock on its
  trigger path; the counts are identical to the unit across all arms and all three runs, including a
  clock that jumps an hour per read. (CPython's `Python/gc.c` trigger was not re-read from source
  for this note: the claim rests on the measured identity of the counts, UNMEASURED beyond them.)
  The patch also does not change what the *guest's own runtime* reads, so a Go-pacer-style failure,
  if one exists for the Python component, is a separate question.
- **Wall time is the cost:** M1 replay is slower than M0 over 2,000,000 reads (the tabled ranges are 0.68-1.09 s against 1.38-1.70 s, which allow 0.3-1.0 s; the runs were not paired, so no tighter figure is derived)
  (0.15–0.5 µs per read at 2,000,000 reads, a Python-level clock function). A real host call across the component
  boundary would cost more, UNMEASURED.
- **Control (known-positive).** `gc.disable()`, N = 200,000, M0: collections 0/0/0 and a peak of
  30,398,530 B against 161,509 B for the same N with the collector on (188×); the control passed on both
  halves. On 3.12: 30,398,450 B against 66,797 B.
- **`LocalHostCalls`, record mode, M1, N = 200,000** (every patched read appends an event): 200,000
  events, `tracemalloc` 36.8 MB, `ru_maxrss` 116 MB against 44 MB, so about 184 B of tracemalloc heap per read;
  2,000,000 reads would be about 368 MB (DERIVED). This is the case where the patch reads the
  recorded clock through a host call that records: it must not.

## (c) Sleep and timer correctness under replay: **holds**

| cell | result |
|---|---|
| c1 | record, M1, `time.sleep(0.5)`: wall 0.500 s, `_now_ms` = `start_ms` + 500, patched `monotonic` delta 0.5 exactly |
| c2 | replay on a new host given c1's `start_ms`: wall 0.0 s, `would_wait_ms` 0, delta 0.5, **absolute values equal c1's** |
| c2k | known-positive for c2: replay with `start_ms` = real now gives `would_wait_ms` 383 and absolute values that differ, so c2's zero is not a blind probe |
| c3 | on `LocalHostCalls`, record the sleep alone and replay with reads around it: delta **0.0** (the replay host's `_now_ms` does not advance), absolute = the replay host's construction time. A record with a read either side then fails replay with `Replay mismatch at cursor 0: expected 'sleep_ms', got 'now'`: `LocalHostCalls` records `now` but never consumes it. Reported, not fixed; filed as **cleat#5341** against `python-sdk/cleat_sdk/local_host.py`. Fixed 2026-12-29 (cleat#5341): replay now consumes the recorded reads, so that record replays; a read absent from the log now raises a mismatch instead of returning the replay host's clock, so this row's first half (and `measure.py`'s c3 cell, which replays a `sleep_ms`-only log with reads around it) now records an exception row, and its c3b `replay2` reads `ok` where it read a `RuntimeError`; the published c3 numbers describe the behaviour before the fix |
| c4 | `time.sleep(0.0005)` becomes `sleep_ms(0)`: no wait (3 µs). `perf_counter()` deltas under 1 ms read 0, and `1000 / (perf_counter() - t0)` raises `ZeroDivisionError` |
| c5 | on a host whose fresh sleep suspends: a dependency's `for _ in range(3): try: time.sleep(1) ... except Exception: pass` swallowed `SuspendSentinel` **3 times** (it subclasses `Exception`, `host_calls.py:327`). Inside asyncio: awaited, the sentinel propagates; fire-and-forget, it is lost to the loop's exception handler |

c5 does not enter the verdict, but it is a real cost: a pure-Python dependency that retries around
`time.sleep` defeats suspension, and a suspended workflow that is not suspended is the failure the
sentinel exists to prevent. On the real path this would also need `SuspendSentinel` to stop being
an `Exception`, which is a product change and out of scope.

## (d) Does the step-per-read counter return? **No, for M1**

- d1, M1, 10,000 reads, no sleep: **1 distinct value**, 0 events on `EngineClockHost`; on
  `LocalHostCalls` record mode also 1 distinct value but **10,000 events** (the counter problem
  reappears as history growth rather than as clock steps).
- d2 (control), M2: **10,000 distinct values**. The distinct-value count is not blind.
- READ FROM THE CODE: the engine's `Now()` writes no history (`engine/lifecycle.go:401-428`), so M1
  on the engine does not grow it. The counter comes back only if the patch advances per read.

## The pre-registered rule, applied

Registered before running: GO needs every required row MEASURED and (a) no required M1 row reaches its
cap and none takes more than 2× or less than 0.5× its wait; (b) M1's per-generation collections and
`tracemalloc` peak inside [0.9 × min, 1.1 × max] of M0's three runs; (c) c1 and c2 hold, and d1 gives
1 distinct value against d2's 10,000. Required M1 rows: a1, a3a, a3b, a4, a5, a6l. A failed control
(a2, gc.disable, c2k, d2) makes its block UNMEASURED and no verdict is computed for it, a block row
that is missing, not MEASURED, or capped (no metrics) also makes it UNMEASURED (for (b) that is each of
M0's and M1's three runs in all of record, replay and replay-traced, a record leg with no `start_ms`
included, so a run dropped from both arms cannot pass on equal counts), and a killed or capped
row of (a) counts as having reached its cap. `evaluate()` in `measure.py` applies exactly this.

Result on both interpreters, from `measure.py`: **NO-GO**, `unmeasured` empty. Failed:
a1, a3a, a3b, a4, a6l (all reached their cap). Passed: a5, (b) (M1's peak is 0.4% above M0's, its
collections equal), (c), (d).

Mutation, for the harness itself: with `install_patch` made a no-op, every patched row turned
`UNMEASURED` ("patched=False but model M1") and the verdict read `UNMEASURED`, never `GO`. The file was restored and diffed against its backup by
content, and a1/M1 reached its 3 s cap again.

## Coverage: what the patch reaches and what it does not

The identity scan imports asyncio, threading, queue, sched, timeit, selectors, socket, subprocess,
concurrent.futures, logging, http.client, urllib.request, ssl, sqlite3 and multiprocessing (55
modules) and lists every global that `is` an original `time` function. **Bound at import, so NOT covered** (3.14.6 and 3.12.15 agree):
`queue.time`, `sched._time`, `subprocess._time`, `threading._time` (all `monotonic`) and
`timeit.default_timer` (`perf_counter`). A regex scan over whole files for `time.<name>(` call
sites, read against the stdlib files by hand (3.14.6 and 3.12.15 agree), gives these: clock reads the
patch **does** reach, by attribute at call time, in `asyncio.base_events` (1) and `concurrent.futures._base`
(4); one `time.sleep(delay)` in `subprocess` (a sleep, not a clock read, and a patched durable sleep);
and two `timeit` matches that are **docstring prose** (`-p/--process: use time.process_time() ...`),
not calls. `timeit` itself is bound at import (`default_timer`, above), so it is not covered. The AST pass in
`measure.py` checks only the `from time import ...` half (regex and AST agree there); it never counted
the `time.X(` call sites, so nothing cross-checks those counts but the hand read.

| path | Python-level, covered | not covered |
|---|---|---|
| `asyncio` loop time, `wait_for`, `call_later` | yes, by attribute | but see (a): covered means *wedged*, under a flat clock |
| code that does `time.monotonic()` at call time, including pure-Python dependencies | yes | |
| `threading.Event.wait(timeout)`, `Condition.wait(timeout)` | | C-lock-timed (`waiter.acquire(True, timeout)`, read from `threading.py` on 3.14.6 and 3.12.15): they never read `threading._time`, so import order does not matter and the C clock times them. Not measured here |
| `queue.get(timeout)` | | `queue` binds `monotonic` at import (`queue.time`). Imported *before* the patch: the deadline uses the original clock, and the C lock wait uses the C clock (a6a/a6b: 0.502 s and 0.500 s, MEASURED). Imported *after*: wedged (a6l, MEASURED) |
| `threading.Condition.wait_for`, `Semaphore.acquire(timeout)` | | read `threading._time` (bound at import) for the deadline, from the source on both interpreters. A late import's behaviour is **UNMEASURED**: no row |
| `sched`, `subprocess` timeouts, `timeit` | | bound at import |
| `select`/`kqueue`/`poll_oneoff`, socket and `ssl` timeouts, `sqlite3` busy timeouts | | C-level, READ FROM THE CODE |
| `time.clock_gettime`, `time.time`, `datetime.now` | | `clock_gettime` differs from the patched `monotonic` by > 1 s (MEASURED); the other two are PY005's |

**How the guest differs from these native rows (READ FROM THE CODE and prior measurement).** The guest
has one OS thread, and `queue.Queue().get(timeout=t)` there *busy-loops in the guest*, because (as that
measurement implies, not re-measured here) a lock wait with a timeout returns at once (5.17 CPU-s over 5 s, stopped by the instance timeout;
`python-sdk/cleat_sdk/vet.py:61-64`, measured 2026-11-26). So the native a6a/a6b/a6l rows above, where the
lock wait blocks in C, are what a native process does, not the guest: in the guest, an early-imported
`queue` busy-spins on the *original* clock and ends at about 0.5 s at full CPU, and a late-imported
one spins on the patched, flat clock until the instance timeout. Both are UNMEASURED on the component.

## What would be needed, and what is out of scope

A patch that is safe for waits must return a clock that **advances with real elapsed time within
a step** (recorded base + real delta), a virtual clock. Replay would then have to reproduce the
base and not the delta, which is a host-side design question. Neither is built or measured here, and
neither is PY016's source rule (#5310) or the quorum wait (#5312).

Even then it would not cover the table's "not covered" column, and it would still turn a dependency's
`except Exception` retry around `time.sleep` into a swallowed suspend (c5).

## UNMEASURED

- The wasm-component leg: per-read host-call cost, the instance timeout, parking, and the guest's
  `poll_oneoff`. A fresh sleep's park or suspend on a worker (rows a5, c1 and (b)'s record leg are DERIVED).
- CPython's `Python/gc.c` trigger read from source (the (b) claim rests on the identical counts).
- Python versions other than 3.14.6 and 3.12.15; platforms other than macOS arm64.
- The engine clock itself: "0 events" is a property of `EngineClockHost`.

## Reproduce

```sh
PYTHONPATH=python-sdk /opt/homebrew/bin/python3.14 python-sdk/benchmarks/clock_patch/measure.py \
    --all --out "$TMPDIR/cp-314.jsonl"        # 315 s wall on this machine; ends with a verdict line
PYTHONPATH=python-sdk /opt/homebrew/bin/python3.12 python-sdk/benchmarks/clock_patch/measure.py \
    --all --out "$TMPDIR/cp-312.jsonl"        # 333 s
```

`--only a|b|cd` runs one block. Timings vary run to run: re-derive rather than quote them.
