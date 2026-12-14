# cleat#3806: what compaction does to a long `WaitForEvent`

Measured 2026-12-14 on one machine (macOS arm64 host, PostgreSQL 17 in Docker, worker built from `develop` `6bb0c9b5`), one run per arm.
Every number below is **MEASURED** unless it says DERIVED or READ. `raw.jsonl` holds every sample, the per-cycle records and the publish
probe (the audit's per-row `I`/`D` records are dropped from it; the `P` boundary rows stay, with the count dropped).

## Re-run

    make wasmtime-archive
    go build -o $B/dev/ ./cmd/cleat ./cmd/cleat-worker                        # develop as shipped (300 s cap)
    # load build: set eventRecheckMaxMs = 6000 in engine/wait_for_event.go, build to $B/load/, then git checkout the file
    # park build: the same with eventRecheckMaxMs = 12_000, to $B/park/
    python3 testdata/wait-event-compaction/run.py --arm L --bin $B/load --out L.jsonl   # ~25 min
    python3 testdata/wait-event-compaction/run.py --arm C --bin $B/dev  --out C.jsonl   # ~35 min
    python3 testdata/wait-event-compaction/run.py --arm Q --bin $B/park --out Q.jsonl   # 22 min
    python3 testdata/wait-event-compaction/run.py --self-test                           # no Docker

Exit status: 0 measured, 1 a finding, 2 UNMEASURED, 3 harness error, 64 usage. `audit.sql` (scratch database only) adds row triggers that
record every `event_history` insert and delete, and, inside the compacting transaction, the run's live rows by kind right after the delete.
The first real cycle of each arm is the positive control for the compaction trigger (a `P` row in the same transaction as the `D` rows,
paired with a `compact completed` line). Not run: an injected-defect control on the `P` trigger itself.

## Arms and builds

| arm | worker | flags | what it is |
|---|---|---|---|
| L | `eventRecheckMaxMs = 6000` build (sha256 `9915f5de0d8e`) | defaults (`--compaction-threshold 100`, `--compaction-interval 5m`) | the 6 s re-check the task describes; main run plus a matched run whose definition has `max_history_length = 1000000`, so it is never compacted |
| C | `develop` as shipped (sha256 `3439dfec79c3`), 300 s cap | `--compaction-threshold 10` | the cadence that ships today |
| Q | `eventRecheckMaxMs = 12_000` build (sha256 `f5726c86b1ea`) | `--max-quota-events 60` | a run that parks between checks, with a small cap |

The build is checked from data: the `await_signals` rows' `timeout_ms` set was `{6000}` (L), `{6000, 12000, 24000, 48000, 96000, 192000, 300000}`
(C) and `{6000, 12000}` (Q).

## Results

### L: default threshold (100), 6 s re-check, 3 of 3 cycles reconciled

| cycle | rows before (call + await) | deleted | rows after | log `events→kept` | `intervening` | `event_count` | `state_size` |
|---|---|---|---|---|---|---|---|
| 1 | 99 + 99 | 148 (74 + 74) | 25 + 25 | 198→50 | 0 | 0 | 16,564 |
| 2 | 75 + 75 | 100 (50 + 50) | 25 + 25 | 150→50 | 0 | 0 | 27,714 |
| 3 | 75 + 74 | 99 (50 + 49) | 25 + 25 | 149→50 | 0 | 0 | 38,796 |

(Rows are `plugin_call` + `await_signals`; both kinds are the only ones present.) Compaction keeps the newest `threshold/2` rows and deletes
the rest, and the run's wait stayed live. `event_count` read **0** at every one of the 118 samples over 20 minutes, in every cycle: a run
the worker **holds** between checks writes `event_count` when it parks or finishes, not per check, so this arm's quota clock was not
observable. `compaction_state` grew about 11 KB per cycle.

**Publish probe (n = 1 pair):** both runs were published to after the third cycle. The matched uncompacted run (0 `P` rows) and the compacted
main run both ended `done` with the nonce in their result, 1.13 s and 1.19 s after the publish. Both HTTP replies were
`{"status":"published"}`; the nonce in the result, not `matched`, is the delivery evidence.

### C: the shipped 300 s cap, threshold 10, 3 of 3 cycles reconciled

| cycle | rows before (call + await) | deleted | rows after | log `events→kept` | `event_count` | `state_size` |
|---|---|---|---|---|---|---|
| 1 | 6 + 6 | 7 | 2 + 3 | 12→5 | 12 | 886 |
| 2 | 5 + 6 | 6 | 2 + 3 | 11→5 | 18 | 1,560 |
| 3 | 5 + 6 | 6 | 2 + 3 | 11→5 | 24 | 2,235 |

`event_count` rose 12 → 18 → 24 across the cycles; **compaction wrote no `event_count` and did not reduce it.** Least squares over 207 samples
gave **23.8 events/h**, so DERIVED: 50,000 events at `(50000 − 24) / 23.8` ≈ 2,100 h, about 87 days. The wait's replay is bounded; the
quota clock is not touched.

### Q: the event cap, a parked run (cap 60, 12 s re-check, 15 min timeout), followed for 22 min

The run reached 62 recorded events, logged `auto-ContinueAsNew triggered` (event_count 60, max 60), finished `done`, and a successor started
with `continued_from` set and `event_count` 0. This happened three times, at 364 s, 718 s and 1,081 s. The fourth run in the chain was still
waiting at 1,320 s, though the wait's `timeout_ms` is 900,000: **each event-cap continue-as-new gives the successor the original input, so the wait's
window restarts.** A `WaitForEvent` whose timeout exceeds its time to the cap never times out. This is the arm's finding (exit 1).

A first Q attempt on the 6 s build with cap 150 (`raw.jsonl`, arm `Q-held`) never reached the cap: the run was held, `event_count` stayed 0
across 248 steps, and the lease was `failed` by 983 s, consistent with its 15 min timeout (the error text was not read). That is why the arm was redone on a build that parks.

## Which checks are independent

| check | independent of the worker's log? |
|---|---|
| `deleted == compacted` | yes: audit rows against the worker's load-time index |
| live set ≥ `kept` (`intervening ≥ 0`) | yes |
| boundary step contiguous, no gap or overlap | yes |
| audit cycles and log lines pair one to one | yes |
| `events == compacted + kept` | no, an identity of the log line; not checked |

`--self-test` has cases a–h (good cycles, a missing delete row, an unclassified delete, a log line with no cycle, the slope, and both log
formats). Mutation: deleting the `deleted == compacted` check turns case b red (it reports no `UNMEASURED` reason); restored and green after.
Making the classifier accept a `D`-only transaction crashes the analysis with an `IndexError` rather than failing a case cleanly, so that
mutation shows the classifier is load-bearing but not that case c asserts on its own text.

## Deviations

- (a) L and Q use uncommitted worker builds with a lower re-check cap, to reproduce the load the task names. `engine/` is unchanged in the commit.
- (b) C lowers `--compaction-threshold` to 10 (at 100 the first cycle needs about 3.7 h at 24 events/h).
- (c) Q lowers `--max-quota-events` to 60, and uses a 12 s cap so the run parks.
- (d) The scratch database carries harness-only audit triggers (extra write cost there, not in the engine).
- (e) The matched run's `max_history_length` was set with an `UPDATE`: the first attempt passed it in the deploy request and the column stayed 0
  (`select max_history_length from workflow_defs` → 0), and that run was compacted at 198 events. Not investigated; n = 1.
- (f) event-triggers `await_event` rather than a webhook source; one run per arm, one machine, PostgreSQL 17 only.

## Not done

MySQL and SQL Server; a 50,000-event run; the default threshold at the 300 s cadence; a real webhook source; repeat runs; claim, scheduling
or processing latency beyond the 1.1 s publish-to-terminal reading; the quota clock of a held run; an injected-defect control on the audit's
compaction trigger; any engine change.
