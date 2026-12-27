cleat#5049: residency instrumentation for a real-worker metrics window (no eviction policy)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Scope

- State what today's `cleat_resident_*` series already answer against #5049's five data-window items; add only the missing additive, bounded-cardinality signals (held-wait duration, replay cost, decision distinctness if it can be had without per-run labels); document the exact series/PromQL for collecting the window.
- No eviction policy, no change to admission/refusal behaviour.
- State MEASURED vs UNMEASURED per claim.

**Not:** eviction policy, the real window collection, #4377, the memo's races.

## Files

`engine/resident.go`, `monitoring/prometheus/metrics.go`, the worker wiring that reports residency series (under cmd/cleat-worker — name the files in the PR), `docs/design/residency-eviction-decision.md` and the ops doc it points to, `changelog.d/5049-residency-instrumentation.md`, and the new residency/metrics tests. Anything else it needs, name it in the PR body.

## Tests and safety

The targeted `engine` and `monitoring/prometheus` (and worker) tests; `gofmt -l` on touched files, `go vet ./...`, `go build ./...`; the repo's tree-scanning guards. Mutants where practical, red before and restored. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Refs #5049` and `Refs #4425` on their own lines; body Summary, Verification (each command with its result line), Deviations (or none), Not done; every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-5049-residency-metrics-window-instrumentation`; merge is by the agent; never merge on red.
