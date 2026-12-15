# Contract: cleat#4712 (measurement, loaded) — burst harm under load and with several workers

The base is current `develop`. The PR targets `develop`. Third run after the redrafts `cleat-4712-burst-under-load` and `-2`.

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

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` absent before heavy work.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container; never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the statistics against the rows, the control design, and that no production code changed.

## Other

- **`Refs #4712`** on its own line. READY, not a draft.
- The body carries: rows/statistics/control; harness and rerun command; verdict; Deviations (or "none"); Not done.
- **Time:** 240-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: `no-changelog: measurement`.
