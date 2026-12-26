Worker debug-timing history-load elapsed_ms and chart image tag default (cleat#5172, #3762)

## Scope

- #5172: `CLEAT_DEBUG_TIMING`-gated `elapsed_ms` on the worker's "loaded history events" line in `cmd/cleat-worker/setup.go`, timing the `execStore.LoadEventHistory` call; no behaviour change with the flag off.
- #3762: `image.tag` defaults to the chart's `appVersion` (`values.yaml` `image.tag: ""`, both the Deployment and migrate Job templates use `{{ .Values.image.tag | default .Chart.AppVersion }}`), with a helm-render test in `tests/manifests/` for the default and the explicit-override case; fix any existing test/doc/guard that assumed `latest`.

**Not:** `engine/backend_wasmtime.go` instrumentation, chart `version`/`appVersion` bumps, other chart features, engine behaviour.

## Files

`cmd/cleat-worker/setup.go` and its tests; `charts/cleat/values.yaml`, `charts/cleat/templates/deployment.yaml`, `charts/cleat/templates/migrate-job.yaml` (and another template only if it builds the image reference — name it); `tests/manifests/` (a new `a_chart_*_test.go` and any existing chart test the change requires); `docs/benchmarks/resident-latency-breakdown.md` or `docs/operations/upgrading.md` only if a sentence there becomes false; one `changelog.d/` fragment. Anything else it needs, name it in the PR body.

## Tests and safety

Run the targeted `cmd/cleat-worker` tests and the manifests test package (`tests/manifests`), plus `helm template charts/cleat` if helm is installed (say so in the PR body if it is not). The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; no containers unless a test needs one you created and removed.

## PR

READY; `Closes #5172`, `Closes #3762` on their own lines; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5172-3762-small-fixes`; merge by the agent; never merge on red.
