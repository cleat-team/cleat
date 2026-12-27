# Contract: cleat-5030-worker-name-scoped-routes

No serial hold: touches the worker route handlers, the version handler and the `cleat` CLI, not the SDKs or `internal/schedulecoverage/`. No migration.

## Scope

- #5030, #5031, #5032 as the task text says. One PR.

**Not:** other #4937 follow-ups, SDKs, `cleat.lock` beyond #5030, the dashboard, other route naming.

## Files

- `engine/version_handler.go`, `engine/version_handler_test.go`;
- `cmd/cleat-worker/routes_core.go`, `cmd/cleat-worker/routes_workflows.go`, `cmd/cleat-worker/routes.go`, `cmd/cleat-worker/exposure_routes.go`, `cmd/cleat-worker/openapi.go`, `cmd/cleat-worker/openapi_components.go` only if a route template is added (regenerate if the repo has a generated file), other files in the cleat-worker command that the route change needs (name each in the PR) and their tests;
- `cmd/cleat/worker_commands.go`, `cmd/cleat/build_children.go`, `cmd/cleat/a_cli_target_is_chosen_by_the_documented_precedence_test.go`, other files in the cleat command that the dropped refusal touches (name each), and their tests;
- the route reference doc only if the repo's guard requires a new route to be documented or listed (name it in the PR; `cmd/cleat-worker/openapi.go` is the manifest — regenerate, do not hand-edit a generated file);
- a skip-ledger fragment or any guard baseline/allowlist file only if the repo's tree-scanning guards require one for this change (name it in the PR body);
- one `changelog.d/` fragment.

Anything else it needs, name it in the PR body.

## Tests and safety

Run the targeted `engine`, `cmd/cleat-worker` and `cmd/cleat` tests, the repo's tree-scanning guards, `gofmt -l`, `go vet ./...`, `go build ./...`. If a test needs a database, run it per dialect with only that dialect's DSN using one ephemeral container at a time (`-p 127.0.0.1::…`, removed with `docker rm -f -v` on every exit path), read the skips, and add a skip-ledger fragment before the first push if a new skip is unavoidable. State in the PR body what containers you created and that each is gone. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; never print or log a credential or secret.

## PR

READY; `Closes #5030`, `Closes #5031`, `Closes #5032` on their own lines, `Refs #4937`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5030-worker-name-scoped-routes`; merge by the agent; never merge on red.
