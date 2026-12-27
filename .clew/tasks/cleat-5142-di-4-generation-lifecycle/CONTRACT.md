D-I task 4: generation lifecycle and recovery barrier (cleat#5142; Refs #5116, #3552)

## Scope

- Generation lifecycle in the reference controller (task 3's `internal/schedulecoverage/` + `cmd/cleat-coverage-controller/`): operator-authenticated activate (fresh, never-reused incarnation + generation; permit written to `admin.schedule_coverage_state` through the publisher role `cleat_coverage_publisher`; refused while the lineage has any mark) and revoke/leave (close new admission first, fence/retire old generation; an old or revoked generation cannot be redeemed under a new one).
- Recovery barrier: rollback, restore, failover, in-place recovery and controller recovery — fence the old binding, terminate its admitted actions/sessions, require a fresh binding + fresh non-reused generation before reopening; a restored database's old positive permit is unusable; a clone/restore inherits the lineage veto; replay any missing marks from the independent ledger before reopening; unknown ancestry / lost history / unrecoverable ledger / unable to fence => stay inactive; controller recovery starts inactive until re-issued.
- Held permit / admitted action across revocation: drained or aborted under the interlock before incompatible access opens; late old responses cannot drive writes.
- Tests on both dialects with restricted roles: `TestRestoredProofCannotMark`, `TestRevocationFencesInFlightDrain`, plus activation refused for a marked lineage, stale-generation redemption refused, restore replays missing marks, clone inherits the veto, inactive on unknown lineage/empty history/unrecoverable ledger, fresh ids after recovery, controller rollback stays inactive. Per-dialect DSN runs, skips read, skip-ledger fragments before the first push, mutants where practical.
- Docs: "Task 4 as built" in `docs/design/schedule-coverage-guard.md`; one `changelog.d/` fragment.

**Not:** task 5 (runtime coverage predicate, the listing header, mixed-version gate — listings stay unmarked), S5e/S5c/S5d/S5, #5143, the platform-side production managed profile, new migrations (none expected).

## Files

`internal/schedulecoverage/`, `cmd/cleat-coverage-controller/`, `engine/schedule_coverage_*.go` only if the store side needs a helper (name it in the PR), `cmd/cleat-worker/schedule_coverage_*.go` only if a worker-side flag changes (not expected), `docs/design/schedule-coverage-guard.md`, `docs/reference/worker-config.md` only if a flag is added, `scripts/skip-ledger.d/`, `scripts/skip-baseline.txt`, `scripts/entity-contract.tsv`, `scripts/migration-citation-baseline.txt`, `cmd/cleatctl/coretables.go`, one `changelog.d/` fragment. Anything else it needs, name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN (ephemeral `postgres:17-alpine` and SQL Server containers, `-p 127.0.0.1::…`, one at a time, removed with `docker rm -f -v` on every exit path), read the skips, add skip-ledger fragments before the first push, and run the repo's tree-scanning guards. Use the restricted publisher and runtime roles, never a superuser stand-in. State in the PR body what containers you created and that each is gone. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; never print or log a credential or secret.

## PR

READY; `Refs #5142`, `Refs #5116`, `Refs #3552` on their own lines; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5142-di-4-generation-lifecycle`; merge by the agent; never merge on red.
