# Held runs and `--concurrency`, measured on the merged fix (cleat#4684)

Measured 2026-12-03 on one shared macOS arm64 host, PostgreSQL only. Refs cleat#4684 and cleat#3552. This document changes no product code. Every figure is **MEASURED**
(command named, one run unless a row says otherwise) or **UNMEASURED** (with what would measure it). A claim marked **READ** was read in the code at the commit named, and one marked **derived** is arithmetic on figures given beside it.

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
  A guest cannot time itself (its clock is virtual, READ `engine/lifecycle.go:255-262`, in `recordEvent`, the durable clock that feeds the guest's `Now()` comes from the run's seed and its recorded events), and a worker refuses guest egress to a loopback or private address unless the operator exempts it (READ `engine/egress_policy.go:59-60`, the loopback prefixes marked `exemptible`, and `cmd/cleat-worker/setup.go:296-301`, the `egress` field), so the observable is a call the guest makes. The tests are
  `cmd/cleat-worker/held_runs_gate_measure_test.go` and `cmd/cleat-worker/held_runs_other_tenants_measure_test.go` (build tag `heldmeasure`, in no CI build).
  Their absolute delays are the test worker's (`pollInterval` 1 ms, `newRealDeferPhaseWorker`, `cmd/cleat-worker/defer_phase_execute_test.go:304`), so R2 and R4 are comparisons between two modes, not production figures.
- **Guest:** the table's `guest` column: R2 to R4 run `residentsleep` in process, R7 runs `heldpy`, the rest `idle_held` and `greet`.
- **Load:** the host's 1-minute load at each row's start was 2.3 to 6.9 where read, never above 8. A row whose cell says **not read** has no reading, and it is not recoverable; nothing is claimed about its load. The one other container on the host (a PostgreSQL of another session) was observed once, at the start of the task, not per row.

## The table

`T` is the time from the start of the 1,000-run burst to the 1,000th `done`. **It includes the burst itself** (8 parallel API starters, 4.1 to 6.0 s of the 6.3 to 9.1 s), so it
can see a worker that uses half its slots only through the drain after the burst. Quick starts 60 s (R7: 90 s) after the first `IdleHeld` start in every row, the control included.

