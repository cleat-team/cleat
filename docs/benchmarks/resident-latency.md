# Resident runs: what the latency rows measure, and a tuning recommendation (cleat#4187)

> **A report, not a gate, and not a public performance claim.** Nothing here fails CI, changes a
> worker default or moves a residency constant. The numbers describe one workload, on this machine,
> with `--concurrency 1` and one worker, unless a row says otherwise.
>
> **MEASURED** means run on this machine, with the command re-derivable from §10 and the raw row
> named. **DERIVED** is arithmetic on measured inputs. **READ** is a behaviour or a default taken
> from the tree at a `file:line`. **UNMEASURED** is a component that could not be measured, with the
> reason and what would measure it — never a pass. A row whose preconditions could not be
> established says UNMEASURED and is excluded from its table's denominator, not folded into it.
>
> The worker rows are **one campaign, taken on different days from different trees**: every
> `latency-*.jsonl` and `breakdown-*.jsonl` header names its own `tree_sha`, and they differ
> (`ce14345c`, `2b888239`, `be50d44f`, `11283400`, `8419aa8e`). The in-process baseline in §5 was
> measured on 2026-12-19 at `e7b3a28d`. Do not read two rows from different files as one series
> unless the note says to.
>
> **Machine:** Apple M4, 10 cores, 24 GiB, macOS 27.2.1, Go 1.27.5. The machine was shared and the
> load moved while the campaign ran: **1.12 to 4.53** on the four clean latency files and **5.58 to
> 32.23** on the three Go files (which is why those files carry no separated claim, §2.2 and §3). The
> load at each latency row is in that row. The in-process baseline's rows carry **no** load field
> (`idle_wake_cost_test.go` records none), so its load is given as one reading in §5.2 and cannot be
> re-derived per row.
>
> **The campaign crosses connection roles, and that matters to the cross-dialect comparison.** The
> PostgreSQL rows ran as the worker's own role, `cleat_app`, with RLS enforced (`db_role:
> "cleat_app (the worker's own role; the harness's reads are outside the counter)"`, `rls_applied:
> true`). The MySQL rows ran as **owner** (`root`) and the SQL Server rows as **owner** (`sa`), each
> file's `db_role` field naming it. The RLS startup refusal is PostgreSQL-only
> (`cmd/cleat-worker/main.go:2361`), so a MySQL or SQL Server worker has no equivalent role to run
> as; its rows are owner-run and are not a like-for-like role comparison with the PostgreSQL ones.

---

## 1. The answers, short

1. **A held wake is faster than a suspended one inside the window.** On all four clean latency
   files, off (residency `--resident-max-runs 0`) is above both held arms when the wait is inside
   the 10 s floor: by **14–75 ms** on the 8 s signal cells and **39–113 ms** on the 2 s timer cells
   (off's median minus the slower held arm's, §3). This is the campaign's one strong result.
2. **Past the window the arms are not separated, as designed** — the 20 s signal and 12 s timer
   cells are the control (§3.3). It carries the direction it should: no in-window claim survives
   there, and where the timer cells lean at all they lean *against* the held arms (off is 8.5–39.6
   ms below them; the signal cells lean far less and one of the four the other way). "Not separated"
   is not "the same", and §3.3 says both.
3. **The suspended wake's own replay is 24.8–51.8 ms** across the clean breakdown cells (Go ×
   PostgreSQL 24.8–46.5 ms at K = 0 … 500), and its history load is **per-event** (§7) — but the
   worker-side per-event slope is **indicative, not measured to the digit** (interval −31.8 to
   +99.5 µs/event), so the breakdown does not settle `--resident-replay-per-event` (§7).
4. **In-process, replay to the wait costs 0.78 ms (Go) and 9.10 ms (Python)** at the K = 0 cell —
   three events — and grows **16.0** and **7.9 µs/event** (§5). (The fits' intercepts at zero events
   are 0.705 and 9.070 ms; the cell has three events, and §5.2 gives both.) This is a **different
   quantity** from every worker row: it is instantiate + replay to the wait point, with in-memory
   stores, and it excludes the claim, the history load, the finalize and the component compilation —
   but **not** the instantiation, which is inside it and inside the worker's replay metric too (§5.4).
5. **The realised wait-length distribution is UNMEASURED.** No such distribution exists in this
   tree, and the three window constants cannot be tuned without it (§6). The benchmark's fixed
   waits (8 s, 20 s, 2 s, 12 s) are a workload the harness chose, and no hit rate is derived from
   them.
6. **At the shipped defaults the window is the floor for every run**: `--resident-replay-per-event`
   is 0, so `10 × (500 ms + 0)` = 5 s, clamped up to the 10 s floor (§8). The one flag the evidence
   moves is `--resident-replay-per-event`; every other default is left alone, and §8 says why for
   each.

---

## 2. Coverage: which cells exist, which are admissible, and which are missing

### 2.1 The matrix is partial, and this is the split statement

The campaign's guest × dialect matrix is **7 of 9 cells**: Go, Python and C# on PostgreSQL, and Go
and C# on MySQL and SQL Server. **Python on MySQL and on SQL Server has no raw file**, and that is
**UNMEASURED by scope, not by failure** — the sibling per-wait breakdown states the same two cells
with the same reason (`resident-latency-breakdown.md:107-112`): the campaign's pre-registered
sacrifice order put the C# cells first once Python × PostgreSQL was in hand, and the sibling
resident-latency campaign published no Python row on either dialect either (`raw/` holds
`latency-pg-python.jsonl` only). Neither cell failed its preconditions; neither was run.

Why the missing two are not simply filled in here: each needs a cell of its own (one dialect, one
guest, five trials, three arms, three reps) and the Python component built for that dialect's
container harness. That is a campaign run, not a note.

### 2.2 Files, and which of their cells may carry a claim

`noisy` is `load_before > 10 || load_after > 10` (the core count,
`tests/chaos/residency_bench_common_test.go:383`); a noisy rep is "not evidence of anything and is
excluded from any published claim" (`raw/README.md:47-49`). Separation is the harness's own rank
test over **rep medians**: do all three `off` rep medians lie on one side of all six `on`/`on2` rep
medians (`residency_bench_units_test.go:178-197`), `p = 2/C(9,3) = 0.0238` under no effect.

| file | `load_at_start` | noisy rows / 81 | carries a separated claim? |
|---|---:|---:|---|
| `latency-pg-csharp.jsonl` | 2.06 | 0 | **yes** — all 8 non-`queries` cells clean in all 3 arms |
| `latency-pg-python.jsonl` | 2.08 | 0 | **yes** |
| `latency-mysql-csharp.jsonl` | 2.08 | 0 | **yes** |
| `latency-mssql-csharp.jsonl` | 2.72 | 0 | **yes** |
| `latency-pg-go.jsonl` | 10.22 | 18 | **no** — 0 of 8 cells has the clean reps a claim needs: CANNOT SAY |
| `latency-mssql-go.jsonl` | 6.71 | 68 | **no** |
| `latency-mysql-go.jsonl` | 34.76 | 69 | **no** |

(`load_at_start` is the file header's own figure; the per-row `load_before`/`load_after` on the four
clean files range 1.12–4.53, and on the three Go files 5.58–32.23. A file is "clean" when no rep is
marked `noisy` at all, which is the only reading that lets a whole cell be published.)

All seven `breakdown-*.jsonl` are clean (**0 noisy** of 6 or 12 rows), and §7 uses them.

**The note recomputes the statistic; it does not quote the harness's printed line.** The harness
builds every arm's rep-median list by appending **every** rep's median and testing `r.Noisy` only to
count it (`residency_bench_common_test.go:808-820`), so a noisy rep is inside the list the
separation test consumes (`:855`). A published claim must feed only clean reps. So every separation
below was recomputed on the clean reps alone, and a cell the harness could call separated may read
CANNOT SAY here. Where the two disagree, the note's reading is the stricter one and is the one
published.

---

## 3. The measured rows

Medians of each arm's **non-noisy rep medians** (three reps per arm, two samples per rep, so up to
six samples per arm); `p = 2/C(9,3) = 0.0238`. A `—` means no clean rep contributed and the cell is
not published. The per-arm figures, with each arm's clean-rep count, are what §10's renderer prints —
run it before quoting any number here.

**The known-positive first, because it is what makes the comparison about the hold at all: every
in-window row took its intended path.** Each row carries a `paths` map, and in all four clean files
**18 of 18** 8 s-signal *trials* and **18 of 18** 2 s-timer *trials* show `held` on the `on`/`on2`
arms and `suspended` on `off` (nine rows of two samples each per cell per file, so 18 trials across
9 rows). The harness excludes a trial on the wrong path from the cell it belongs to
(`excluded_wrong_path`, 0 in every published row here), so this is a check the design already makes
— stated here because a `on` arm that happened to suspend would still print a number, and the
number would be the same quantity as `off`.

### 3.1 Inside the window: signal, 8 s

| guest | dialect | on | on2 | off | verdict |
|---|---|---:|---:|---:|---|
| C# | PostgreSQL | 48.1 | 46.0 | 73.1 | off ABOVE both, p = 0.0238 |
| C# | MySQL | 56.7 | 52.4 | 70.7 | off ABOVE both, p = 0.0238 |
| C# | SQL Server | 75.5 | 68.0 | 109.3 | off ABOVE both, p = 0.0238 |
| Python | PostgreSQL | 48.6 | 42.7 | 124.0 | off ABOVE both, p = 0.0238 |
| Go | any dialect | — | — | — | **CANNOT SAY**: no Go cell has 3 clean `off` and 6 clean `on`/`on2` reps |

### 3.2 Inside the window: timer, 2 s

| guest | dialect | on | on2 | off | verdict |
|---|---|---:|---:|---:|---|
| C# | PostgreSQL | 18.0 | 16.0 | 81.7 | off ABOVE both, p = 0.0238 |
| C# | MySQL | 15.9 | 18.8 | 57.7 | off ABOVE both, p = 0.0238 |
| C# | SQL Server | 29.3 | 31.2 | 108.2 | off ABOVE both, p = 0.0238 |
| Python | PostgreSQL | 19.8 | 18.6 | 133.1 | off ABOVE both, p = 0.0238 |
| Go | any dialect | — | — | — | **CANNOT SAY**, same reason |

### 3.3 Past the window: the control, not separated

Signal 20 s and timer 12 s are **NOT separated in any clean cell** — all three C# dialects and
Python × PostgreSQL, eight cells, every one reading NOT separated. Every arm suspends there with
nothing held, which is why the separated cells in §3.1 and §3.2 are the hold and not the harness.
(**No Go cell is in this count**: none has the clean reps a verdict needs, §2.2 — the Go files say
CANNOT SAY here as they do everywhere.)

**Read "NOT separated" carefully in the timer-12 s column, though: it is not "the same".** Every
timer-12 s cell reads off *below both* held arms — PostgreSQL C# 84.3 against 95.8/94.8, MySQL C#
58.0 against 66.5/59.9, SQL Server C# 111.4 against 127.1/124.9, Python × PostgreSQL 145.6 against
162.3/185.2 — so the held arms are *slower* past the window, in the same direction, on every guest
and dialect, by **8.5 to 39.6 ms** (the larger of the two held arms minus off). The control still
works as a control: that is the direction the in-window cells do not show, so no "residency is
always faster" story survives it. But the honest wording is **"not separated, and where it leans it
leans the other way"**, not "the arms agree". No cause is claimed for the lean: it is not measured
here, and `resident-suspended-runs.md` §10 (stage 5) is where a hold's value past the window would be decided. The **20 s
signal** cells lean far less and almost entirely the same way (the larger of the two held arms minus
off: PostgreSQL C# **3.9**, SQL Server C# **10.3**, Python × PostgreSQL **2.4**, MySQL C# **−0.9**,
the one cell that leans the other way) — so the lean is real in the timer column and faint but mostly
one-directional in the signal column.

### 3.4 The history rows (a signal wait with K calls before it)

The `history` row is the same 8 s signal wait with K = 0, 100 and 500 prior durable calls, so the
replay it wakes into is longer. Clean cells separate in the same direction at every K on every
guest × dialect measured: C# × PostgreSQL 48.5/48.2 vs 85.2 (K = 0), 35.3/37.5 vs 66.1 (K = 100),
36.5/46.1 vs 88.8 (K = 500); C# × MySQL 50.5/51.3 vs 79.6, 27.5/25.7 vs 58.4; C# × SQL Server
77.9/73.6 vs 114.9, 48.7/49.1 vs 92.7, 48.2/54.9 vs 107.3; Python × PostgreSQL 38.3/44.5 vs 123.2,
29.9/31.3 vs 103.5, 34.7/37.1 vs 111.8. **One cell does not separate: C# × MySQL at K = 500**,
where one `on` rep read 72.4 ms against the other two at 22.1 and 26.5 — a spread *inside* one arm,
not load. So the K = 500 story is weaker than K = 0 and K = 100 even on a clean file, and the K = 0
advantage should not be quoted as if it were the K = 500 one.

### 3.5 `start` is a row about the harness, not about residency

`start to first step` is not separated on any clean file (PostgreSQL C# 62.0/70.2 vs 62.7; MySQL C#
528.0/521.3 vs 529.4; SQL Server C# 558.1/556.8 vs 562.1; Python × PostgreSQL 114.2/120.3 vs 114.1).
It is the cold-start cost, every arm pays it, and it is the row that says the 14–113 ms wake figures
above are a *fraction* of the first step of a run. On the C# guest the dialects differ by about **9×**
on it (PostgreSQL 62 ms against MySQL 528 and SQL Server 558); that gap is not a residency effect,
is the same in every arm, and is not explained by these rows.

---

## 4. What the note must not claim, and why

- **Nothing from the three Go latency files as a separated comparison.** Their loads were 6.7, 10.2
  and 34.8 on a 10-core machine, 18/68/69 of their 81 rows are marked noisy, and no cell in any of
  them has three clean `off` reps and six clean held reps. The cells are printed as CANNOT SAY with
  the clean-rep counts that produced the verdict — not as "the same direction, weaker".
- **Nothing from a `queries` row as a per-wait wake cost.** The counter is read across the wake
  window only, so a held run's own `--poll` rechecks *between* waits are outside it (§9). PostgreSQL
  reports role-filtered statements, MySQL instance-wide statements and SQL Server instance-wide
  batches: **three different quantities**, never comparable (`raw/README.md:51-63`). The rows are
  quoted only with that label, and no cost is derived from them.
- **No p99 from six samples.** It is the maximum, and the harness says so
  (`residency_bench_common_test.go:859`). Every figure above is a median.
- **No comparison of the in-process baseline with any worker row.** §5 says what each counts and
  why they are different quantities.
- **Nothing from `benchmarks/wasm_bench_test.go` as evidence about the worker.** That suite runs on
  `engine.NewRuntime` (`benchmarks/wasm_bench_test.go:40,72,164,193,231,252`), which is the **wazero
  dev runtime** (`engine/runtime.go:97`), the path `cleatctl`, `cleat run` and `cleat-bench` take —
  not the wasmtime backend a worker dispatches to. It is a legitimate measure of the dev tooling and
  is not a measurement of a worker wake, so this note cites none of it. The one in-process number
  here (§5) comes from a test that **fails** unless the backend is wasmtime (`:66-90`), which is
  exactly the guard this suite does not carry.

---

## 5. The in-process baseline: a different quantity, reported beside the worker rows

### 5.1 What the instrument is

`cleat/wasmtest/idle_wake_cost_test.go` (`-tags wakecost`), quoted from its own header
(`:11-21`): it measures, per language, **instantiate + replay to the wait point** of a guest
suspended in one signal wait. What it **includes**: module instantiate and replay of the recorded
history, against a compiled, cached module, with in-memory stores, on wasmtime. What it **excludes**:
**component compilation, the claim, the history load and finalize** — all of which the worker's own
replay metric and the end-to-end rows do include.

Two properties make its rows trustworthy, and both are guards rather than prose: `requireWasmtime`
(`:66-90`) fails loudly if the backend is not wasmtime instead of letting the test env fall back to
the wazero dev runtime, and the test **cannot skip** (`:35-39`) — a missing component or backend is
`t.Fatalf`, which is why no skip-ledger fragment is declared for it. A run is rejected unless the
recorded history ends in `await_signals` (`:173-177`), so the number is never the cost of a guest
that returned without waiting.

**The Python arm's row says the wrong thing about itself, and the manifest says so.** The row's
`entry` field reads `idle_updates`, because the test hardcodes that label for the Python arm
(`:145`). What actually runs is the **chaosscript benchmark guest**: the component path dispatches
on the component's own single `run` export and ignores the entry label (`engine/component_cgo.go:1893`),
so passing the benchmark's component through `IDLESCALE_PY_WASM` runs the benchmark's task. The two
contrast rows in §5.3 are the check: the `idle_updates` fixture and the benchmark guest land within
one run's own spread of each other, which is what says the **component build**, not the guest, sets
Python's ~9 ms floor.

### 5.2 The baseline at the benchmark's own wait task

**MEASURED 2026-12-19**, `CGO_ENABLED=1`, wasmtime 51.0.2, loads **1.64–2.97** on 10 cores
(`sysctl -n vm.loadavg` around every run; the test records no load field, so this reading lives in
the session's own log and **not** in the committed rows — re-check it by re-running, not by reading
the files). The op list
is the harness's own (`residency_bench_common_test.go:472-476`) minus its trailing `call B`
(`:476`): `call A`, K × `call H`, `call Z`, `await_signal go` 8 s. `B` never executes — the run
suspends at the await — so the history is K+3 events, the same count the breakdown's store proxy
gates on. Rows are committed one file per K, plus two control runs per cell folded into that cell
(the controls reproduce their cells; they are not extra cells).

**`IDLESCALE_RAW` must be an ABSOLUTE path.** The test runs with its working directory at
`cleat/wasmtest/`, so a relative `IDLESCALE_RAW` writes under that package directory or fails with
`no such file or directory` — the same trap `raw/README.md` documents for `CLEAT_BENCH_OUT`
("the binary's working directory is `tests/chaos`, so `CLEAT_BENCH_OUT` must be absolute"). A first
attempt at this series failed on every run for exactly that reason and produced no rows; the
series below was re-run with `$PWD/docs/...` and all 24 rows landed.

**Go × the benchmark wait task** (persisted as `raw/inprocess-go-k<K>.jsonl`):

| K | events | n | p50 ms | p99 ms | min | max |
|---:|---:|---:|---:|---:|---:|---:|
| 0 | 3 | 4 | 0.782 | 0.954 | 0.734 | 1.079 |
| 10 | 13 | 2 | 0.899 | 1.173 | 0.857 | 1.306 |
| 100 | 103 | 2 | 2.337 | 2.726 | 2.184 | 2.871 |
| 500 | 503 | 4 | 8.768 | 9.480 | 8.179 | 9.481 |

Fit on the four cell medians: slope **16.0 µs/event** (SE 0.06), intercept **0.705 ms**, R² 1.0000;
residuals +0.029, −0.015, −0.018, +0.004 ms.

**Python × the benchmark wait task** (`raw/inprocess-python-k<K>.jsonl`):

| K | events | n | p50 ms | p99 ms | min | max |
|---:|---:|---:|---:|---:|---:|---:|
| 0 | 3 | 4 | 9.104 | 9.909 | 8.613 | 10.324 |
| 10 | 13 | 2 | 9.123 | 9.823 | 8.916 | 10.603 |
| 100 | 103 | 2 | 9.933 | 11.479 | 9.594 | 11.858 |
| 500 | 503 | 4 | 13.036 | 14.680 | 12.341 | 15.437 |

Fit: slope **7.9 µs/event** (SE 0.12), intercept **9.070 ms**, R² 0.9995; residuals +0.011, −0.050,
+0.049, −0.009 ms.

**Read the columns exactly.** `p50` is the median of the cell's runs. `p99` is the **worst** p99 among
them, not a median of p99s, because a median of two or four percentiles is a third percentile of a
four-sample sample; each run's own p99 is the **second-slowest** of its 101 samples (nearest rank,
idx = ceil(0.99 × 101) − 1 = 99), so `p99` here is a maximum of second-slowests. `min`/`max` are the
extremes over the cell's runs. `n` differs by cell because the K = 0 and K = 500 cells carry two
control runs each and the other two do not.

**DERIVED, and the point of the table:** at 503 events the per-event part is 8.1 ms of Go's 8.77 ms
wake — **the history, not the module, is what an in-process replay costs** once a run has a few
hundred events, because Go's 0.70 ms intercept is nearly nothing. Python is the other way round: its
9.07 ms intercept is most of its 9.10 ms K = 0 wake, its per-event term is about half of Go's, and
at the 503-event cell Python is still the slower wake (13.04 vs 8.77 ms). What the two fits say is
where each guest's cost lives, not that one is faster.

**These rows are a repeat, not the same rows an earlier session committed, and they agree.** The
earlier bundle (in this task's `artifacts/`, not committed) gave a Go slope of 15.8 µs/event and an
intercept of 0.698 ms, Python 7.5 and 8.723 ms. This run gives 16.0/0.705 and 7.9/9.070. A slope
that moved by 1–3% and a Python intercept by 4% on a shared machine is reproduce-not-differ
agreement; the note publishes this session's rows because those are the files in `raw/`.

### 5.3 Contrast rows that make the intercepts legible

| row | p50 ms | against the benchmark task's K = 0 cell |
|---|---:|---|
| Go × `testdata/updatelongwait`, 1 await event | 0.620–0.627 | 0.16 ms below it (0.78) — **not** the same guest, and the gap is larger than the 16 µs/event slope accounts for |
| Python × the `idle_updates` fixture, 1 await event | 8.763–9.044 | within 0.4 ms of it (9.10), which is one run's own spread here |

So the Go fixture's p50 says the opposite of what a same-intercept story would: it is 0.16 ms
**faster** than the benchmark guest at K = 0 despite one event instead of three, i.e. the two Go
guests differ by more than the history term. **The Python rows are the ones that carry the claim**:
the fixture and the benchmark guest land within one run's spread of each other, so on this evidence
it is the component build — not the guest — that sets Python's ~9 ms floor. The Go arm does not
support an analogous statement, and it is not made.

### 5.4 The three sentences this baseline must carry

1. **What it counts.** Instantiate + replay to the wait point, warm module, in-memory stores. It
   **excludes** the claim, the history load, the finalize and component compilation.
2. **The Python intercept is CPython start-up, and it IS inside the worker's replay number too.**
   `cleat_replay_duration_seconds` wraps `eng.Replay` (`cmd/cleat-worker/setup.go:5161-5164`), and
   replay instantiates on every execution — `linker.Instantiate` at `engine/backend_wasmtime.go:991`,
   `componentInstantiate` at `engine/component_cgo.go:2033`, the latter carrying the code's own note
   that a componentize-py build's "instantiation runs real guest code: CPython's own module
   initialisation" (`:1983-1984`). What is cached is the **compiled** module
   (`moduleCache`, `engine/backend_wasmtime.go:118-127`), not the instance. The breakdown's own
   header says the same in one line: `replay_includes: "compile, link, instantiate, history replay
   and the post-wake guest step"`. So Python's 9.1 ms start-up is a term in the worker's replay, not
   absent from it; Go's 0.7 ms is why a Go wake is tens of milliseconds and a Python one is not.
