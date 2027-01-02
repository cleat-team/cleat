cleat#3817: run the !cgo cleat-worker tests in CI — a step that runs them with CGO_ENABLED=0 and asserts both names reached PASS

Read cleat#3817 (`cmd/cleat-worker/verify_backend_nocgo_test.go` is `//go:build !cgo`, and no CI job runs `go test` with CGO off, so `TestVerifyBackendFailsWithoutCGO` and `TestAWorkerWithoutWasmtimeRefusesAndSaysWhatToDo` run nowhere; the second is the only test of the refusal a user sees after `go install` with no C compiler; the issue's measured commands and its suggested fix), `cmd/cleat-worker/verify_backend_nocgo_test.go`, and `.github/workflows/ci.yml` — the job that runs the Go command tests (the issue calls it `Test Go (commands)`; name the job and step at your head) and the repo's workflow guards (`scripts/check-workflow-guards.py`, `check-workflow-job-timeouts.py`, `check-workflow-concurrency.sh`, `check-workflow-pr-triggers.sh`, `check-workflow-invoked-executables.py`, and how `scripts/pre-push-guards.sh` invokes them).

**For this task.** ONE PR to `develop`, READY, `Closes #3817`, branch `feature/cleat-3817-nocgo-worker-tests-ci`:

1. **Add the step** to the Go-commands test job in `.github/workflows/ci.yml`: `CGO_ENABLED=0 go test ./cmd/cleat-worker/ -run '^(TestVerifyBackendFailsWithoutCGO|TestAWorkerWithoutWasmtimeRefusesAndSaysWhatToDo)$' -v`, and **assert both names reached `--- PASS`** — not trusting `ok`, because a `-run` that matches nothing prints `ok … [no tests to run]` and exits 0. Use the repo's convention for such assertions (an inline `grep -c '^--- PASS'` check or a small script — say which and why).
2. **Prove it**: run the exact step command locally with `CGO_ENABLED=0` and show both `--- PASS` lines; then show the assertion fails when the `-run` names match nothing (a mutant: a wrong `-run` → the step is red, restored) — that is the property the step is for.
3. **Verify** (each command with its result line): the step command and its assertion; the repo's workflow guards that inspect `.github/workflows/` (each with its result line); `make lint` (parts triggered); `scripts/pre-push-guards.sh` for the changed paths; `python3 scripts/check-changelog-fragments.py` (CI-only: a fragment only if the guard requires one — say).
4. **Not in scope:** the refusal message or `refuseWithoutWasmtimeBackend`, the `!cgo` tests themselves (they pass today), other CI jobs, `ecosystem-ci.yml`, adding a new job.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #3817` on its own line; body: the step added and why the assertion does not trust `ok`, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), the mutant, Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
