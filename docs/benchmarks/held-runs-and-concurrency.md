# Held runs and `--concurrency`, measured on the merged fix (cleat#4684)

Measured 2026-12-03 on one shared macOS arm64 host, PostgreSQL only. Refs cleat#4684 and cleat#3552. This document changes no product code. Every figure is **MEASURED**
(command named, one run unless a row says otherwise) or **UNMEASURED** (with what would measure it). A claim marked **READ** was read in the code at the commit named.

## What was asked

cleat#4684 reported that a worker whose `--concurrency` is no larger than the number of held runs finishes no other run. The fix (cleat#4702, `e25b7f49`) stops a held run
counting against `--concurrency` and makes a held run whose wait ended wait at a gate for a free executing slot. Its load measurements were deferred. The question here:
on a worker with the fix, do held runs leave the worker's slots, and other tenants' runs, alone, and does the fix stay work-conserving (a lone tenant's runs use every free slot)?

## Setup

- **Builds** (CI-built images of the repository `Dockerfile`, pulled for `linux/arm64`, not built locally):
  head `7915ae2bc0f745c39975321efa5e06bfd354a868` (image `e5bcd32cab48`) and the pre-fix parent `2607d8ea7c0f97c92e59b816913096bbeb79da08` (image `127bb933c3c7`).
  The parent is the first parent of `e25b7f49`.
- **Container rows:** one worker, `--memory 2g --memory-swap 2g --cpus 4`, `--rate-limit 0`, residency on (the default) unless a row says otherwise, beside `postgres:16`
  (one container, one fresh database per row). Guests: `IdleHeld` and `Quick` from `testdata/gomemlimit-mixed/` (`idle_held` with `{"hold_mib":0,"wait_s":8}`, and `testdata/hello/hello.go` `greet`), built by `build.sh go`.
  **They differ from the issue's `IdleHeld`:** this one registers no update handler and loops on an 8 s signal wait until cancelled, instead of 100,000 times.
- **In-process rows (R2, R3, R4):** the real `Worker` dispatch loop, real wasmtime and real PostgreSQL inside a `go test` process, with `testdata/residentsleep` guests and a counting HTTP service behind the guest's call.
  A guest cannot time itself (its clock is virtual, READ `engine/lifecycle.go`), and a worker container refuses guest egress to a private address, so the observable is a call the guest makes. The tests are
  `cmd/cleat-worker/held_runs_gate_measure_test.go` and `cmd/cleat-worker/held_runs_other_tenants_measure_test.go` (build tag `heldmeasure`, in no CI build).
  Their absolute delays are the test worker's (`pollInterval` 1 ms), so R2 and R4 are comparisons between two modes, not production figures.
- **Load:** the host's 1-minute load at each row's start was 2.3 to 6.9 where read (a few in-process runs have no reading), never above 8. The host held one other container (a PostgreSQL of another session) besides this task's.

## The table

`T` is the time from the start of the 1,000-run burst to the 1,000th `done`. **It includes the burst itself** (8 parallel API starters, 4.1 to 6.0 s of the 6.3 to 9.1 s), so it
can see a worker that uses half its slots only through the drain after the burst. Quick starts 60 s (R7: 90 s) after the first `IdleHeld` start in every row, the control included.

| row | build | flags | held started | precondition (median `cleat_resident_runs`) | result | load | status |
|---|---|---|---|---|---|---|---|
| R0 known positive | parent | `--concurrency 10` | 50 | 10 (settled) | **0 of 1,000 done at 125 s** (reproduces the issue's row A) | 3.3 | MEASURED |
| R1-off (a) | head | `--concurrency 10 --resident-max-runs 0` | 50 | gauge series absent, max 0 over 20 s (residency off) | 1,000 done, T = 7.7 s | 3.2 | MEASURED |
| R1-off (b) | head | same | 50 | same | 1,000 done, T = 9.1 s | 5.1 | MEASURED |
| R1-A | head | `--concurrency 10` | 50 | 17 (settled; the memory budget binds) | 1,000 done, T = 8.4 s; repeat 8.0 s | 3.3; 5.6 | MEASURED |
| R1-h5 / h9 / h10 / h11 | head | `--concurrency 10` | 5 / 9 / 10 / 11 | 5 / 9 / 10 / 11 (h11 not settled: min 4, max 11) | 1,000 done, T = 7.8 / 6.7 / 6.8 / 7.9 s | 4.5 / 4.1 / 3.1 / 2.9 | MEASURED |
| R1-60 | head | `--concurrency 60` | 50 | 17 (settled) | 1,000 done, T = 6.3 s | 3.4 | MEASURED |
| R2 held | head | `--concurrency 10`, two tenants | 10 of tenant A | `w.resident.Len()` = 10 = `--concurrency` | tenant B: 20 of 20 probes done, p50 29.4, p95 32.6, max 39.4 ms | 4.6 (the one reading) | MEASURED |
| R2 control | head | same, nothing held | 0 | n/a | 20 of 20, p50 28.9, p95 40.4, max 45.5 ms | 4.6 | MEASURED |
| R2 known positive | parent | same as held | 10 of tenant A | same | **probe 1 of 20 not done in 15 s** | not read | MEASURED |
| R3 gate_on | head | `--concurrency 10`, 32 held due in one second, backlog of 40 | 32 | `max_due_same_second` = 32, `inflight_at_due` = 10, `unattributed` = 0 | **max 10 simultaneous calls** (three runs: 10, 10, 10) | 4.9 (first run), 6.9 (second) | MEASURED |
| R3 mutant | head with the `holdEndedFor` admit check forced true | same | 32 | same | **max 42 simultaneous calls**, red | not read | MEASURED |
| R4 gate_on | head | as R3 | 32 | as R3 | delay after due, 32 wakes: p50 2,902, p95 3,456, max 3,924 ms (two more runs: p50 3,056 and 2,907; p95 3,660 and 3,479) | 4.9 to 6.9 | MEASURED |
| R4 residency_off | head | as R3, `w.resident = nil` | 32 | all 32 claimed and `next_wake_at` within 1 s of `created_at` + 10 s | p50 2,956, p95 3,549, max 4,010 ms | 6.9 | MEASURED |
| R5 threads | head | `--concurrency 10 --resident-memory-budget-mb 8000` | 16 / 64 / 256 | 16 / 64 / 255 held, no OOM kill | threads 10 (0 held), 35, 84.5, 275; container memory 173, 256, 558 MiB | 3.8 | MEASURED |
| R6 store load | head | same flags | 17 and 256 | 17 and 17; 255 and 256 | 210.7 and 2,985 statements/s on the row's database (60 s) | 2.9; 2.3 | MEASURED |
| R7 Python | head | `--concurrency 10` | 50 `heldpy` | 37 (settled) | held: T = 8.2 and 8.0 s; residency off: T = 7.9 s | 3.0; 2.5; 3.3 | MEASURED |
| R7 C# | n/a | n/a | n/a | n/a | not run: there is no in-tree held-loop C# guest (READ: the only C# held guest is a defer-order fixture) | n/a | UNMEASURED |
| R8 | n/a | n/a | n/a | n/a | dropped by the task: it asked for the deferred second-claim-round work | n/a | not run |

## Work conservation

On the merged build, with 10 to 17 runs held at `--concurrency 10`, a lone tenant's 1,000 quick runs finished in 6.3 to 8.4 s, against 7.7 and 9.1 s for the same build with
residency off, and the same row on the parent finished none in 125 s. Held runs did not stop other runs on this build, in either of two tenants (R2), and at 5, 9, 10, 11 and 17 held.
R3 shows the gate keeps simultaneous executions at the cap, so the fix is not buying throughput by overrunning `--concurrency`: 10 at most with 32 woken runs and a full backlog, and 42 once the gate is removed.
**What this does not show:** whether each free slot was used. The executing count read beside the burst (`executing` = leased-and-assigned minus `cleat_resident_runs`) had only 2 or 3 samples per row, because the whole
run lasts about 7 s at one reading a second. R1-A read a median 6 and 4 against 8 and 4 for the two controls, which is not separable from run to run. The pass criterion
(b) in the plan, a median at least 0.8 of the control's, is therefore **not decided** by these rows, and criterion (a) alone (T within 1.2 times the slower control, 10.9 s) is met by every row.
Because T includes the burst, (a) bounds the drain after it only. A tighter test of "every free slot is used" would read the executing count at 100 ms or count started guests, which was not done.
`executing` over-counts: a woken run waiting at the gate has left the gauges (the new test) but still holds its lease.

## Design claims

- **Held runs no longer starve other runs (design section 6, R1 and R2): confirmed** on PostgreSQL at these sizes. R0 reproduces the old behaviour here, so the instrument can see it.
- **The gate bound (R3): confirmed.** `max_inflight` is a necessary-condition check: it sees a violation at the service the guest calls and cannot see execution outside the call.
  The mutant shows it can see one.
- **The wake delay (R4): no added delay is visible, but the instrument cannot resolve a small one.** Both modes are dominated by waiting for a slot held by a 3 s backlog call (p50 about 2.9 s either way).
  Ungated, the delay was p50 92 ms, so a delay of seconds would show; one of tens of milliseconds would not.
- **Threads (R5): the design's figure is not confirmed.** The design's baseline was about 12 more threads per 16 held, plateauing. Measured: 25 more at 16 held (the pass line was 24), and about 1 thread
  per held run from 64 to 256 (275 at 255 held), with no plateau. This is a result. It did not run out of memory at 256 (558 MiB of 2 GiB).
- **Store load (R6): reported, not judged** (the task names no threshold). `(2,985 - 210.7) / 239` is about 11.6 statements/s per held run. The top statements over the 256-held window (a separate run,
  `pg_stat_statements` reset at its start) were `BEGIN READ WRITE`, `SELECT set_config(...)`, `ROLLBACK` and the `workflow_signals` read, so one recheck is a four-statement transaction. That
  read ran 34,590 times in 60 s, about 2.2 per held run per second, against the READ upper bound of 2 (one recheck per 500 ms): marginally above it.
- **Python (R7):** the same shape held (T 8.0 to 8.2 s held against 7.9 s off). 37 of 50 were held (the Python charge binds the budget).

## What each row did not measure

- **SQL Server and MySQL:** `reserveClaim` and `holdEndedFor` in `cmd/cleat-worker/setup.go` read only in-memory counts, upstream of the store, so only PostgreSQL ran. READ, not measured.
- No N above 200 (R5 and R6 stopped at 256 held), one run per row except R1-A, the R1 controls and R7 (two or three), and no p99.
- The in-process rows are not the container: R2 to R4 use a 1 ms poll, and R4's absolute delays are not a production wait.
- The 1-s sampling is too coarse for the executing count (above). The container host was shared; the load at each row's start is in the table.
- The idle-backoff by pass code and the second claim round for a lone busy tenant were not exercised on purpose (deferred).

## Re-derivation

    # the container rows: images ghcr.io/cleat-team/cleat-worker:develop-<full sha>, one PostgreSQL 16 container, one database and worker per row
    GOWORK=off CGO_ENABLED=0 go build -o $TMPDIR/gml/bin/cleat ./cmd/cleat && bash testdata/gomemlimit-mixed/build.sh go
    # per row: migrate (--migrate-only), cleat_app password, --generate-api-key, then the worker with the flags in the table, deploy idle and quick,
    #   start H idle_held runs, 60 s, start 1,000 greet runs, count done leases once a second
    # R2, R3, R4 (PostgreSQL DSN in CLEAT_TEST_POSTGRES; the tests fail, not skip, when it is unset)
    go test -tags heldmeasure ./cmd/cleat-worker/ -run '^TestHeldRunsOfOneTenantLeaveAnotherTenantsRunsAlonePostgres$' -count=1 -timeout 4m -v
    go test -tags heldmeasure ./cmd/cleat-worker/ -run '^TestHeldRunsGateBoundAndWakeDelayPostgres$' -count=1 -timeout 5m -v
    # the known positive for R2 is the first file copied into a worktree of 2607d8ea and run with -run '.../^held$'
    # the missing gauge test (T2(d))
    go test ./engine/ -run '^TestAWokenRunWaitingAtTheGateIsNoLongerCountedOrChargedByTheResidentGauges$' -count=1 -v
    # R5 reads Threads: from /proc/1/status in the worker container; R6 sums pg_stat_statements.calls for the row's database over 60 s
