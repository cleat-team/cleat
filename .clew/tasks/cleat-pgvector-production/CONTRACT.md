cleat#3890: make pgvector shippable (degrade without extension, per-collection dimensions, HNSW index, batch upsert, worker link, catalogue check)

## Scope

- **#3890:** migration degrades without `CREATE EXTENSION vector` (plugin registers, host functions refuse readably), plugin linked into `cmd/cleat-worker/main.go`, catalogue (`plugins/index.yaml`) and linked set kept in agreement with a divergence test; per-collection dimensions honoured and conflicts refused; HNSW cosine index with the RLS query-time settings question measured/stated; `upsert_batch` (plus Python SDK client if needed; Go client Not done); plugin migration named in the PR (no core migration).
- Tests for each on PostgreSQL with the extension and without it for the degradation path; guards; `changelog.d/`.

**Not:** Go SDK client, #3889/#3891 (done in cleat-plugin-quick-wins; the metadata filter is on the base), RLS redesign, vector support on other dialects, core migrations.

## Files

`plugins/pgvector/plugin.go`, `plugins/pgvector/host_functions.go`, new pgvector plugin migration file (name it in the PR), the pgvector tests, `cmd/cleat-worker/main.go`, `plugins/index.yaml`, `python-sdk/cleat_sdk/plugins.py` only if the batch binding needs it, `docs/how-to/use-plugins.md`, `docs/explanation/plugin-system.md`, `docs/plugin-table-handling.md`, `docs/reference/database-backends.md` only where they state the extension/dimension/index facts, scripts/skip-ledger.d/ and scripts/skip-baseline.txt only if a new skip is unavoidable (add before the first push, name it), `changelog.d/3890-pgvector-production.md`. Anything else it needs, name it in the PR body.

## Tests and safety

One ephemeral PostgreSQL test container at a time (with the extension for the feature tests; without it for the degradation path), `-p 127.0.0.1::…`, removed with `docker rm -f -v` on every exit path; read the skips, add skip-ledger fragments before the first push; run the targeted plugin and worker tests, the repo's tree-scanning guards, `gofmt -l`, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. State the containers created and that each is gone, and every UNMEASURED item. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print/copy credentials; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #3890` on its own line; `Refs #3889`, `Refs #3891`; body Summary, Verification (each command with its result line), Deviations (or none), Not done, containers created (or none); every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-pgvector-production`; merge is by the agent; never merge on red.
