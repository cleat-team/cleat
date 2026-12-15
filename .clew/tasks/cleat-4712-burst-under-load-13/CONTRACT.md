# Contract: cleat#4712 (measurement, loaded) — burst harm under load and with several workers

The base is current `develop`. The PR targets `develop`. Twelfth run after the redrafts `cleat-4712-burst-under-load`, `-2`, `-3`, `-4`, `-5`, `-6`, `-7`, `-8`, `-9`, `-10` and `-11`.

## Contract revision (coordinator, 2026-12-15, round 13)

Made after the plan_review impasse on run 8e0d0573 (reviewer 1 PASS with 1 SHOULD_FIX + 3 NITs; reviewer 2 BLOCKER + SHOULD_FIX):

- **Probe signal handling is deferred until Docker child and watchdog are registered.** A signal after the probe forks Docker but before it assigns `PB_CUR` and starts the watchdog lets the trap exit 3 with an empty PID, leaving the Docker child alive without a deadline to complete a create after the unresolved handoff. Defer signal handling until the child and watchdog are registered (as §2.1 does for the runner); keep termination and death verification within the existing phase cap; add a deterministic interrupt case between fork and registration asserting exit 3, the nonce handoff, and death of both child and watchdog.
- **Cleanup reserves the removal allowance within `CEND` from the first iteration.** Slow first-iteration inventories or ownership reads must not consume the `CEND` budget the fallback removal needs; give the reads a cutoff that leaves the removal reserve within `CEND`, cover a first-iteration read that consumes its budget, and make the handoff say explicitly when removal is refused or fails that the container may remain.
- **Test the Go-chain backstop, `chain_joined` and group membership on a stand-in chain.** The backstop is the likely path at D−82 but only the launcher was exercised. Add a stand-in test under `heavy` at S+15: a chain child running `trap '' TERM; sleep 60`; after launcher exits 0 assert `chain_joined` non-zero; run the backstop as a function in the heavy file (not hand-typed at D−82) and assert the group is empty, `chain_stopped` present, the open `$BLOG` span closed, then `chain_joined` zero; known-positive: an empty `chain_members` printer fails the first assertion. During the real chain's first cold build print `ps` rows whose command contains `$MG` and assert none has another PGID; note the Go source read covers `go` itself, not cgo/compiler/test binary, unless checked.

## Contract revision (coordinator, 2026-12-15, round 12)

Made after the plan_review impasse on run e9cc71fd (reviewer 1 PASS with 3 SHOULD_FIX + 6 NITs; reviewer 2 BLOCKER + SHOULD_FIX):

- **C41b's timing assertion must agree with the shared deadline and wait for handler installation.** The runner sends KILL about 300 ms before the drain deadline Y, but C41b requires the KILL trace at least Y+1000 ms — passing would require overrunning the budget. Compare the KILL time to `term_sent` to verify the leader survived TERM, require KILL and the death check within the shared deadline with an explicit trace tolerance, and make the fixture acknowledge the leader installed its TERM ignore handler before injecting the signal (bounded acknowledgment wait, before-registration ordering preserved).
- **C13f allows a final refused inventory iteration.** Require at least one actual failed inventory after the empty pair, permit a final iteration where `cut` refuses with `v_rc=124` (no fake Docker invocation for that refusal), and verify cleanup stays unconfirmed.
- **Watcher sleeps are killable children (no orphan `sleep`).** `sleep_until "$cut" &` backgrounds a shell function; TERM kills the subshell and leaves its `sleep` child running with the runner's fds (including stderr) open, on every bounded step. Make the sleeps direct children the trap can kill, signal the watcher's process group, or `exec sleep` in the background subshell; add an assertion after the runner exits that no `sleep` started during the case survives, with a mutant.
- **Run Go mutants in the background while the runner is being written.** The harness file is final at S+40; a post-cell Go mutant miss cannot be re-run within LIM. Commit the harness at S+40 and start `batch mutcopy` plus G1–G7 in the background at once (nothing is measuring yet), keeping timing-sensitive self-test cases (C11, C12*, C41*) from running during the cold cgo build; post-cell then holds only script mutants (self-test-only fixes allowed after A). If the current order is kept, say why a post-cell Go finding is acceptable and what the PR reports.
- **Probe `postgres:17` created by image ID at S+15 before the cell.** The cell creates by ID and calls `verify_owned`, but the measured facts cover tag-create for postgres and ID-create for the single-platform SQL Server image. Add a by-hand probe at S+15 under the §5.2 ownership rules (ephemeral, never started, no port, own nonce, `rm -f -v`, both nonce inventories empty): `docker create --mount type=volume,dst=/var/lib/postgresql/data,volume-label=... <postgres ID>`, then the exact §2.4 `inspect -f` and `volume inspect -f` templates; compare with the self-test fake.

