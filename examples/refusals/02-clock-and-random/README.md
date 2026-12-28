# 02: the clock and randomness

**Entry.** Workflow code must not read the wall clock or draw its own random numbers: a replay would see a
different value and take a different path. Go, Python and TypeScript each refuse this before a run exists, or, for
two TypeScript globals, make it safe instead of refusing it.

## What it shows

| source | rule | result |
|---|---|---|
| `testdata/go/time_now` | Go `E003`, `time.Now()` | refused |
| `testdata/go/math_rand` | Go `E007`, `math/rand` | refused |
| `python/sleep_and_time.py` | Python `PY004` (`time.sleep`) and `PY005` (`time.time`) | refused |
| `ts/timers.ts` | TypeScript `TS001`, `setTimeout` | refused |
| `ts/weakref.ts` | TypeScript `TS002`, `WeakRef` | refused |
| `ts/performance.ts` | TypeScript `TS003`, `performance` | refused |
| `ts/intl.ts` | TypeScript `TS006`, `Intl` | refused |
| `ts/date_and_random.ts` | `Date.now()` and `Math.random()` | **accepted** |

`TS004` and `TS005` are shown in entries 03 and 04.

## The command

```sh
./run.sh 02
```

The rows (`./run.sh --list` prints them) are, in the entry directory:

```sh
"$CLEAT" vet --lang go ./testdata/go/time_now
"$CLEAT" vet --lang go ./testdata/go/math_rand
PYTHONPATH="$REPO_ROOT/python-sdk" "$PY" -m cleat_sdk.vet python/sleep_and_time.py
"$TSCHECK" ts/timers.ts
```

`$CLEAT` and `$TSCHECK` are the built `cleat` and `cleat-ts-check` binaries. `$PY` is a Python 3.10 or later; the
runner picks one and prints which. `$REPO_ROOT/python-sdk` must be an absolute path, because the runner changes
into this directory first.

## Measured (2026-12-28, `./run.sh 02`)

```
Workflow:12: E003: time.Now() returns wall-clock time which differs across replays, breaking determinism
    → Use h.Now() for deterministic time.
Workflow:12: E007: math/rand default seed depends on wall-clock time, producing different results on replay
    → Use h.Random() for deterministic randomness.
python/sleep_and_time.py:8: PY004: time.sleep() is not allowed in durable functions: real-time sleep advances differently on each replay, breaking determinism. It also blocks its execution for its whole duration, and the instance timeout does not interrupt it (cleat#4403).: [suggestion: Use h.sleep() instead]
python/sleep_and_time.py:9: PY005: time.time() is not allowed in durable functions: wall-clock time differs across replays, causing divergent behavior.: [suggestion: Use h.now() for the replayable workflow clock instead]
ts/timers.ts:3:40: TS001 setTimeout: timers are not part of this runtime; use ctx.sleep (a durable sleep)
ts/weakref.ts:2:42: TS002 WeakRef: exposes garbage-collection timing, which differs between a run and its replay
ts/performance.ts:3:10: TS003 performance: an ambient clock outside the recorded host calls; use ctx.now()
ts/intl.ts:3:14: TS006 Intl: locale and timezone data are host-dependent
ts/date_and_random.ts: clean (scanned 14 identifier tokens)
```

Each refusal exits 1. The last line exits 0.

## Notes

- **`Date.now()` and `Math.random()` are not refused in TypeScript.** The JavaScript runtime replaces them with
  shims that return the recorded host clock and the recorded random value, so a replay sees the same ones
  (READ: `crates/cleat-js-plugin/src/shims.js:23`, `CleatDate.now`, and `:1133`, `Math.random`). `cleat-ts-check`
  therefore reports `ts/date_and_random.ts` clean. The row proves that, and no refusal is invented for it.
  UNMEASURED: that the shimmed values replay identically; that needs a TypeScript build and run, which this
  directory does not do.
- `cleat build` runs the same Go and Python checks and writes no artifact when they fail. Entry 03 shows the Go
  case as a runner row. The Python case was MEASURED by hand (`--target python` on `python/sleep_and_time.py` printed
  PY004 and PY005, then `determinism check failed ... no artifact was emitted`); it is not a runner row because a
  Python build needs `componentize-py` installed, so this entry's row is the checker on its own.
- Python's checker is `python-sdk/cleat_sdk/vet.py`; the codes are defined at the top of that file (READ,
  `:33-45`).
