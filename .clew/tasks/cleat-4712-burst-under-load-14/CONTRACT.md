# Contract: cleat#4712 (measurement, loaded) — round 14 rework of PR #5070

The base is current `develop` plus PR #5070's tree: fetch `origin/feature/cleat-4712-burst-under-load-13`, start your task branch at `FETCH_HEAD` (head `d020a5b2`), and commit your fixes on top. The PR targets `develop` and is fresh (PR #5070 is closed). Read cleat#4712, the round-3 review findings in `task_state/cleat-4712-burst-under-load-13/artifacts/review-impl-round3-*.md`, contract round 10 in `task-text/cleat-4712-burst-under-load-13/CONTRACT.md`, and the note/runner before planning.

## Scope

- Marker check: `docs/design/idle-pass-burst-under-load.md:111` and the `.sh:5` header use the script's resolved default marker path (or `${ULOAD_DISK_MARKER:?...}`), so the check refuses when unset/marker present; show both cases.
- One real cell from the shipped runner with verified provenance (`docs/design/idle-pass-burst-under-load.sh pg <outdir> ULOAD_N=1000 ULOAD_ROUNDS=6`) on a quiet host; append provenance/rows; state the earlier rows' runner revision (`4dbebd7a` / blob `3acc274c`) and what changed in the runner afterwards, or replace the rows with the qualifying cell.
- Round-3 SHOULD_FIXes: (1) group termination covering descendants within the shared budget + the fork-before-registration and TERM-resistant descendant fixtures; (2) `possible_harm` wording and PostgreSQL N=10,000 verdict/host-attribution correction in the note; (3) mutation record for the changed guards (fallback-restore and pspfail-vs-old-loop mutants; state unguarded ones; fix PR body count and M16 row; transcript commands; re-wrap long line).
- **Not:** changing the verdict or implementing a bound unless the new cell changes the verdict; any file outside the list.

## Files

`docs/design/idle-pass-burst-under-load.sh`, `docs/design/idle-pass-burst-under-load-selftest.sh`, `docs/design/idle-pass-burst-under-load.md`, `docs/design/idle-pass-burst-under-load.rows.txt`, `docs/design/idle-pass-burst-under-load.selftest-transcript.txt`, `cmd/cleat-worker/tenant_scale_burst_under_load_test.go`, `cmd/cleat-worker/tenant_scale_burst_under_load_stats_test.go`. Nothing else without a recorded deviation.

## Tests and safety

- Run the runner self-test and the mutants named above; record red-before and restored green. The real cell must pass the runner's host-load/instrument gates; if the host cannot be quiet, record the readiness stop rather than publish an unqualified cell.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral containers removed on exit; never print/copy credentials; check the shared low-disk marker before heavy work.
- Run the repo's tree-scanning guards (testdata fixtures, t.Skip/skip-ledger, docs consistency) before the first push. Report unrun checks UNMEASURED with reason.
- Reviewers read: the branch diff is only the fixes on top of PR #5070's tree; the review findings addressed; provenance matches the shipped runner; no verdict change without the cell.

## Other

- `Refs #4712` on its own line; `Closes nothing.`; `no-changelog: measurement`; READY PR; body with summary, verification, Deviations (runner revision and changes), Not done; commits end with trailers contiguous and last; merge is by the agent.