## Contract revision (coordinator, 2026-12-15, round 11)

Made after the plan_review impasse on run 9c566964 (reviewer 1 PASS with 1 SHOULD_FIX + 4 NITs; reviewer 2 BLOCKER x2 + SHOULD_FIX x2):

- **`docker rm -f -v` only after exact anonymous attachment and ownership are verified while pinned.** A successful container inventory is not enough: on the C13a/C13b paths ownership was not established and the anonymous attachment would still be deleted. Keep the daemon-generated attachment, verify the exact attachment and its ownership while the container is pinned before permitting `-v`; if verification fails, remove the validated container without `-v`, preserve the volume for the unresolved exit-3 handoff, and cover a foreign anonymous attachment and failed volume inventory through the entry point.
- **One termination and drain budget across watcher, wrapper and trap.** Do not spend kill grace twice on a reachable timeout path (leader ignores TERM, watcher waits KG then KILL, wrapper waits again for the group, a signal during drain starts a fresh trap wait). Pass the absolute cutoff into the wrapper and share one termination/drain budget; exercise a TERM-resistant leader with a surviving descendant at the cutoff (not ordinary sleeps that stop on TERM).
- **Create by the recorded image ID, not the mutable tag.** A concurrent pull can retarget the tag between inspection and create; create by the resolved image ID and have C36 retarget the tag after inspection to verify the create argument.
- **No mutation builds or self-test batches during measurement windows.** Cold cgo Go builds and script self-tests compete for CPU/disk with the load generator and database, can move window p99 without crossing the majority host-load gate, and are not random across arms. Run them before or after the cell (draft the note/layout only while it runs); if time cannot allow, run under `nice` and record the wall-clock span of every mutation batch so window rows can be compared against it. Add to Qualifying: no more than half of treatment windows `HostBusy`, and no mutation batch overlapping a measured window; state which option §6 uses.

## Contract revision (coordinator, 2026-12-15, round 10)

Made after the implementation-review impasse on run 8000f6fa (reviewer 1 fail with 1 BLOCKER + 3 SHOULD_FIX; reviewer 2 fail with 4 BLOCKER + 3 SHOULD_FIX):

