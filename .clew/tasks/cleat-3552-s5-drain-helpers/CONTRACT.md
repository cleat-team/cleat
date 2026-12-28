cleat#3552 S5: backendkit drain and back-out helpers

serial-after: cleat-3552-s5e-guarded-schedule-routes-header

Real serial hold: this task edits `cleat/backendkit/`, which no server slice edits, but the helper calls the drained and guarded routes that S5c-2b (`cleat-3552-s5c-2b-drained-suspend-drop-resume`) and S5e (`cleat-3552-s5e-guarded-schedule-routes-header`) deliver; dispatch only after both have merged, with no open PR or in-flight task overlapping the files below. Re-run preflight at dispatch.

## Scope

- `cleat/backendkit` drain and back-out helpers only: `SuspendTenantDrained`, `CancelGuarded`, guarded schedule disable/enable calls, sentinels, `DrainTenant`/`DrainOptions`/`DrainRecord`/`Checkpoint`, `DropTenantDrained`, `BackOutDrain`/`BackOutOptions`/`ResumeReport`, `RestoreSchedules`/`RestoreResult`, rules 1–2, the fence/`ClockOnly`/`AuthorizedWait`/`GateRefusals`/`LegacyPlans` rules, `ErrDrainBlocked`/`ErrDrainUnsupported`/`ErrBackOutUnsupported`/`ErrDrainAbandoned`/`ErrTenantKeyLost`/`DrainKeyLostError`/`ErrIncarnationConflict`, the never-unguarded-call rule.
- The test-only fake worker and fake clock; cases (a)–(o) and (o1)–(o9) with their mutations; the release note.
- State MEASURED vs UNMEASURED per claim.

**Not:** server routes (S5c/S5d/S5e), S5a's existing methods, S5p, S8, any unguarded cancel or schedule call.

## Files

`cleat/backendkit/drain.go`, `cleat/backendkit/drain_record.go`, `cleat/backendkit/backout.go`, `cleat/backendkit/drain_routes.go`, `cleat/backendkit/tenant_lifecycle.go`, `cleat/backendkit/client.go` (only if a method belongs there, name it), the new backendkit tests and the test-only fake worker (`cleat/backendkit/drain_fake_test.go` and siblings), `docs/operations/admin-api.md` or the release-note doc the design names, `changelog.d/5143-s5-drain-helpers.md`. Anything else it needs (a skip-ledger fragment if a test opens a database and can skip), name it in the PR body.

## Tests and safety

The targeted `cleat/backendkit` tests (and per-dialect DSN runs with only that dialect's DSN if any test opens a database: one ephemeral container at a time, `-p 127.0.0.1::…`, removed with `docker rm -f -v` on every exit path); `gofmt -l` on touched files, `go vet ./...`, `go build ./...`; the repo's tree-scanning guards. Mutants where practical, red before and restored. State the containers created and that each is gone. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Refs #3552` and `Refs #5143` on their own lines; `Closes nothing.`; body Summary, Verification (each command with its result line), Deviations (or none), Not done, containers created (or none); every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-3552-s5-drain-helpers`; merge is by the agent; never merge on red.
