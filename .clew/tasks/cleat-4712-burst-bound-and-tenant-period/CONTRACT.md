cleat#4712: bound the no-sleep burst of a pass and add a tenant-count-proportional period

serial-after: cleat-3552-s5c-2a-incarnation-read-side

Real serial hold: this task edits `cmd/cleat-worker/main.go`, the one file in its list that the in-flight S5c-2a (`cleat-3552-s5c-2a-incarnation-read-side`) also edits (its other files do not overlap); dispatch only after cleat-3552-s5c-2a-incarnation-read-side has merged, with no open PR or in-flight task overlapping the files below. Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Scope

- Measure the no-sleep burst at N=1,000 and N=10,000, then add a configurable minimum gap between continued chunks of a pass; measure the proportional-period idea and implement it as an explicit option; keep MySQL and single-chunk behaviour unchanged; defaults unchanged unless the measurement justifies a change.
- Deterministic fake-clock tests and the named mutants; docs in flag help and the worker docs.
- State MEASURED vs UNMEASURED per claim.

**Not:** #3552's second claim round (5a), per-worker start offset, #4684, MySQL behaviour.

## Files

`cmd/cleat-worker/config.go`, `cmd/cleat-worker/setup.go`, `cmd/cleat-worker/main.go`, `cmd/cleat-worker/rotating_claim.go`, `cmd/cleat-worker/dispatch_nudge.go` (only if a comment changes), the new idle-pass/claim tests beside `cmd/cleat-worker/the_idle_backoff_counts_passes_test.go` and `cmd/cleat-worker/an_idle_pass_period_is_configured_test.go`, `docs/design/idle-pass-burst-and-idle-cost-measured.md`, the CLI reference doc if the flag is documented there (name it), `changelog.d/4712-pass-burst-and-period.md`. Anything else it needs, name it in the PR body.

## Tests and safety

The targeted `cmd/cleat-worker` tests, the repo's tree-scanning guards, `gofmt -l` on touched files, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #4712` on its own line; `Refs #3552`; body Summary, Verification (each command with its result line, including the measured numbers), Deviations (or none), Not done; every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-4712-burst-bound-and-tenant-period`; merge is by the agent; never merge on red.
