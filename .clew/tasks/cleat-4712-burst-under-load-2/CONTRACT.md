# Contract: cleat#4712 (measurement, loaded) — burst harm under load and with several workers

The base is current `develop`. The PR targets `develop`.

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
