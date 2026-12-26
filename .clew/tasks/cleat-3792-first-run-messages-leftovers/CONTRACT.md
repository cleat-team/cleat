First-run message leftovers: W003 sentence in the quick-start, redeploy-replaced wording (cleat#3792)

## Scope

- Item 4: add the expected-W003 sentence to `docs/tutorials/quick-start.md` where the scaffold build warning first appears (W003 stays visible; how to silence it); check doc-consistency guards.
- Item 8: the CLI says when a redeploy REPLACED the existing definition's bytes under the same name/version (direct path via `deployResult.Outcome`; HTTP path only where the server response tells the client — otherwise name it Not done); DB-backed PostgreSQL test plus a mutant for the wording.
- Item 7 (auto-generated API-key banner) is an owner question — do NOT change; list under Not done.

**Not:** items 1, 2, 3, 5, 6, 9 (done in #3801), item 7, the W003 warning wording, other deploy messages.

## Files

`docs/tutorials/quick-start.md`, `cmd/cleat/deploy_target.go`, `cmd/cleat/deploy_target_http.go`, `cmd/cleat/deploy_target_direct_test.go`, `cmd/cleat/deploy_target_http_test.go`, `cmd/cleat/deploy_target_test.go`, `engine/workflow_def_replacement.go` and its tests only if the outcome needs an accessor, one new DB-backed test file `cmd/cleat/deploy_replaced_outcome_integration_test.go` if needed, one `changelog.d/` fragment if the repo's policy asks for one on a CLI message change. No skip-ledger line is expected; if a new skip needs one, name the exact fragment file in the PR body. Anything else it needs, name it in the PR body.

## Tests and safety

Run PostgreSQL alone for the DB-backed test (one ephemeral container named with the worktree, removed with `docker rm -f -v` on every exit path), read the skips, run the doc-consistency guard and the repo's tree-scanning guards. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. The shared machine rules apply: never run `go clean -cache`/`-modcache` or prune; kill only a PID you started; never print or copy credentials; never delete files the task did not create.

## PR

READY; `Closes #3792` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-3792-first-run-messages-leftovers`; merge by the agent; never merge on red.
