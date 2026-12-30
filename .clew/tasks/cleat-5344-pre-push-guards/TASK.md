scripts/pre-push-guards.sh + make guards: run the repo's existing check-* guards on changed paths before the first push

Read cleat#5344 in full. Its problem: `make lint` and `.githooks/pre-push` do not run the repo's `scripts/check-*` guards (about 69 scripts; CI's Lint job runs about 49 as steps), so an implementer pushes a first diff that is CI-red on a guard. Its proposal: add `scripts/pre-push-guards.sh` (and a `make guards` target) that runs the EXISTING guard scripts, mapped from the changed paths — no new rules, no new schema, no checklist file.

**For this task.** ONE PR to `develop`, READY, `Closes #5344`, branch `feature/cleat-5344-pre-push-guards`.

1. **Time first.** Read the issue's "First step": time the guards before choosing the path mapping. Run each candidate guard on the current tree and record its wall time (a table in the PR body). If running all of them is fast enough to be a pre-push default, run them all; otherwise map from `git diff --name-only origin/develop...HEAD` (plus any uncommitted changes a push would publish; say which diff base you chose and why — the merge base against `origin/develop`) and include the mapping the issue suggests:
   - a touched `*_test.go` containing dialect-gated patterns (`registeredBackends|forEachBackend|DialectPostgres|t.Skip`): `scripts/check-skips.sh --self-test`, `scripts/check-skips.sh`, and the skip-budget check; print the reminder to run per dialect with only that DSN and read the skip names;
   - any `**/*.go`: `scripts/check-dead-exports.sh`, `scripts/check-doc-comment-reattachment.py`;
   - `migrations/**`: `check-migration-versions`, `check-postgres-migration-citations`, and the re-runnable check;
   - `.github/workflows/**`, `go.work`: the workflow tests (`go test ./cmd/cleat -run TestWorkflow`), the concurrency check, the nested-module-in-CI check;
   - `engine/imports.go`, `ABI.md`: the five host-export guards;
   - a new outbound call site: the `./plugin/` trace guard.
   Name each guard script you wire in exactly as it exists under `scripts/` at your head (verify it is invoked by a CI step or `--self-test`). Guards that need a live database or a container are out of a pre-push script — list them as skipped with the reason.
2. **`scripts/pre-push-guards.sh`**: bash, `set -euo pipefail`-style with a clear exit code (0 all pass; non-zero naming the failing guard(s)); a `--list` mode showing the mapping; prints each guard it runs and the reason (which changed path triggered it). Add a `make guards` target in `Makefile` that runs it.
3. **Point CLAUDE.md at it**: the "Rules every PR follows" section (around its list of prose rules) gets a line telling implementers to run `scripts/pre-push-guards.sh` (or `make guards`) before the first push. Do not rewrite the rules themselves.
4. **Tests.** At least: a `--self-test` (or a small test script) proving the mapping: a synthetic changed-path list triggers the expected guard set, and an unknown path triggers none; and a guard that exits non-zero makes the script exit non-zero naming it (a fake guard). If the repo's CI runs script self-tests (Lint runs `scripts/*.sh --self-test`), wire it the same way — find how other scripts' self-tests are invoked (`git grep -n 'self-test' .github/workflows/ci.yml | head`).
5. **Verify** (each command with its result line): `bash -n scripts/pre-push-guards.sh`; `shellcheck` via `make lint-sh`; `bash scripts/pre-push-guards.sh` on a clean tree and on a tree with one edited file (show the guards it runs); the timing table; `bash scripts/lint.sh`; any guard that scans `scripts/` itself. If the pre-push hook itself (`.githooks/pre-push`) is shared machinery and risky to edit, leave it out (see Not).
6. **Not in scope:** a `checks.json`-style diff-triggered prose checklist; editing `.githooks/pre-push` (it is the shared hook directory for every checkout on this machine — mention in the PR body whether wiring it is a follow-up); the clew TASK.md boilerplate (a coordinator change outside this repo — list under Not done); changing any existing guard.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5344` on its own line; body: the timing table, the mapping, the self-test, each command with its result line, Deviations (or none), Not done; every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
