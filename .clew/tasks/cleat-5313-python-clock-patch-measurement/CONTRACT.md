cleat#5313: measure a guest-side clock patch for Python (measurement only)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

The measurement note `docs/design/python-clock-patch-measurement.md` (or another new file — name it in the PR), the harness/script the measurement runs (name it in the PR), `changelog.d/5313-python-clock-patch-measurement.md` only if the repo's changelog rules count it. No SDK behaviour change. Anything else it needs, name it in the PR body.

## Tests and safety

Run the measurement harness and the existing determinism/python-sdk tests it does not disturb; the repo's tree-scanning guards; `gofmt -l` on any touched Go; `go vet ./...`, `go build ./...` if touched. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #5313` on its own line; `Refs #1300`, `Refs #1386`; body Summary, Verification (each command with its result line and the numbers), Deviations (or none), Not done; every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-5313-python-clock-patch-measurement`; merge is by the agent; never merge on red.
