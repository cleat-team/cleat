cleat#3892: the dashboard shows plugin-call steps and reads plugin-call cost, with redaction

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Scope

- Confirm the `plugin_call` shape with a real run/fixture; add plugin fields to the TS `EventRecord`; `plugin_call` label and collapsed input/output/error in the timeline; teach the cost parser the `plugin_call` llm shape and make the cost panel read it; ensure payloads shown go through the same egress redaction as the history API, with a planted-secret test.
- State MEASURED vs UNMEASURED per claim; tests for the timeline, cost and redaction.

**Not:** a new history API shape, llm plugin behaviour, other plugins' dashboards, migrations.

## Files

`web/src/lib/types.ts`, `web/src/components/EventTimeline.svelte`, `web/src/lib/cost.ts`, the cost panel component (name it), their tests and specs, a Go history-API file only if the API does not already redact `plugin_input`/`plugin_output` (name it in the PR), a guard baseline only if a guard requires it (name it), `changelog.d/3892-dashboard-plugin-steps.md` only if the changelog rules count it. Anything else it needs, name it in the PR body.

## Tests and safety

Run the dashboard test command at your base and the Go tests for any API change; `gofmt -l` on touched Go files, `go vet ./...`, `go build ./...`; the repo's tree-scanning guards. Mutants where practical, red before and restored. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential or a real prompt; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #3892` on its own line; `Refs #3584`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-dashboard-plugin-steps`; merge is by the agent; never merge on red.
