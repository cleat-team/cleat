cleat#4507: a signal nudges the idle dispatch loop — measure MySQL/SQL Server latency, then send `timerWakeCh` from `handleSignal` so a suspended signal wait is served in ms

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat-worker/setup.go` (the idle dispatch loop's select and the wake channels) and `cmd/cleat-worker/server.go` (`apiServer.handleSignal`, after the write succeeds), their tests, one `changelog.d/` fragment, and `docs/reference/` only if a page states the idle wake behaviour. It must not run beside another task or pull request that changes `cmd/cleat-worker/setup.go` or `cmd/cleat-worker/server.go` — cleat#4515 S5, cleat#4514 S3 and cleat#4318 all do — if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4507 (PREDICTED from code, **not measured**): on MySQL and SQL Server there is no `NOTIFY`, so `notifyCh` is nil and a suspended run waiting on a signal is claimed at its next idle-backoff tick — up to 3.0 s late at the defaults — where PostgreSQL's NOTIFY resets the ladder (76–90 ms p50, #4491). cleat#4506 added `timerWakeCh`, read only by the idle backoff, and a bounded `dispatchNudger`; the same channel can carry a signal with one non-blocking send after `handleSignal`'s write succeeds.

**Read at your head, and quote what you find:** `dispatchLoop`'s idle `select` in `cmd/cleat-worker/setup.go` (the "No work found — progressive backoff" block; it reads `parentWakeCh`, `notifyCh`, and `timerWakeCh`); `cmd/cleat-worker/server.go`'s `handleSignal` and how `apiServer` reaches the worker; #4506's `timerWakeCh`/`dispatchNudger` shape and its wiring test (a nudger nothing calls passes its own tests); `tests/chaos/residency_bench_test.go` (PostgreSQL-only — the measurement to port).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4507` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **Measure first — this issue is a prediction until you do.** Port the harness's signal row to MySQL and to SQL Server (or run the same shape by hand) and report the before latency on each (p50/p95; state the run's shape and the unmodified tree as the falsification). If the before is not measurably late, say so and stop — the task becomes the measurement's report, and the nudge is not built on a guess.
2. **The nudge:** in `handleSignal`, after the signal has been written successfully, a single non-blocking send on the worker's `timerWakeCh` (the #4506 channel). Dialect-agnostic — do not branch on the driver (on PostgreSQL it is redundant with NOTIFY and harmless). A nudge that finds nothing falls back to the ladder, as #4506's does.
3. **The wiring test** (#4506 pattern): `handleSignal` reaches the wake channel on success and **not** on a refused signal; a nudger nothing calls must be caught.
4. **The after-measurement**, same shape and stores: the wake latency with the nudge (and state the single-worker caveat: the nudge reaches the worker that received the request; with several workers behind a load balancer the others keep their ladder — say in the PR that this is the limit and what it means).
5. **One `changelog.d/` fragment** (`fixed:` or `changed:` — say which and why).

**Not for this task:** a database-side wake or a smaller idle cap for the multi-worker case (not designed; say so), the timer path (#4506), #4318's compaction park, any migration.

## Acceptance

- The MySQL and SQL Server before/after numbers are in the PR, with the falsifying unmodified run; if the before was not late, the task says so and builds nothing.
- The wiring test proves the channel is reached on success and not on refusal.
- The caveat about multi-worker deployments is stated.
- `gofmt`, `go vet`, the touched packages' tests, the guards; per-dialect runs where the harness is dialect-parameterised.

CONTRACT.md is binding and wins where this file and it disagree.