3. **A cold code cache is a different measurement.** `resident-suspended-runs.md` §9b records `replay_ms=2789` on a worker
   that had not seen the module. The baseline's "warm" is load-bearing and is stated beside every
   number.

---

## 6. Wait-length hit rates: UNMEASURED

> **UNMEASURED — the realised wait-length distribution.** Of the waits a representative workload
> actually takes, what fraction end within 10 s, 1 min and 5 min. **No such distribution exists in
> this tree.** The three window constants (`--resident-window-floor`, `--resident-window-cap`,
> `--resident-replay-multiplier`) are still, in their own help text, "UNMEASURED: a starting point"
> (`cmd/cleat-worker/config.go:189-191`), and one number — the hit rate at each of those cutoffs —
> is what would choose them. What would measure it: the collection window
> [cleat#5049](https://github.com/cleat-team/cleat/issues/5049) specifies — at least a day on a real
> deployment, a wait-duration histogram per wait kind, per-decision run identity, and replay cost.
> That issue is **OPEN**.

### 6.1 Why it cannot be derived here, each reason with its place in the tree

- **A durable sleep records no event at all.** `engine/durablecalls.go:948,954`;
  `engine/compaction.go:105-107` says `EventCodeSleep` has no event type and is never written. Sleeps
  are a common wait shape (`resident-suspended-runs.md` §4.4) and they leave no row at either end — so no query over
  `event_history` can see them.
- **A promise or child answer overwrites its await row and rewrites `created_at`.**
  `engine/flush.go:420-428` and `engine/store_event_write.go:174-181` are the same
  `ON CONFLICT … DO UPDATE SET … created_at = EXCLUDED.created_at` over an empty
  `await_child`/`await_promise`/`await_all_children` row — so the row that held the wait's start
  time is rewritten to the answer's time. An `await_child` that a wake finds still pending is
  **re-recorded on that same step**: `OverPending` leaves replay with `stepCount` ON the pending
  record (`engine/step_dispatcher.go:680`), and `Fresh` then records there again
  (`engine/children.go:358-359`), which is exactly what the comment at `:329-330` describes ("a wake
  that found its own pending record"). So its `created_at` is rewritten on every wake, and the start
  time is destroyed rather than re-recorded. (`await_any_child` is the exception in the other
  direction: a wake that finds it pending does **not** re-record — `:631-637`, "a call that has
  already recorded its suspend does not record another one", cleat#3391 — and the
  `created_at`-rewriting upsert does not apply to it either: `engine/flush.go:424`,
  `engine/store_event_write.go:63` and `:180` list only `await_child`, `await_promise` and
  `await_all_children` (`engine/children.go:633` says so itself), and a child's later answer is an
  ordinary insert at a later step (`:624`), not a reopen. So an `await_any_child` row keeps its
  original `created_at` — the wait's start — which makes Q1's `await_any_child` bucket the one wait
  type whose start time survives.)
- **A timeout records no event.** `engine/signaller.go:109-115`; `engine/promises.go:304-305`. A
  timed-out wait is therefore invisible at its end.
- **A successful run loses its history.** `finalize_workflow_status` with `'done'` runs
  `DELETE FROM event_history …` (`migrations/postgres/016_the_change_feed_is_written_by_triggers.sql:257-260`,
  the highest-numbered definition of that routine); compaction front-truncates older pairs
  (`engine/db.go:1247`).
- **The only lease-side value is a future or declared deadline, not a wake time.**
  `cmd/cleat-worker/setup.go:5325-5343`; for a signal wait it is exactly
  `await.created_at + timeout_ms` (`engine/signaller.go:234,242`), so subtracting `created_at`
  re-derives `timeout_ms` — a declared timeout. A child wait gets a substituted poll interval
  (`engine/executor.go:585`, `:791`).
- **A held run is invisible to every suspended-run query.** It stays `running`, `assigned_to` set
  and `held_generation = generation` (`migrations/postgres/012_…sql:11`, `engine/park.go:194-204`), so
  the population a suspended-run query sees is **exactly the waits residency did not hold** — the
  complement of the population a hit rate is about.

### 6.2 The exact SQL that would measure it, each labelled for what it returns

Publish the queries, not a number. Run per tenant: `event_history` and `workflow_leases` are
`FORCE ROW LEVEL SECURITY` with `USING (tenant_id = cleat.assert_tenant_set())`
(`migrations/postgres/001_schema.sql:2703,2709`), so a query must `SET cleat.tenant_id` or run as a
superuser (which silently bypasses RLS and reads every tenant's rows as if they were one).

```sql
SET cleat.tenant_id = '<tenant>';   -- RLS: cleat.assert_tenant_set()

-- Q1 — LABEL: declared deadlines of waits STILL suspended. Right-censored (these waits have not
-- ended), length-biased (long waits linger; the short ones a hit rate counts have already left) and
-- silent on durable sleeps. NOT a hit rate. status='ready' AND assigned_to IS NULL is how a
-- suspension is written; no statement writes 'suspended' (engine/store_lifecycle.go:1330-1338).
-- Only the await_any_child bucket has a start time that survives (see 6.1: the upsert does not
-- touch it and its wake does not re-record); for the other await types created_at may be the
-- answer's or a later wake's time, not the wait's start.
WITH suspended AS (
    SELECT id, tenant_id, next_wake_at
    FROM workflow_leases
    WHERE status = 'ready' AND assigned_to IS NULL AND next_wake_at > now()
),
last_await AS (
    SELECT DISTINCT ON (e.workflow_id) e.workflow_id, e.tenant_id, e.event_type, e.created_at
    FROM event_history e JOIN suspended s ON s.id = e.workflow_id AND s.tenant_id = e.tenant_id
    WHERE e.event_type IN ('await_signals','await_promise','await_child','await_any_child','await_all_children')
    ORDER BY e.workflow_id, e.step DESC
)
SELECT a.event_type,
       count(*)                                                                      AS still_suspended,
       count(*) FILTER (WHERE s.next_wake_at - a.created_at <= interval '10 seconds') AS due_within_10s,
       count(*) FILTER (WHERE s.next_wake_at - a.created_at <= interval '1 minute')   AS due_within_1m,
       count(*) FILTER (WHERE s.next_wake_at - a.created_at <= interval '5 minutes')  AS due_within_5m,
       percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM s.next_wake_at - a.created_at)) AS p50_remaining_s
FROM last_await a JOIN suspended s ON s.id = a.workflow_id AND s.tenant_id = a.tenant_id
GROUP BY a.event_type ORDER BY a.event_type;

-- Q2 — LABEL: the DECLARED-timeout distribution (a workload's timeout choices, not its wait
-- lengths). timeout_ms survives the promise-answer upsert because that upsert's SET list omits it.
SELECT CASE WHEN timeout_ms <= 10000  THEN '<=10s'
            WHEN timeout_ms <= 60000  THEN '<=1m'
            WHEN timeout_ms <= 300000 THEN '<=5m'
            ELSE '>5m' END AS declared_timeout,
       count(*) FILTER (WHERE event_type = 'await_signals') AS signal_waits,
       count(*) FILTER (WHERE event_type IN ('await_promise','promise_resolved','promise_rejected')) AS promise_waits
FROM event_history
WHERE timeout_ms > 0 AND event_type IN ('await_signals','await_promise','promise_resolved','promise_rejected')
GROUP BY 1 ORDER BY 1;

-- Q3 — LABEL: realised SIGNAL-wait distribution, UPPER-BOUNDED. Pairs each await with the next row
-- at a higher step; the gap includes the claim and the replay up to that row, so it is longer than
-- the wait. signalled=false is a timeout (no timeout event is ever written). Sleeps, settled
-- promise waits and child waits are absent for the reasons in §6.1.
WITH waits AS (
    SELECT tenant_id, workflow_id, step, created_at FROM event_history
    WHERE event_type = 'await_signals' AND timeout_ms > 0
), pairs AS (
    SELECT w.tenant_id, w.workflow_id, n.event_type = 'signal_received' AS signalled,
           n.created_at - w.created_at AS observed_wait
    FROM waits w JOIN LATERAL (
        SELECT e2.event_type, e2.created_at FROM event_history e2
        WHERE e2.tenant_id = w.tenant_id AND e2.workflow_id = w.workflow_id AND e2.step > w.step
        ORDER BY e2.step LIMIT 1) n ON true
)
SELECT CASE WHEN observed_wait <= interval '10 seconds' THEN '<=10s'
            WHEN observed_wait <= interval '1 minute'   THEN '<=1m'
            WHEN observed_wait <= interval '5 minutes'  THEN '<=5m'
            ELSE '>5m' END AS observed_wait,
       signalled, count(*) AS waits,
       percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM observed_wait)) AS p50_s
FROM pairs GROUP BY 1,2 ORDER BY 1,2;
```

**Dialect notes**, stated rather than written out, because the event semantics are identical but the
SQL is not: MySQL and SQL Server keep `status` and `next_wake_at` on `workflow_instances`
(`migrations/mysql/001_schema.sql:338`, `migrations/mssql/001_schema.sql:314`); they use `NOW(6)` /
`SYSUTCDATETIME()`, `SUM(CASE …)` in place of `FILTER`, `TIMESTAMPDIFF` / `DATEDIFF_BIG` for the
buckets, a correlated `ORDER BY … LIMIT 1` (MySQL 8) or `OUTER APPLY … TOP 1` (SQL Server) for Q3's
pairing, and have no `assert_tenant_set()` equivalent.

**The benchmark's fixed waits are not an input to any of this.** The harness chose 8 s, 20 s, 2 s and
12 s; those are a workload, not a sample of real waits, and no distribution is derived from them
here.

---

## 7. The per-wake split, from the sibling note

Cite, do not re-measure: `docs/benchmarks/resident-latency-breakdown.md` publishes claim, WASM load,
replay and finalize per guest × dialect, plus a store-side history-load proxy, and the note beside it
states what each instrument is. The findings this note builds its recommendation on:

- **Instantiation is UNMEASURED in every cell** — no campaign guest reaches the `TIMING-WASMTIME`
  print (`resident-latency-breakdown.md:128-131`). It is therefore **never** partitioned out of the
  replay number: the replay metric contains compile, link, instantiate and the post-wake guest step
  (`:135-138`), and its intercept in the fit is where those costs live.
- **The worker-path history load is UNMEASURED in every cell** — the worker's own
  `LoadEventHistory` had no duration instrument when measured (`:132-133`; cleat#5172 added one under `CLEAT_DEBUG_TIMING`, no row has run with it). The **store-side proxy is measured on
  all three dialects**: Go × PostgreSQL 0.75 → 2.59 ms over 3 → 503 events, C# × SQL Server 1.64 →
  2.23 ms over 3 → 103, C#/Go × MySQL 0.57–0.67 ms flat. **DERIVED** from the gate cell, that is
  about **3.7 µs/event** ((2.592 − 0.749) ms over 500 events) — a different component of the wake,
  taken outside every wake window and before the replay, so it is **not** added to the in-process
  slope.
- **The replay slope is indicative, not settled.** Go × PostgreSQL, the gate cell: **33.9 µs/event**
  (SE 15.3), 95% interval **−31.8 to +99.5**, intercept 30.57 ms, R² 0.71. An earlier run of the
  same cell gave 63.2 µs/event with the intercept agreeing closely (30.17 vs 30.57 ms). The interval
  contains 0, so **the breakdown does not settle `--resident-replay-per-event`.**
- **The suspended wake's replay is 24.8–51.8 ms** across the clean off rows (Go × PostgreSQL
  24.8–46.5), and **no residual is published** anywhere (`:19-21`). The 51.8 is C# × MySQL at K = 0;
  the range is over all seven clean breakdown cells, not one guest's.
- **The held arm's replay is UNMEASURED by absence** (`:119-122`): a held run never left its first
  execution, which records `cleat_fresh_duration_seconds`, not `cleat_replay_duration_seconds`.

---

## 8. The tuning recommendation, from these numbers only

**No default changes.** Each row names the flag, what the evidence supports (or that it cannot),
and the missing input where there is one. The shape of the recommendation in one paragraph, and it
is the note's whole point: **everything that decides the window is missing, and the one thing that is
measured — the replay slope — belongs to a flag whose effect is currently zero, because the floor is
10 s and the multiplier multiplies 500 ms.** So: keep every default, set `--resident-replay-per-event`
first from a better worker-side fit, and do not move the floor, the cap or the multiplier until the
hit rate exists.

| flag | default | what these numbers say | the missing input |
|---|---|---|---|
| `--resident-replay-per-event` | 0 | **The one flag the evidence moves.** The in-process slopes (**Go 16.0 µs/event, SE 0.06; Python 7.9, SE 0.12**) both lie inside the worker replay fit's 95% interval (**−31.8 to +99.5 µs/event**), which is the only agreement the two measurements can claim. That interval still contains 0, so the worker fit does not settle the flag — say so rather than quoting its 33.9 as the value. A defensible **starting value is 16 µs/event**: the larger of the two measured slopes, so the larger window of the two, and still inside the worker interval. DERIVED: the window is `multiplier × (fixed + events × per-event)` (`engine/resident.go:194-208`), so the 500 ms `--resident-replay-fixed` default is carried too — at the measured 503-event history the per-event term is 8.05 ms, the pre-clamp window is `10 × (500 + 8.05)` = **5.08 s**, and the 10 s floor clamps it back to 10 s. **The window does not move at all at 503 events**; the floor is first exceeded at about **31,250 events** (62× the measured history), so a set per-event cost changes nothing until histories are far longer than any measured here. **Do not add the 3.7 µs/event store proxy to either slope** — it is a different component of the wake, taken outside every wake window and before the replay, not a term missing from the replay. | more K points on the gate cell (5+ event counts), so the worker-side interval excludes 0; and a real workload's history lengths, because 16 µs/event only matters where histories are long. |
| `--resident-replay-fixed` | 500 ms | **The default's "0.44 to 0.67 s per claim" is a different quantity from the measured replay.** The measured replay of a suspended wake is 24.8–51.8 ms warm across the clean breakdown cells; the 0.44–0.67 s is a whole claim (poll lateness + claim + load + replay). **Do not "correct" the default from this note** — and note the flag is inert at the defaults, because it is multiplied by 10 and then swallowed by the floor. | a measured per-claim total on the same cells as the replay, which the breakdown does not publish as one number. |
| `--resident-window-floor` | 10 s | **It is the only thing setting the window today.** With `--resident-replay-per-event = 0`, `10 × (500 ms + 0)` = 5 s, clamped up to 10 s, so every run's window is exactly the floor (`engine/resident.go:194-208`, the `window()` clamp). The in-window cells that separate are **8 s** signal waits and **2 s** timers; the 20 s / 12 s cells are the control. So the measurement distinguishes only "≤ 10 s works" from "20 s is not held" — it does **not** locate the floor. | the hit rate at 10 s (§6): without it, no value in (0 s, 20 s) is distinguishable from another. |
| `--resident-window-cap` | 5 min | **Unconstrained by any evidence here: no measured cell has a wait between 20 s and 5 min.** The one relevant reading is the adverse one: past the window, where nothing should be held, off reads *below* the held arms in every timer cell and 3 of 4 signal cells (§3.3) — the held arms are slower. That says the cost of holding a wait you should not have held is real on this workload, without saying why; it is a reason to want the cap justified by measurement, not a value to pick now. | the hit rate's tail at 5 min, and a measured cost of a hold that ends far from its wake (which the §3.3 lean suggests exists but does not locate). |
| `--resident-replay-multiplier` | 10 | **Inert at the defaults, and it would remain inert at every measured wake length.** 10 × the largest measured suspended replay (51.8 ms) is **0.52 s** — under the 10 s floor with **19×** to spare. It only starts to matter once the per-event term is set and histories are very long: at 16 µs/event a 10 000-event history makes the per-event term 160 ms, so the whole window is `10 × (500 + 160)` = **6.6 s** — still under the floor, and it first exceeds 10 s at about **31,250 events**. | the hit rate, and a workload whose histories are long enough for the product to exceed the floor. |
| `--resident-max-runs` | 1024 | **Not a residency tuning question in this note: it is a ceiling, and memory bounds the count first** (`--resident-memory-percent` 20%). The per-language **table** charges are Go **24 MiB**, Python **11 MiB**, C# **34 MiB** (`engine/resident.go:43,52,60`); Go's ~4.75 MiB is a different thing — a **core module's read-at-the-wait charge** (linear memory at the wait plus the 1 MiB `residentStoreAllowance`, `engine/resident.go:37`; `--resident-memory-budget-mb` help, `cmd/cleat-worker/config.go:186`). Nothing here argues for moving it. | a worker at scale; out of this note's scope. |
| `--resident-memory-percent` / `--resident-memory-budget-mb` | 20 / 0 | **The charges are measured for MINIMAL guests and are floors for a guest that allocates before it blocks.** `engine/resident.go:23-28` says the table figures are for MINIMAL guests and that what a guest allocates before it blocks adds on top roughly **one for one** (measured: a guest that touched 64 MiB cost 64 MiB more), so a table entry "is a floor for a guest that does real work, never a ceiling". So 20% is a **derived** bound, not a cap on real guests: a guest's own allocation lands **on top** of its charge, and it is `--memory-soft-limit` that catches that, not this budget. | a real-workflow allocation distribution. |
| timer wake-up without polling; the MySQL / SQL Server wake path | — | **Already checked, and both closed:** cleat#4491 gave a due suspended timer a `timerWakeCh` + `wakeIdleDispatch`, and cleat#4507 made an API-accepted signal use the same channel (`cmd/cleat-worker/dispatch_nudge.go`, `setup.go:4021-4033`, `server.go:1766,1798`) — both **CLOSED 2026-12-09**. **What the measurement adds:** the timer 2 s cells separate on all three dialects and the 12 s cells do not, consistent with a hold that keeps the run off the idle ladder. **The MySQL / SQL Server wake path:** the 8 s signal cells there do separate (C# 70.7 vs 56.7/52.4 ms on MySQL, 109.3 vs 75.5/68.0 on SQL Server, `p = 0.0238`) — a hold already wins on those dialects at `--poll 500 ms`, and those cells ran as **owner** (preamble). The **cost** side — a held store-driven wait rechecking every `--poll` — is *not* in the `queries` row (§4), so the honest statement is **the benefit is measured and the cost is not**. | the recheck traffic of a held store-driven wait on MySQL and SQL Server, measured as `queries`-shaped counters **inside** the hold (`resident-suspended-runs.md` §9 item 5). |
| **Option A**: one `CLEAT_DEBUG_TIMING`-gated `elapsed_ms` field in `cmd/cleat-worker/setup.go` | — | **The follow-up that would fill the breakdown's two UNMEASURED cells while changing nothing the engine does** — it adds one field to a line already written under an existing flag. The breakdown ranks three options and Option A is the smallest (`resident-latency-breakdown.md:248-258`). The history-load half was built in cleat#5172; instantiation remains UNMEASURED. | — |

**Why no default moves, in the numbers.** The floor is the whole window at the defaults, and the
measurement cannot locate it — every in-window cell here is well under it (8 s and 2 s against a 10 s
floor), so a 10 s floor and a 5 s floor would both hold them, and neither the 20 s nor the 12 s cell
says where between 8 and 20 the boundary is. The per-event flag is the only one with a measured
value, and the worker-side evidence for it still straddles 0. The cap has no cell anywhere near it.
Moving any of them from these rows would be choosing a number the campaign did not measure — which is
the defect this whole series of notes exists to avoid.

---

## 9. What this did not measure

| item | label | the reading that stopped it |
|---|---|---|
| the realised wait-length distribution (§6) | **UNMEASURED** | no real wait data exists in the tree; durable sleeps record nothing, answers overwrite their await, successful runs delete their history. cleat#5049 is the open collection issue. |
| **Python × MySQL and Python × SQL Server** | **UNMEASURED by scope** | the campaign ran 7 of 9 guest × dialect cells; these two were never run, by the pre-registered sacrifice order, not by failure (§2.1). |
| C# in-process baseline | **UNMEASURED** | no `wakecost` twin exists for the C# guest, and the contract forbids building one here. |
| instantiation, per guest × dialect | **UNMEASURED** (inherited) | no campaign guest reaches the timing print (`resident-latency-breakdown.md:128-131`). |
| the worker-path history load | **UNMEASURED** (inherited) | no duration instrument existed on `execStore.LoadEventHistory` when measured (`:132-133`); `elapsed_ms` has since been added (cleat#5172) and no row has run with it, so only the store-side proxy exists. |
| the cost of a held store-driven wait's `--poll` rechecks | **UNMEASURED** | the `queries` counter is read over the wake window only, so a held run's between-wait rechecks are outside it (`raw/README.md:65-66`). |
| a loaded or multi-worker deployment | **UNMEASURED** | every row is one worker at `--concurrency 1`; the machine's own load was 1.12–4.53 on the clean files, not a load-test. |
| x86-64 | **UNMEASURED** | one machine, Apple M4 (arm64), at every row. |
| any cell marked noisy | **excluded** | the three Go latency files: 0 of their 8 non-`queries` cells has the clean reps a claim needs (§2.2). |

---

## 10. Re-deriving every number

One block, from a clean worktree at the head this note was written at. `$OUT` is
`docs/benchmarks/resident-latency/raw`; `$I` is the scratch build dir. The engine work needs
**CGO on** — `CGO_ENABLED=0` replaces the wasmtime backend with a stub
(`engine/backend_wasmtime_stub.go`), so a baseline obtained that way is not evidence about wasmtime.

```bash
# --- preparation (once, ~2 min) -------------------------------------------------------------
WASMTIME_ARCHIVE_OBJCOPY=$HOME/.rustup/toolchains/stable-aarch64-apple-darwin/lib/rustlib/aarch64-apple-darwin/bin/rust-objcopy \
  make wasmtime-archive
I=${TMPDIR:-/tmp}/idlescale; OUT=$PWD/docs/benchmarks/resident-latency/raw
mkdir -p "$I"/{bin,wasm/go,wasm/py,py}
CGO_ENABLED=1 go build -o "$I/bin/cleat" ./cmd/cleat
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o "$I/bin/cleat-linux" ./cmd/cleat
bash testdata/idle-scale/build.sh go            # the Go contrast fixture
bash testdata/idle-scale/build.sh python        # the Python idle_updates contrast fixture

# the benchmark's own Python guest (the same command tests/chaos' CLEAT_CHAOS_GUEST=python runs);
# $VENV is a venv with componentize-py==0.25.1 -- system python3 here is 3.9 and cannot install it
PATH="$VENV/bin:$PATH" PYTHONPATH=$PWD/python-sdk "$I/bin/cleat" build --target python \
  --entry $PWD/testdata/chaosscript_py/chaosscript.py:chaos_script -o "$I/py-chaos" \
  $PWD/testdata/chaosscript_py/chaosscript.py

# --- the op lists: the harness's own minus its trailing `call B` (which never runs) ----------
for k in 0 10 100 500; do
  python3 -I -c "import json,sys; k=int(sys.argv[1]); ops=[{'op':'call','name':'A'}]+[{'op':'call','name':'H'}]*k+[{'op':'call','name':'Z'},{'op':'await_signal','name':'go','ms':8000,'hit':'HIT','miss':'MISS'}]; print(json.dumps({'run':'x','ops':ops}))" "$k" > "$I/ops-$k.json"
done

# --- the baseline: two runs per K, then two controls per cell (K=500 then K=0, folded in) ----
# IDLESCALE_RAW MUST BE ABSOLUTE: the test's cwd is cleat/wasmtest/, so a relative path fails at the
# write, after all 101 samples are taken. $OUT above is $PWD/..., which is why this works.
for k in 0 10 100 500; do for r in 1 2; do
  IDLESCALE_GO_GUEST=testdata/chaosscript IDLESCALE_GO_ENTRY=script \
  IDLESCALE_INPUT="$(cat "$I/ops-$k.json")" IDLESCALE_RAW="$OUT/inprocess-go-k$k.jsonl" \
    go test ./cleat/wasmtest/ -tags wakecost -run 'TestIdleWakeCost/go' -count=1 -timeout 10m
  IDLESCALE_PY_WASM="$I/py-chaos/chaos_script.wasm" IDLESCALE_INPUT="$(cat "$I/ops-$k.json")" \
  IDLESCALE_RAW="$OUT/inprocess-python-k$k.jsonl" \
    go test ./cleat/wasmtest/ -tags wakecost -run 'TestIdleWakeCost/python' -count=1 -timeout 10m
done; done
for k in 500 0; do for r in 1 2; do
  IDLESCALE_GO_GUEST=testdata/chaosscript IDLESCALE_GO_ENTRY=script \
  IDLESCALE_INPUT="$(cat "$I/ops-$k.json")" IDLESCALE_RAW="$OUT/inprocess-go-k$k.jsonl" \
    go test ./cleat/wasmtest/ -tags wakecost -run 'TestIdleWakeCost/go' -count=1 -timeout 10m
  IDLESCALE_PY_WASM="$I/py-chaos/chaos_script.wasm" IDLESCALE_INPUT="$(cat "$I/ops-$k.json")" \
  IDLESCALE_RAW="$OUT/inprocess-python-k$k.jsonl" \
    go test ./cleat/wasmtest/ -tags wakecost -run 'TestIdleWakeCost/python' -count=1 -timeout 10m
done; done

# --- the contrast rows (one wait, no K) -----------------------------------------------------
for r in 1 2 3; do
  IDLESCALE_INPUT='{"wait_ms":8000}' IDLESCALE_RAW="$OUT/inprocess-go-default-fixture.jsonl" \
    go test ./cleat/wasmtest/ -tags wakecost -run 'TestIdleWakeCost/go' -count=1 -timeout 10m
  IDLESCALE_INPUT='{"wait_ms":8000}' IDLESCALE_RAW="$OUT/inprocess-python-idle-fixture.jsonl" \
    go test ./cleat/wasmtest/ -tags wakecost -run 'TestIdleWakeCost/python' -count=1 -timeout 10m
done

# record the load before and after each run: `sysctl -n vm.loadavg`. The rows carry no load field.
```

The worker rows are not re-run by this note — they are the campaign's, and each file's header names
the tree and command that produced it (`raw/README.md`, "Reproducing a cell"). To render this note's
tables from the committed files:

```bash
python3 -I - <<'PY'
import json, glob, os
med = lambda xs: (lambda s: s[len(s)//2] if len(s) % 2 else (s[len(s)//2-1]+s[len(s)//2])/2)(sorted(xs))
# latency tables: median of each arm's non-noisy rep medians (p = 2/C(9,3) when 3 off + 6 held reps survive)
for f in sorted(glob.glob('docs/benchmarks/resident-latency/raw/latency-*.jsonl')):
    rows = [json.loads(l) for l in open(f)]
    noisy = sum(1 for r in rows[1:] if r.get('noisy'))
    print(os.path.basename(f), 'load', rows[0].get('load_at_start'), 'noisy', noisy)
    cells = {}
    for r in rows[1:]:
        if 'samples_ms' not in r: continue
        cells.setdefault((r['Row'], r['Cell']), {}).setdefault(r['Arm'], {}).setdefault(r['Rep'], []).append(r)
    for (row, cell), arms in sorted(cells.items()):
        out = {}
        for a, reps in arms.items():
            rm = [med([v for x in rs for v in x['samples_ms']]) for rs in reps.values() if not any(x['noisy'] for x in rs)]
            if rm: out[a] = (med(rm), len(rm))
        s = ' '.join('%s=%.1f(n=%d)' % (a, out[a][0], out[a][1]) for a in ('on','on2','off') if a in out)
        off = [med([v for x in rs for v in x['samples_ms']]) for rs in arms.get('off', {}).values() if not any(x['noisy'] for x in rs)]
        rest = [med([v for x in rs for v in x['samples_ms']]) for a in ('on','on2') for rs in arms.get(a, {}).values() if not any(x['noisy'] for x in rs)]
        v = 'CANNOT SAY (needs 3 off + 6 held clean reps)' if len(off) < 3 or len(rest) != 2*len(off) else (
            'off ABOVE' if min(off) > max(rest) else 'off BELOW' if max(off) < min(rest) else 'NOT separated')
        print('   %-8s %-46s %s | %s' % (row, cell[:46], s, v))
# the in-process cells and fits
for lang in ('go', 'python'):
    pts = []
    for k in (0, 10, 100, 500):
        rs = [json.loads(l) for l in open('docs/benchmarks/resident-latency/raw/inprocess-%s-k%d.jsonl' % (lang, k))]
        p50 = med([r['p50_ms'] for r in rs])                  # note's column: median of the cell's runs
        p99 = max(r['p99_ms'] for r in rs)                    # note's column: worst p99, not a median of p99s
        mn = min(r['min_ms'] for r in rs); mx = max(r['max_ms'] for r in rs)
        pts.append((k+3, p50))
        print(lang, 'K=%-3d ev=%-3d n=%d p50=%.3f p99=%.3f min=%.3f max=%.3f' % (k, k+3, len(rs), p50, p99, mn, mx))
    xs = [p[0] for p in pts]; ys = [p[1] for p in pts]; n = len(xs)
    mx_, my = sum(xs)/n, sum(ys)/n
    sxx = sum((x-mx_)**2 for x in xs); sxy = sum((x-mx_)*(y-my) for x, y in zip(xs, ys))
    m = sxy/sxx; b = my-m*mx_
    res = [y-(m*x+b) for x, y in zip(xs, ys)]
    se = (sum(r*r for r in res)/(n-2)/sxx) ** 0.5
    print(lang, 'slope %.2f us/event (SE %.2f), intercept %.3f ms, R2 %.4f, residuals %s'
          % (m*1000, se*1000, b, 1-sum(r*r for r in res)/sum((y-my)**2 for y in ys), [round(r, 3) for r in res]))
PY
```

---

## 11. Deviations, and what is not done

**Deviations from the task's letter:**

1. **The wait-length hit rate is published UNMEASURED with three labelled queries, rather than as the
   contracted `next_wake_at − created_at` bucket table.** That expression measures a **declared
   deadline of waits that have not finished** — it cannot see durable sleeps, it cannot see a wait
   that ended (the answer overwrote the row), and it excludes every held run. Publishing it as a hit
   rate would be the exact green-that-measures-nothing this campaign is written against. The SQL is
   published instead, with its own label on each query. **The owner should know this is why the
   number is absent rather than small.**
2. **The baseline's Python rows carry `"entry":"idle_updates"` while the benchmark guest ran** (§5.1)
   — a field on the row that does not describe what produced it. The manifest in
   `raw/inprocess-README.md` states it, and so does §5.1.
3. **The baseline was re-run for this note rather than reusing the earlier session's rows**, and one
   attempt at it failed entirely before the rerun that produced the committed files. Its Go slope is
   16.0 µs/event against that session's 15.8, its Python 7.9 against 7.5 (§5.2); the committed rows
   are the ones in `raw/`. **The failed attempt is recorded because it looks like a working command
   that measured nothing:** a relative `IDLESCALE_RAW` sends the row beneath `cleat/wasmtest/`, and
   the test fails at the write, after all 101 samples have been taken, so the run's own output looks
   like a completed measurement right up to its last line.
4. **The wait-length SQL has not been run against a live database.** No local PostgreSQL server, and
   the running containers belong to other sessions. Costed and declined: it would validate the SQL,
   not the quantity, and the quantity is the note's subject.

**Not done:** no worker default changed; no residency policy code touched; the MySQL / SQL Server
wake path not implemented (and the measurement says it is worth one — §8's last rows); the
`#4162` design not touched; `#4187` not closed (a tuning recommendation without the hit rate does
not close it — an owner who reads §6 and decides anyway can close it, but that is the owner's call,
not this note's); the Python × MySQL and Python × SQL Server cells not run.
