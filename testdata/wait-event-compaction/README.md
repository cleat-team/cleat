# cleat#3806: what compaction does to a long `WaitForEvent`

Measured 2026-12-14 on one machine (macOS arm64 host, PostgreSQL 17 in Docker, worker built from `develop` `6bb0c9b5`), one run per arm.
Every number below is **MEASURED** unless it says DERIVED or READ. `raw.jsonl` holds every sample, the per-cycle records and the publish
probe (the audit's per-row `I`/`D` records are dropped from it; the `P` boundary rows stay, with the count dropped).

## Finite recheck cadence comparison

The candidate retains the seven backoff slices through one 300-second wait. It then parks on the same signals for the rest of its budget
and makes one last claim at expiry. A fresh quiet wait records eight claim/await pairs through the park. A signal can still prompt a claim at
any time. After the ramp, a lost signal that the event-triggers reconciler cannot repair can delay a claim until expiry. A generic claim
plugin without delivery repair has the same tradeoff. A cooperative cancel (`preemptive` false; `RequestCancellation` only sets the flag
and the guest reads it via `PollCancellation` on its next fresh call) is likewise observed at the wait's expiry instead of within 300 s;
pre-emptive cancel and guests that never poll are unaffected.

### Reproduce the matched run

Use the same host and guest for both workers. The 25-minute window starts with the wait and includes the nominal 678-second ramp. The
ordered await durations identify each build when the first post-ramp await appears, before the late samples beginning at +720 s.
Both workers use the two-hour guest timeout, compaction threshold 10, the default five-minute compaction interval, and 10-second sampling.
They each require an audited compaction cycle, account for every delete and compaction log line in the window, and publish only after
verifying a ready lease with at least 30 seconds until its scheduled wake.

```sh
B=$(mktemp -d "${TMPDIR:-/tmp}/wec3806.XXXXXX")
base=4c33d471c9817371251126a895761857156cf902
export CLEW_SESSION="${CLEW_SESSION:-manual-$$}"
git worktree add --detach "$B/baseline-src" "$base"
mkdir -p "$B/baseline" "$B/candidate"
(cd "$B/baseline-src" && make wasmtime-archive && go build -o "$B/baseline/" ./cmd/cleat ./cmd/cleat-worker)
make wasmtime-archive
go build -o "$B/candidate/" ./cmd/cleat ./cmd/cleat-worker
runner=testdata/wait-event-compaction/run.py
python3 "$runner" --arm C --compare baseline --revision "$base" --bin "$B/baseline" --out "$B/baseline.jsonl" &
baseline_pid=$!
python3 "$runner" --arm C --compare candidate --revision "$(git rev-parse HEAD)" --bin "$B/candidate" --out "$B/candidate.jsonl"
candidate_rc=$?
wait "$baseline_pid"
baseline_rc=$?
test "$candidate_rc" -eq 0 && test "$baseline_rc" -eq 0
```

### Matched PostgreSQL results

Measured December 17, 2026 on one macOS arm64 host with PostgreSQL 17.11 in Docker (image digest
`sha256:b8faeff7712663c2773a190181e1246e37e364b887611c04658c28b44e2408fe`). The baseline was built from `4c33d471c981`.
The candidate used that base plus the cadence change (Git blob `e9400a51129898c73121e08450ec72de361ce916` for `engine/wait_for_event.go`).
Both used the identical guest WASM. The JSONL start records carry the guest and worker SHA-256 hashes.
[Baseline trace](paired-baseline.jsonl), [candidate trace](paired-candidate.jsonl).

Each cell uses the first sample at or after the requested time. Live rows are the sum of the claim and await rows.
Checkpoint bytes are the PostgreSQL JSON text length of `compaction_state`.

| Requested time | Baseline sample / count / live rows / checkpoint bytes | Candidate sample / count / live rows / checkpoint bytes |
|---|---|---|
| +720 s | 724.8 s / 16 / 9 / 1,001 | 724.3 s / 16 / 9 / 1,001 |
| +1,000 s | 1,009.2 s / 18 / 11 / 1,001 | 1,008.6 s / 16 / 9 / 1,001 |
| +1,300 s | 1,304.2 s / 20 / 7 / 1,735 | 1,303.3 s / 16 / 9 / 1,001 |
| +1,500 s | 1,507.0 s / 20 / 7 / 1,735 | 1,505.8 s / 16 / 9 / 1,001 |

Both runs were ready with a future persisted wake at all 148 samples per side. The longest sampling gap was 11.5 s on each side.
Both first compactions deleted 7 of 12 rows, leaving 5. The baseline reconciled 2 of 2 cycles, including one after the ramp
that deleted 6 of 11 rows. The candidate reconciled 1 of 1 cycles, with zero after the ramp. The baseline wrote two more
300-second rechecks in the late window. The candidate recorded a single 6,520,538 ms tail. Its preceding claim was recorded
679,462 ms after the lease's creation, so the tail was exactly the remaining 7,200,000 − 679,462 ms. This can be checked before
publish by joining `event_history.workflow_id` to `workflow_leases.id` in the scratch database, reading `timeout_ms` on step 15,
and subtracting the epoch millisecond floors of the lease's `created_at` from the claim's `created_at` on step 14.

Both publishes returned HTTP 200 and the run finished with the published nonce. The baseline had 72.24 s until its scheduled
wake and finished within **1.12 s** of publish. The candidate had 5,694.00 s until its scheduled wake and finished within
**1.15 s**. These are upper bounds from one-second polling on one pair. Failed delivery and recovery latency were outside the probe.

## Historical re-run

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
the rest, and the run's wait stayed live. `compaction_state` grew about 11 KB per cycle.

**`event_count` in the database, before and after each of the six cycles (L and C; MEASURED).** The sample before and the sample at which
`compaction_step` first changed, 10.3 s (L) and 10.5 s (C) apart at most, so each cycle happened somewhere in that gap:

| arm, cycle | sample before → after (UTC) | `event_count` before → after | live rows before → after |
|---|---|---|---|
| L 1 | 11:21:01 → 11:21:11 | 0 → 0 | 196 → 52 |
| L 2 | 11:26:06 → 11:26:16 | 0 → 0 | 148 → 52 |
| L 3 | 11:31:00 → 11:31:10 | 0 → 0 | 146 → 51 |
| C 1 | 11:05:40 → 11:05:50 | 12 → 12 | 12 → 5 |
| C 2 | 11:20:33 → 11:20:43 | 18 → 18 | 11 → 5 |
| C 3 | 11:35:38 → 11:35:48 | 24 → 24 | 11 → 5 |

(Rows are `plugin_call` + `await_signals` from the samples; the audit's pre-delete counts in the cycle tables above are the exact ones.) The
database `event_count` is unchanged across every compaction, and **compaction does not write it** (READ: `engine/db.go:1221-1244` runs one
`DELETE FROM event_history` and one `UPDATE workflow_payloads`, and touches `workflow_instances` nowhere).

### The quota clock of a held run (L's 6 s load): observed, then DERIVED

**MEASURED.** The database `event_count` read **0** at all 118 L samples (20 min, ~500 rows written), and the first Q attempt (`Q-held`, 6 s
build, `--max-quota-events 150`) never continued-as-new either: it ended `failed` between 892.6 s (`running`) and 902.7 s (`failed`) with `compaction_step` 148 → 248 and 25 live `await_signals` rows,
consistent with its 900 s timeout (the error text was not read, and the last sample is at 1,003.6 s). **That arm does not show the cap was
bypassed or reached:** it measures nothing about the cap.

**READ, and this reverses the second draft of this README, which was wrong.** Two counters exist, and a held `WaitForEvent` advances neither:

- `waitForEventLoop` claims through `s.PluginCall` (`engine/wait_for_event.go:194`), which runs `pluginCallStep`, whose Fresh is `freshPluginCall`
  (`engine/plugins.go:512`, `:623-664`). It records and flushes the event, and never reads or increments `execSession.eventCount` or checks the cap.
  `freshCall` is the Fresh of the `call` step (`engine/durablecalls.go:145`), which this guest never makes.
- A timed `await_signals` does not increment it either (`engine/signaller.go:204-212` covers only `timeoutMs <= 0`).
- The only `eventCount++` sites are `engine/durablecalls.go:218` and `:311` (`grep -n 'eventCount++' engine/*.go`).
- The database `event_count` is written by the batch append (`engine/store_event_write.go:84`); the per-step flush reads it for its quota check
  (`engine/flush.go:639`) and does not write it. L's reading of 0 at all 118 samples is that.

So **while a run stays held, a `WaitForEvent` is not bounded by the event quota at all**: the 50,000 cap is never reached by held re-checks,
at any count, and there is no horizon to give (the 84 h figure of the second draft is withdrawn). It is bounded only in live rows, by
compaction. The ~597 checks/h L measured (199 checks in 1,199.6 s, MEASURED) is a row-production rate, not a quota clock.

**Closed by cleat#5108 (2026-12-27), for the two bullets above that say the loop is not counted.** A `WaitForEvent`'s claim, await slice and delivery now increment
`eventCount` and are checked against the cap (`execSession.waitForEventCall`, set by `waitForEventLoop` around its own `PluginCall` and await only), so the 50,000 cap is
reached by held re-checks. This section's measurements (L's 0 at all 118 samples, Q's missing cap) were taken before it and are kept as measured. Rule: `atEventCap`'s doc comment.

**How arm Q rolled over, READ:** a run that **parks** has its events written by the batch append, which sets `event_count`
(`store_event_write.go:84`). At the cap the flush-time quota check refuses the write (`flush.go:640-641`), and that refusal starts the
continue-as-new from inside `recordEvent` (`engine/step_dispatcher.go:136-139`, `triggerEventCapContinueAsNew`). That is why Q needed a build
that parks: only the parked path reaches the cap. The parked extrapolation in C (87 days) is separate and unaffected.

**Publish probe (n = 1 pair):** both runs were published to after the third cycle. The matched uncompacted run (0 `P` rows) and the compacted
main run both ended `done` with the nonce in their result, 1.13 s and 1.19 s after the publish. Both HTTP replies were
`{"status":"published"}`; the nonce in the result, not `matched`, is the delivery evidence. The probe samples the lease once a second from the
publish, so 1.13 s and 1.19 s are **upper bounds at 1 s resolution** (terminal within one sample), not latencies, and the run was **held**.
At the shipped cadence (and at the proposed one) a run **parks**, so its wake also includes a re-claim, which was never measured.

### C: the shipped 300 s cap, threshold 10, 3 of 3 cycles reconciled

| cycle | rows before (call + await) | deleted | rows after | log `events→kept` | `event_count` | `state_size` |
|---|---|---|---|---|---|---|
| 1 | 6 + 6 | 7 | 2 + 3 | 12→5 | 12 | 886 |
| 2 | 5 + 6 | 6 | 2 + 3 | 11→5 | 18 | 1,560 |
| 3 | 5 + 6 | 6 | 2 + 3 | 11→5 | 24 | 2,235 |

`event_count` rose 12 → 18 → 24 across the cycles; **compaction wrote no `event_count` and did not reduce it.** Least squares over the last two thirds of the 207
samples (138 samples; `run.py` `pts[len(pts) // 3:]`, so the first third, where the run was still entering the loop, is excluded) gave **23.8 events/h**, so DERIVED: 50,000 events at `(50000 − 24) / 23.8` ≈ 2,100 h, about 87 days. The live rows are bounded; the
quota clock is not touched. Replay is not shown to be bounded: it reconstructs the full history from the compaction state plus the
retained rows (`engine/compaction.go:884`), and `state_size` grew 886 → 1,560 → 2,235 across the cycles.

### Q: the event cap, a parked run (cap 60, 12 s re-check, 15 min timeout), followed for 22 min

The run reached 62 recorded events, logged `auto-ContinueAsNew triggered` (event_count 60, max 60), finished `done`, and a successor started
with `continued_from` set and `event_count` 0. This happened three times, at 364 s, 718 s and 1,081 s. The fourth run in the chain was still
waiting at 1,320 s, though the wait's `timeout_ms` is 900,000: **each event-cap continue-as-new gives the successor the original input, so the wait's
window restarts.** A `WaitForEvent` whose timeout exceeds its time to the cap never times out. This is the arm's finding (exit 1).

A first Q attempt on the 6 s build with cap 150 (`raw.jsonl`, arm `Q-held`) never reached the cap: the run was held, `event_count` stayed 0
across 248 steps, and the lease went `running` → `failed` between 892.6 s and 902.7 s, consistent with its 15 min timeout (the error text was not read). The arm was redone on a build that parks, because the held run's cap could not be reached inside its timeout.

## Which checks are independent

| check | independent of the worker's log? |
|---|---|
| `deleted == compacted` | yes: audit rows against the worker's load-time index |
| live set ≥ `kept` (`intervening ≥ 0`) | yes |
| boundary step contiguous, no gap or overlap | yes |
| audit cycles and log lines pair one to one | yes; `run.py` now returns UNMEASURED unless **every** cycle pairs, no log line is unmatched and no delete transaction is unclassified (`gate_cycles`) |
| `events == compacted + kept` | no, an identity of the log line; not checked |

`--self-test` has cases a–w (good cycles, a missing delete row, an unclassified delete, a log line with no cycle, the slope, both log
formats, the completeness gate, and arm Q's classifier: a live head before the original deadline is UNMEASURED; after it the finding
requires a new `await_signals` row in a post-deadline sample (`post_deadline_progress`), so a historical await row that does not grow is
UNMEASURED (case t); a terminal head counts as success only if it is `failed` with the engine's own `wait_for_event: no event for … within
…ms` text **and** its `workflow_payloads.completed_at` is after the deadline plus margin, so an early result reported late is UNMEASURED
(case v) and a missing `completed_at` is UNMEASURED (case w), never success because report-time reads ran long; a `done` head is a finding,
cases r and s). Mutation, this round: removing the post-deadline await-progress requirement turns t and n red; using the last sample time
for terminal timing instead of `completed_at` turns v red; making `post_deadline_progress` accept any post-deadline sample turns the
"no rise" case u red; treating a missing `completed_at` as success turns w red; each restored by content and green after. Earlier: making
`gate_cycles` return `None` turns i and j red; removing the before-the-deadline branch of `classify_q` turns l red. `report_q` reads each
head's `workflow_payloads.error_msg` and `completed_at`, and logs `completed_s` and `post_deadline_await` in `q_heads`; the query path is
**not** exercised against a real run: arm Q was not re-run with this harness, nor were L and C, so the committed `raw.jsonl` predates the
`compact_log_lines` and `q_heads` records the harness now writes (its cycle records do carry `deleted_by_kind`, `before` and `after`).
Against the committed Q trace the fixed rule still gives the finding: the live head's `await_signals` count rises from 19 to 22 between
samples at 1,294.1 s and 1,324.5 s, after the 960 s deadline plus margin. Mutation: removing the `done` branch of `classify_q` leaves case r
green, because the next condition (`status != failed`) also returns the finding, so r pins the verdict and not that branch. Mutation:
deleting the `deleted == compacted` check turns case b red (it reports no `UNMEASURED` reason); restored and green after. Making the
classifier accept a `D`-only transaction crashes the analysis with an `IndexError` rather than failing a case cleanly, so that mutation
shows the classifier is load-bearing but not that case c asserts on its own text.

## Original proposal (written before the deadline and cadence fixes)

1. **The finding.** Each event-cap continue-as-new restarts the wait's window (Q, MEASURED, n = 1). A `WaitForEvent` whose timeout exceeds its
   time to the cap never times out. At the shipped cadence a parked run is about 87 days from 50,000 (DERIVED, C). A held run never reaches the cap at all (READ above),
   so its wait is bounded only by its timeout and, in rows, by compaction.
2. **Smallest fix:** carry the remaining deadline across the continue-as-new (the successor's input, in `engine/durablecalls.go`, not
   `engine/wait_for_event.go`). Alternatives: a record kind compaction may drop and the quota does not count; or a larger re-check cap, which
   only rescales (about 4 events/h at 1,800 s).
3. **Wake latency.** A signalled wake is unchanged by any of these (parked-wake latency is UNMEASURED; only a held-run 1 s-resolution bound
   exists). The latency of a **failed delivery** is at most about 45 s plus the re-claim while the event-triggers reconciler runs (a 15 s age threshold plus up to one 30 s
   sweep, `engine/wait_for_event.go:36-53`, cleat#3835; the re-claim of a parked run is UNMEASURED), and up to the re-check cap (300 s shipped, 1,800 s if raised) without it.
4. **Separate gap.** A held `WaitForEvent` advances neither the database `event_count` nor the in-memory counter (READ above), so no
   quota check can see it; it is unbounded by the quota and bounded only in rows, by compaction. Carry this into the follow-up.
   **Closed by cleat#5108 (2026-12-27):** the loop's claims, await slices and deliveries now count in memory (`waitForEventCall`, `freshPluginCall`,
   `awaitSignalsStep.Fresh`, `deliverIfWaiting`), the cap refuses the next claim or slice before the function runs, and replay ending raises the count to the
   history's length (`exitReplay`), so a held run reaches `--max-quota-events` and continues as new. Nothing writes `event_count` per step: the database count
   is still written at the segment-end append. The measurements above describe the code before that change.

## Deviations

- (a) L and Q use uncommitted worker builds with a lower re-check cap, to reproduce the load the task names. `engine/` is unchanged in the commit.
- (b) C lowers `--compaction-threshold` to 10 (at 100 the first cycle needs about 3.7 h at 24 events/h).
- (c) Q lowers `--max-quota-events` to 60, and uses a 12 s cap so the run parks.
- (d) The scratch database carries harness-only audit triggers (extra write cost there, not in the engine).
- (e) The matched run's `max_history_length` was set with an `UPDATE`: the first attempt passed it in the deploy request and the column stayed 0,
  and that run was compacted at 198 events. Probably not a defect (READ): the only `max_history_length` JSON tag in `cmd/cleat-worker` is on
  the response shape `WorkflowDefWire` (`wire_core.go:117`), and nothing in `cmd/` reads it from a request, so the deploy request likely has no
  such field. Not investigated beyond that; no follow-up filed for it.
- (f) event-triggers `await_event` rather than a webhook source; one run per arm, one machine, PostgreSQL 17 only.

## Not done in the original experiment

MySQL and SQL Server; a 50,000-event run; the default threshold at the 300 s cadence; a real webhook source; repeat runs; claim, scheduling
or processing latency beyond the 1.1 s publish-to-terminal reading; an injected-defect control on the audit's
compaction trigger; any engine change; a measured quota clock for a held run (READ only: it has none); a parked-wake latency.
**The follow-up issue is not filed:** this session's token cannot post issues. The coordinating agent is the single filer; the
Proposal section above is the text it should file from.