- **At least one provenance-verified real cell from the shipped harness before merge.** Historical/exploratory rows taken by an earlier revision plus uncommitted edits do not meet the merge criterion. Run the shipped script and harness for at least one real cell (PostgreSQL N=1,000 is about 10 minutes with `make wasmtime-archive`; the note's rerun command), replace or sit beside the exploratory rows with that output, and record command/output in the PR body. Make the analysis keep complete treatment/control pairs per round (drop a round whose control or treatment window is cold), so a cold window or time stop cannot leave unmatched arms. If the time limit does not allow it, leave the work partial/unmerged with the readiness stop; never merge a harness whose verdict no run of it supports.
- **Provenance fails closed around compilation and fingerprints bytes.** A transient edit entering compilation and disappearing before the final read must not yield clean provenance; a failed final status must not match the initial empty status. Build a pinned snapshot with generated inputs accounted for, or make both status reads check exit status (exit 2 UNMEASURED on failure), re-run the `ls-files -v` index-flag refusal after the run, check the runner script's own path, and add a content hash of build inputs (`git diff HEAD -- . ':(exclude)docs'` plus `shasum` over `git ls-files -o --exclude-standard`) beside the status hash. Include the contract's preservation/producer-failure cases, the staged-only/distinct cases, and the Git token scan with S41u.
- **Volume ownership is established before mount or removal.** Volume create can return success for an existing same-name volume; an arrival between absence check and create with the matching label can still be mounted or removed, and an ambiguous create must not authorize removal by name and label alone. Establish freshness and run ownership before either action, preserve exit 3 where ownership cannot be established, and exercise the matching-label collision through the entry point.
- **One absolute deadline reserves readback, kill grace and cleanup.** Setup, measurement, cleanup and diagnostic readback must share one absolute deadline; clamp each phase, reserve readback/kill grace/cleanup against it, and never start a fresh cleanup deadline after setup or give diagnostic readback a new budget when cleanup runs out. Bound the final cleanup sleep.
- **Publish the worker tick/pass intervals used to qualify M.** Write per-window interval rows (start/end offset microseconds for each tick of each worker, or a run-length summary with pass boundaries), make the eligibility flag derivable from published data, and state in the M verdict attribution that SQL Server M is two goroutines on shared pools/factory, not two independent workers.
- **Stateful fake-Docker cases and deadline assertions.** The delayed-create fake must transition from absent to present in the inventories cleanup uses; the stall fake must seed an object, expose a smaller second allowance and exercise a deadline-limited final sleep. Assert elapsed time with a stated tolerance (`exec sleep 30` so no orphan holds the pipe; replace the machine-wide pgrep with a PID the fake wrote).
- **Exclusive output publication.** Publish without a check-then-cp race (exclusive create/rename) and report paths as published only after success.
- **Disk-low check is mandatory and precedes heavy work.** Restore the mandatory marker check (not opt-in via `ULOAD_DISK_MARKER`) ahead of every heavy build/run command, including `make wasmtime-archive` in the documented rerun block, with host configuration that resolves the required marker on this rig.

## Contract revision (coordinator, 2026-12-15, round 9)

Made after the plan_review impasse on run 3c983f0f (reviewer 1 PASS with 1 SHOULD_FIX + 4 NITs; reviewer 2 BLOCKER x2 + SHOULD_FIX):

- **No check-then-write restore in the live checkout.** A hash check followed by `cp` over a live file can overwrite a concurrent editor's save after the check. Run Go mutations and trial fixes in a disposable checkout, or leave the live file in place and stop when rollback is needed; the index/worktree preservation guarantee must hold across the write itself. Add a case showing the live file survives a refusal/rollback.
- **Clean source must not trust assume-unchanged/skip-worktree index flags.** Clean porcelain plus tracked membership can certify a modified tracked Go file whose index flags suppress worktree checks. Refuse source paths with index flags that suppress worktree checks, or compare actual build-input bytes against the pinned tree. Include a disposable case with a modified tracked Go file marked assume-unchanged and verify refusal preserves the file and index.
- **Materialize fail-closed producer lists before comparing.** Do not rely on `comm` over process substitutions whose producer statuses it cannot see; write and check each list in RUNDIR before comparing, with a failure case for the compiled-input enumeration.
- **The `no-git-writes` scan matches `git` anywhere on a line outside the marker line.** After continuation join and dropping quoted strings and comments, match `\bgit\b` as a standalone word anywhere, so `run_bounded ... git ls-files`, `if git diff`, `! git` and `timeout git` are caught. Add a second text-only known-positive S41u (`run_bounded 20 "$END" git ls-files`, line 1) that must be reported, or add a (h)-style case reaching `src_inputs`' `ls-files` and `head_moved`' `diff` with an alternate index that differs.

## Contract revision (coordinator, 2026-12-15, round 7)

Made after the plan_review impasse on run 44bc9b60 (reviewer 1 PASS with 4 NITs; reviewer 2 BLOCKER + SHOULD_FIX):

- **Source-refusal recovery never discards another session's changes.** Plain `git diff` misses staged-only changes, and `git checkout <smoke commit> -- <file>` overwrites both the index and the worktree. Do not run that checkout on a flagged tracked file: either stop with the offending path and leave the index and worktree intact, or build and retry from a separate clean snapshot. Add a staged-only case and a case with distinct staged and unstaged changes, and verify both versions survive the refusal.
- **Disk-low marker before all heavy work.** Check `/Users/Shared/localssd/rcownie/DISK-LOW` absent before G0a's first Wasmtime preparation or build and again before G0b's build batch, as well as before smoke and cell commands.

## Contract revision (coordinator, 2026-12-15, round 4)

Made after the plan_review impasse on run 5d3075ed (reviewer 1 PASS with SHOULD_FIX x3; reviewer 2 BLOCKER x2 + SHOULD_FIX x3):

- **Create settlement.** Only explicitly understood pre-create failures are settled refusals (name the exact daemon error/exit cases in the plan and test each). A generic `Error response from daemon`, server or proxy error is ambiguous, not proof the create made nothing or settled: exit 3 (readiness stop, no PR merge) is preserved even when both inventories are empty. Add a test: a daemon error followed by a delayed create, alongside the existing conflict case.
- **Run-owned fresh volume.** Every row creates its database volume with the run/row label before the container. Before attaching the volume, verify it is fresh and run-owned (its label matches this run/row and it was created by this run). A same-name pre-existing volume or mismatched labels is refused without mounting or removing it. Exercise a pre-existing same-name volume through the full entry point and assert the script neither mounts nor removes it; verify no data of another run can be altered.
- **Cleanup deadline arithmetic.** Clamp every cleanup-loop sleep to `min(2, END − now − 1)`; state the clock resolution (`date +%s` truncation) and set the elapsed tolerance from it (e.g. `+ 2 s`) or use a sub-second clock helper for `allow`. Add a `stall` self-test case where the sleep is the last thing before `END`, not only a stalled `ps`.
- **Reachable `stall` case.** Preconditions run under the cleanup/global `END` limit (the working choice), not `SETUP_LIMIT`. The fake reaches cleanup with about 27 s remaining after a successful setup, pre-seeds one labelled object so there is something to remove and report, and the test asserts the second inventory starts with a smaller allowance and exit 3 prints the unresolved handoff naming that object (`unresolved … containers=<that name>`).
- **G0 sacrifice checkpoints.** Pre-register what leaves G0 before the first line is written: e.g. at T0+50 drop script mutations beyond S1–S3 and the `-race` run; at T0+60 drop the PG smoke and run the MS smoke first; list the fake-docker scenarios beyond the six mapped to a mandatory mutation or a contract finding as the first to cut. Alternatively state a G0 estimate with derivation, or declare G0 unprotected with a "no cell run" readiness stop on overrun.
- **Instrument gate before verdicts.** A failed known-positive control makes both real arms `UNMEASURED` before any verdict row (B and M): no `harm_shown`, no shape support. Test failed KP with otherwise qualifying harm and possible-harm inputs.
- **Merge criterion.** At least one real (non-smoke) measurement cell with both arms and paired controls must be measured before a PR merges; smoke rows do not count. If the time stop drops every real cell, leave the work partial/unmerged and record the time stop (readiness stop), never merge a harness-only results push.

## Contract revision (coordinator, 2026-12-15, round 14)

Made after the plan_review impasse on run e40edfc8 (reviewer 1 PASS with 1 SHOULD_FIX + 4 NITs; reviewer 2 BLOCKER + 1 SHOULD_FIX):

- **Probe launch and cancellation agree on when the command can start and which group is safe to signal.** Sending KILL to the process group before the holder PID allows the holder to run `setpgrp` and fork Docker between the two signals while a reaped holder is treated as proof that any surviving member was KILLed. Fix the ordering/registration so no command can start or survive the handoff, within the existing cutoff. Add a deterministic fixture that pauses the holder before `setpgrp` and releases it between the two signal attempts, verifying exit 3/handoff and that no command starts or survives; the current forkwin fixture starts Docker before delivering TERM.
- **Mutation substitution matches exactly once.** Count matches separately before mutating (or require and validate a global substitution per row); a plain Perl `s/…/…/` returns 1 after the first match even when the pattern matches multiple sites, so it can mutate the wrong site. Exactly one match is required; a pattern matching twice must be UNMEASURED, never applied. Add a two-match stand-in row that returns UNMEASURED without invoking the test or changing the source, plus a known-positive that removes the count check.

## Contract revision (coordinator, 2026-12-15, round 6)

Made after the plan_review impasse on run e60d475c (reviewer 1 PASS with SHOULD_FIX x2 + 4 NITs; reviewer 2 BLOCKER + SHOULD_FIX + NIT):

- **G0 real-Docker probe by the harness rules or omitted.** The G0 probe either runs through the harness's existing create settlement, volume ownership and cleanup paths (bounded creates with kill grace under the shared deadline, removals only from validated successful label inventories) or is omitted and the first real smoke verifies the Docker output formats. An ambiguous create keeps the readiness stop even if inventories are empty; no ad-hoc `create` ID removal or single 0/0 clean count.
- **Pinned clean source for the binary.** Build from a pinned clean source snapshot, or check HEAD and the source inputs (including untracked build inputs) on both sides of compilation with generated prerequisites explicitly accounted for. `dirty` is path-scoped over the inputs that build the binary and script, with untracked files included (the note and rows file are outside it). Self-tests: editing the tracked note leaves `dirty=0`; an untracked `cmd/cleat-worker/x_test.go` makes `dirty=1`.
- **Charged and gated fix step.** The diagnose/fix step's time covers the edit, `go vet`, and Stats and Mechanics green again; §5.3 charges diagnosis plus a stated fix allowance and tests the unsmoked-cell start rule with both. A fix not green by then is the "no cell run" readiness stop, never an unsmoked run on untested code.

## Contract revision (coordinator, 2026-12-15, round 5)

Made after the plan_review impasse on run bc5c8e17 (reviewer 1 PASS with 8 NITs; reviewer 2 BLOCKER + SHOULD_FIX x2):

- **Cleanup targets only validated full IDs.** Partial or timed-out inventory output is kept only for the unresolved diagnostic and is never a removal target. Remove containers only by complete, validated full IDs returned by a successful run-label inventory; remove volumes only after a successful inventory and an ownership check. Add a fake that returns a truncated name matching a foreign object and verify no removal targets it.
- **Known-positive loop consumes rows.** The KP SQL loop scans the aggregate on every iteration (`QueryRowContext(...).Scan(...)`) so the connection is released and the intended workload repeats; unexpected SQL errors are surfaced in the KP diagnostics.
- **Observed interleaving for the M arm.** A multi-worker cell records the actual worker tick/pass intervals; observed interleaving is required before an M verdict counts toward shape support or merge eligibility. A zero-overlap case is covered by a test and does not qualify.

## Scope decision (task owner, 2026-12-15, round 3): simplify the harness so it fits the 240-minute limit

The round-2 plan grew to 1,737 lines (148 KB) — from 834 lines — mostly in a create-settlement / pending-ledger / reaper / multi-OUTDIR protocol. That machinery is cut; the measurement itself (arms, paired windows, statistics, p99 against the control spread) stays. Reuse the merged #5042 harness (`cmd/cleat-worker/tenant_scale_burst_test.go`) and its helpers rather than re-specifying them; the plan should be about a third smaller.

**Cut from scope — not in the plan:** the reaper process, the pending/settled ledger across runs, `check_earlier`, and any continuation into a new OUTDIR after an unresolved create. Instead: one harness process; every `docker create`/`docker volume create` is a bounded subprocess (`timeout`, never killed) whose PIDs the cleanup waits for before its first inventory; cleanup is a bounded loop keyed on the run's container label (list by label, `docker rm -f -v`, verify two consecutive empty inventories after every create subprocess has exited), all under one absolute deadline passed down to reconciliation and recomputed before every call (including its kill grace); diagnostic read-back is budgeted ahead of the cleanup reserve. If removal cannot be verified by the deadline, the run exits non-zero, prints the unresolved label/names, and is a readiness stop (no PR merge); the next run uses its own OUTDIR and label and a leftover is found by its label. Remove `check_earlier` and the empty-ledger trap entirely: a failed precondition before the first create leaves nothing that blocks a retry in the same OUTDIR.

**Statistical scope:** describe each N cell separately; cross-N harm growth may select a bound shape only when the offered QPS and window lengths are comparable, otherwise leave N-dependent bound shapes unsupported. Record a host-wide CPU reading per window (e.g. `parent_cpu_ms` against the window length plus a host reading such as `sysctl vm.loadavg` or `top -l 1 -n 0`, whichever resolves a window), make a high host CPU in a majority of T windows a `client_contended` input or an attribution `host_cpu_shared` that never supports a shape, and word every shape as "on a shared single host, upper bound"; `database` attribution does not exclude host CPU competition.

**MSSQL rig:** use `mssqlHBRigWith(t, rigTenant, false)` as the merged measurement does (`tenant_scale_burst_test.go:178-182`); never drop an existing database on a name collision.

## Files

- New: `cmd/cleat-worker/tenant_scale_burst_under_load_test.go` (or a new harness file named for this measurement), `docs/design/idle-pass-burst-under-load.md` (new) and its rows file if kept, a skip-ledger fragment if the new test can skip in CI.
- **Not**: `docs/design/idle-pass-burst-and-idle-cost-measured.md` and `cmd/cleat-worker/tenant_scale_burst_test.go` (PR #5042 merged them; read them as the starting point but do not edit them here — this measurement is new files only), production dispatch or idle-pass behaviour, `--idle-pass-period` defaults, the scheduler.

## Behaviour

- Nothing in production changes; the harness creates and removes its own ephemeral DB containers (loopback ephemeral ports, `docker rm -f -v` on every exit path, names from `$$` + `date +%s`, never `$RANDOM`) and leaves none behind.
- Statistics: report p99 and the control spread, not only maxima; state the sample size and window for every row. A finding is measured harm outside the control spread, or an explicit statement that none was shown.
- State the database load bounds (qps/memory) and keep them modest; never print a credential.
- At least one real cell with both arms and paired controls must be measured before merge (round 4); the instrument gate applies before any verdict.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create; check `/Users/Shared/localssd/rcownie/DISK-LOW` absent before heavy work.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container; never read, print or copy a credential. Never mount or remove a volume this run did not create.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the statistics against the rows, the control design, the settlement/volume/deadline rules and the instrument/merge gates, and that no production code changed.

## Other

- **`Refs #4712`** on its own line. READY, not a draft.
- The body carries: rows/statistics/control; harness and rerun command; verdict; Deviations (or "none"); Not done.
- **Time:** 240-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: `no-changelog: measurement`.