| row | build | guest | flags | held started | precondition (R1, R5, R6, R7: median `cleat_resident_runs`; R2 to R4: as the cell says) | result | load | status |
|---|---|---|---|---|---|---|---|---|
| R0 known positive | parent | idle_held / greet | `--concurrency 10` | 50 | 10 (settled) | **0 of 1,000 done at 125 s** (reproduces the issue's row A) | 3.3 | MEASURED |
| R1-off (a) | head | idle_held / greet | `--concurrency 10 --resident-max-runs 0` | 50 | gauge series absent, max 0 over 20 s (residency off) | 1,000 done, T = 7.7 s | 3.2 | MEASURED |
| R1-off (b) | head | idle_held / greet | same | 50 | same | 1,000 done, T = 9.1 s | 5.1 | MEASURED |
| R1-A | head | idle_held / greet | `--concurrency 10` | 50 | 17 (settled; the memory budget binds) | 1,000 done, T = 8.4 s; repeat 8.0 s | 3.3; 5.6 | MEASURED |
| R1-h5 / h9 / h10 / h11 | head | idle_held / greet | `--concurrency 10` | 5 / 9 / 10 / 11 | 5 / 9 / 10 / 11 (h11 not settled: min 4, max 11) | 1,000 done, T = 7.8 / 6.7 / 6.8 / 7.9 s | 4.5 / 4.1 / 3.1 / 2.9 | MEASURED |
| R1-60 | head | idle_held / greet | `--concurrency 60` | 50 | 17 (settled) | 1,000 done, T = 6.3 s | 3.4 | MEASURED |
| R2 held | head | residentsleep | `--concurrency 10`, two tenants | 10 of tenant A | `w.resident.Len()` = 10 = `--concurrency` | tenant B: 20 of 20 probes done, p50 29.4, p95 32.6, max 39.4 ms | 4.6 (one reading for both R2 modes) | MEASURED |
| R2 control | head | residentsleep | same, nothing held | 0 | n/a | 20 of 20, p50 28.9, p95 40.4, max 45.5 ms | 4.6 | MEASURED |
| R2 known positive | parent | residentsleep | same as held | 10 of tenant A | same | **probe 1 of 20 not done in 15 s** | not read | MEASURED |
| R3 gate_on | head | residentsleep | `--concurrency 10`, 32 held due in one second, backlog of 40 | 32 | `max_due_same_second` = 32, `inflight_at_due` = 10, `unattributed` = 0 | **max 10 simultaneous calls** (three runs: 10, 10, 10) | 4.9 (first run), 6.9 (second), third run not read | MEASURED |
| R3 mutant | head with the `holdEndedFor` admit check forced true | residentsleep | same | 32 | same | **max 42 simultaneous calls**, red | not read | MEASURED |
| R4 gate_on | head | residentsleep | as R3 | 32 | as R3 | delay after due, 32 wakes: p50 2,902, p95 3,456, max 3,924 ms (two more runs: p50 3,056 and 2,907; p95 3,660 and 3,479) | 4.9 to 6.9 | MEASURED |
| R4 residency_off | head | residentsleep | as R3, `w.resident = nil` | 32 | all 32 claimed and `next_wake_at` within 1 s of `created_at` + 10 s | p50 2,956, p95 3,549, max 4,010 ms | 6.9 | MEASURED |
| R5 threads | head | idle_held | `--concurrency 10 --resident-memory-budget-mb 8000` | 16 / 64 / 256 | 16 / 64 / 255 held, no OOM kill | threads 10 (0 held), 35, 84.5, 275; container memory 173, 256, 558 MiB | 3.8 | MEASURED |
| R6 store load | head | idle_held | same flags | 17 and 256 | 17 and 17; 255 and 256 | 210.7 and 2,985 statements/s on the row's database (60 s) | 2.9; 2.3 | MEASURED |
| R7 Python | head | heldpy / greet | `--concurrency 10` | 50 `heldpy` | 37 (settled) | held: T = 8.2 and 8.0 s; residency off: T = 7.9 s | 3.0; 2.5; 3.3 | MEASURED |
| R7 C# | n/a | none | n/a | n/a | n/a | not run: no in-tree C# guest can still be held when a 90 s-delayed burst starts (READ `engine/testdata/csharp_defer_order/Program.cs`, the `"sleep"` arm, `Deep(20, 400)`: 20 sleeps of 400 ms, about 8 s, then it completes; it is the only C# held fixture, used by `cmd/cleat-worker/a_csharp_guest_is_held_by_the_worker_through_a_sleep_test.go:32-47`) | n/a | UNMEASURED |
| R8 | n/a | n/a | n/a | n/a | n/a | dropped by the task: it asked for the deferred second-claim-round work | n/a | not run |

## Work conservation

On the merged build, with 5 to 17 runs held at `--concurrency 10`, a lone tenant's 1,000 quick runs finished in 6.3 to 8.4 s, against 7.7 and 9.1 s for the same build with
residency off, and the same row on the parent finished none in 125 s. Held runs did not stop other runs on this build, in either of two tenants (R2), and at 5, 9, 10, 11 and 17 held.
R3 shows the gate keeps simultaneous executions at the cap, so the fix is not buying throughput by overrunning `--concurrency`: 10 at most with 32 woken runs and a full backlog, and 42 once the gate is removed.
**What this does not show:** whether each free slot was used. The executing count read beside the burst (`executing` = leased-and-assigned minus `cleat_resident_runs`) had only 2 or 3 samples per row: samples count only while at least 10 Quick runs are not yet done, a window of about 2 to 3 s of the 6 to 9 s run at one reading a second, with residency off
(where `cleat_resident_runs` is absent and the subtraction is 0, READ `engine/resident.go:253-256`) read the same way. R1-A read a median 6 and 4 against 8 and 4 for the two controls, which is not separable from run to run. The pass criterion
(b) in the plan, a median at least 0.8 of the control's, is therefore **UNMEASURED** by these rows (what would measure it: the executing count at 100 ms, or a count of started guests), and criterion (a) alone (T within 1.2 times the slower control, 10.9 s) is met by every row.
Because T includes the burst, (a) bounds the drain after it only. A tighter test of "every free slot is used" would read the executing count at 100 ms or count started guests, which was not done.
`executing` over-counts: a woken run waiting at the gate has left the gauges (the new test) but still holds its lease.

## Design claims

- **Held runs no longer starve other runs (design section 6, R1 and R2): confirmed** on PostgreSQL at these sizes. R0 reproduces the old behaviour here, so the instrument can see it.
- **The gate bound (R3): confirmed.** `max_inflight` is a necessary-condition check: it sees a violation at the service the guest calls and cannot see execution outside the call.
  The mutant shows it can see one.
- **The wake delay (R4): no added delay is visible, but the instrument cannot resolve a small one.** Both modes are dominated by waiting for a slot held by a 3 s backlog call (p50 about 2.9 s either way).
  The instrument has no run with a gate that is known to add no delay and an empty backlog, so what size of added delay it would show is **UNMEASURED**; the reading is that a delay of seconds would move the p50 and one of tens of milliseconds would not be separable from the run-to-run spread (2,902 to 3,056 ms in R4 gate_on).
- **Threads (R5): about one OS thread per held run, still rising at 255 held.** Measured 10 / 35 / 84.5 / 275 threads at 0 / 16 / 64 / 255 held, and 558 MiB of 2 GiB at 255 held with no OOM kill; from 64 to 255 the count rose 190.5 for 191 held runs (**derived** from the row's counts). The criterion was built against a pre-run baseline of about 12 more threads per 16 held, plateauing, which the measurement does not show.
  The plan's criterion had two arms: `threads(16) - threads(0) <= 24`, and `(threads(256) - threads(64)) / 12` below `threads(16) - threads(0)`.
  **The first arm failed: 25 against 24** (35 - 10). **The second arm passed:** (275 - 84.5) / 12 = 15.9 against 25 (**derived**), so per 16 held the second step is below the first, but neither step is flat.
  R5 kept measuring at 64 and 256 after the first arm failed at 16, which the task's "a failing row stops" does not ask for; the extra points are reported as they are.
- **Store load (R6): reported, not judged** (the task names no threshold). `(2,985 - 210.7) / 239` is about 11.6 statements/s per held run. The top statements over the 256-held window (a separate run,
  `pg_stat_statements` reset at its start) were `BEGIN READ WRITE`, `SELECT set_config(...)`, `ROLLBACK` and the `workflow_signals` read, so one recheck is a four-statement transaction. That
  read ran 34,590 times in 60 s, 34,590 / 60 / 256 = 2.25 per held run per second (2.26 over 255 held), against a READ bound of about 2.125: `holdForRecheck` (`engine/resident.go`, the doc comment above it; `holdForSignal` when this was measured, renamed in cleat#4301) rechecks once straight away at the start of each hold and then every `RecheckInterval` (500 ms, `DefaultResidencyConfig`), and the `idle_held` guest starts a new hold every 8 s, so 2 + 1/8 per held run per second before any notify-driven recheck. The residual, about 0.13 per held run per second (`python3 -c "print(34590/60/256, 34590/60/256-2.125)"` gives 2.252 and 0.127), is about 6 % **above** that bound: the measured rate exceeds the hold-side count, which the plan pre-stated as a result. It is one extra read per 8 s hold. It is **not attributed**; two candidates, neither READ at a place nor measured: a `Nudge` wake, and the guest's own wait call reading the store once before it asks to be held.
- **Python (R7):** the same shape held (T 8.0 to 8.2 s held against 7.9 s off). 37 of 50 were held: the budget, 20 % of 2 GiB (the default, as the issue's row B), is 409.6 MiB, and the Python charge is 11 MiB (`defaultResidentInstanceBytes`, `engine/resident.go:32-45`), so 37 x 11 = 407 fits and 38 x 11 = 418 does not (**derived**).

## What each row did not measure

- **SQL Server and MySQL:** `reserveClaim` and `holdEndedFor` in `cmd/cleat-worker/setup.go` read only in-memory counts, upstream of the store, so only PostgreSQL ran. READ, not measured.
- The largest N is 256 held (R5, R6). Most rows are one run; repeated rows are R1-A, the R1 controls, R3 (three), R4 (three) and R7 (two or three). No p99.
- **N above 256, and the memory at which the worker is killed, are not wanted** (owner decision, 2026-12-18, cleat#4759): they are not measured, and no figure is claimed for them. The thread and memory cost of held runs is folded into cleat#4187's residency tuning (the resident-count limit and the memory budget), not a default change here.
- The in-process rows are not the container: R2 to R4 use a 1 ms poll, and R4's absolute delays are not a production wait.
- The 1-s sampling is too coarse for the executing count (above). The container host was shared; the load at each row's start is in the table, where it was read.
- The idle-backoff by pass code and the second claim round for a lone busy tenant were not exercised on purpose (deferred).

## Re-derivation

The session's scratch driver was not kept, and **this recipe has not been run**. It is rewritten from the plan and from `testdata/gomemlimit-mixed/gml_row.py`, which the driver was modelled on, so it is
not "the same sequence" as the driver: the figures above are not reproduced by it until someone runs it. Lines marked `# inferred` are not copied from `gml_row.py` (the done count there is `workflow_payloads`, the one used here).
Lines marked `# gml_row.py` are copied from it (`:304-316`, `:328-329`, `:444-455`).

    # images: ghcr.io/cleat-team/cleat-worker:develop-<full sha>, --platform linux/arm64 (head 7915ae2b..., parent 2607d8ea...)
    SFX=$(openssl rand -hex 3); N=cleat-4684-$SFX; IMG=ghcr.io/cleat-team/cleat-worker:develop-<full sha>
    PW=$(openssl rand -hex 8); ROW=r1a; C=10; H=50; ROWFLAGS=""          # per row; R5/R6: ROWFLAGS="--resident-memory-budget-mb 8000"
    docker network create $N-net
    docker run -d --name $N-pg --network $N-net --memory 1g -e POSTGRES_USER=cleat -e POSTGRES_DB=cleat \
      -e POSTGRES_PASSWORD=$PW postgres:16 -c max_connections=300 -c shared_preload_libraries=pg_stat_statements
    # per row (database r_$ROW), inside the network the DSNs name the container, port 5432:
    OWNER_DSN="postgres://cleat:$PW@$N-pg:5432/r_$ROW?sslmode=disable"; APP_DSN="postgres://cleat_app:$PW@$N-pg:5432/r_$ROW?sslmode=disable"   # inferred
    docker exec $N-pg psql -U cleat -c "CREATE DATABASE r_$ROW"
    docker run --rm --network $N-net $IMG --migrate-only --db "$OWNER_DSN"
    docker exec $N-pg psql -U cleat -d r_$ROW -c "ALTER ROLE cleat_app LOGIN PASSWORD '$PW'"   # gml_row.py:177
    #   then --generate-api-key <tenant> (flag as in gml_row.py) to get KEY
    docker run -d --name $N-w --network $N-net --memory 2g --memory-swap 2g --cpus 4 --platform linux/arm64 -p 127.0.0.1::8080 $IMG \
      --db "$APP_DSN" --migrate-db "$OWNER_DSN" --api-addr :8080 --concurrency $C --rate-limit 0 $ROWFLAGS   # inferred: the flag set is from the table
    PORT=$(docker port $N-w 8080 | head -1 | sed 's/.*://')
    # deploy: POST /api/definitions {"name": N, "wasm_bytes_base64": ...}, Authorization: Bearer $KEY   # gml_row.py:304-309
    #   names idleheld (idleheld/main.wasm) and gmlhello (hello/hello.wasm); python row: heldpy   # gml_row.py:444-446
    # start: POST /api/workflows/<name>/start {"input": ..., "entry_point": ...}, retried on 429   # gml_row.py:310-324
    for i in $(seq $H); do curl -s -XPOST -H "Authorization: Bearer $KEY" localhost:$PORT/api/workflows/idleheld/start \
      -d '{"input":{"hold_mib":0,"wait_s":8},"entry_point":"idle_held"}'; done     # gml_row.py:455
    sleep 60   # R7: 90
    seq 1000 | xargs -P 8 -I{} curl -s -XPOST -H "Authorization: Bearer $KEY" localhost:$PORT/api/workflows/gmlhello/start \
      -d '{"input":{"name":"w"},"entry_point":"greet"}'     # gml_row.py:457
    # once a second, until 1,000 done:
    docker exec $N-pg psql -U cleat -d r_$ROW -Atc "SELECT count(*) FROM workflow_payloads WHERE def_name='gmlhello' AND completed_at IS NOT NULL"   # gml_row.py:328-329
    docker exec $N-pg psql -U cleat -d r_$ROW -Atc "select status, coalesce(assigned_to,'')<>'', count(*) from workflow_leases group by 1,2"   # inferred
    curl -s localhost:$PORT/metrics | grep '^cleat_resident_runs'
    # R5: threads
    docker exec $N-w cat /proc/1/status | grep '^Threads:'      # median of 10 reads, 1 s apart, at H = 0, 16, 64, 256; also docker inspect --format '{{.State.OOMKilled}}' $N-w
    # R6: statements, read at t and t + 60 s after settling, delta / 60
    docker exec $N-pg psql -U cleat -d r_$ROW -c "CREATE EXTENSION IF NOT EXISTS pg_stat_statements"   # before the load
    docker exec $N-pg psql -U cleat -d r_$ROW -Atc "SELECT sum(s.calls) FROM pg_stat_statements s JOIN pg_database d ON d.oid=s.dbid WHERE d.datname='r_$ROW' AND s.query NOT LIKE '%pg_stat_statements%'"
    # cleanup on every path
    docker rm -f -v $N-w $N-pg; docker network rm $N-net
    # R2, R3, R4 (PostgreSQL DSN in CLEAT_TEST_POSTGRES; the tests fail, not skip, when it is unset)
    go test -tags heldmeasure ./cmd/cleat-worker/ -run '^TestHeldRunsOfOneTenantLeaveAnotherTenantsRunsAlonePostgres$' -count=1 -timeout 4m -v
    go test -tags heldmeasure ./cmd/cleat-worker/ -run '^TestHeldRunsGateBoundAndWakeDelayPostgres$' -count=1 -timeout 5m -v
    # the R2 known positive: copy the first file into a worktree of 2607d8ea and run with -run '.../^held$'
    # the gauge test (T2(d))
    go test ./engine/ -run '^TestAWokenRunWaitingAtTheGateIsNoLongerCountedOrChargedByTheResidentGauges$' -count=1 -v

The in-process rows use `postgresHBRig` (the rig `tenant_scale_measure_test.go` also uses) with the real `Worker` dispatch loop. They do not reuse that test's setup because it has no residency set and drives `reapOnce` and `claimGeneral` by hand, so it cannot hold a run.
The "Ungated" delay figure an earlier draft quoted is withdrawn: its run was not recorded.
