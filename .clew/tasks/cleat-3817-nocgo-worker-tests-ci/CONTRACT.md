# Contract: cleat-3817-nocgo-worker-tests-ci (run the !cgo cleat-worker tests in CI and assert both reached PASS)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `.github/workflows/ci.yml` (the Go-commands test job: one step running `CGO_ENABLED=0 go test ./cmd/cleat-worker/ -run '^(TestVerifyBackendFailsWithoutCGO|TestAWorkerWithoutWasmtimeRefusesAndSaysWhatToDo)$' -v` and asserting both names reached `--- PASS`)
- a script under scripts/ only if the assertion lives in one (name it)
- `cmd/cleat-worker/verify_backend_nocgo_test.go` only if the tests need a change (they pass today — say if changed)
- `scripts/skip-ledger.d/3817-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/3817-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: the refusal message or `refuseWithoutWasmtimeBackend`, other CI jobs, `ecosystem-ci.yml`, a new job, other tests.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- The step runs with `CGO_ENABLED=0` and fails unless both `TestVerifyBackendFailsWithoutCGO` and `TestAWorkerWithoutWasmtimeRefusesAndSaysWhatToDo` print `--- PASS` (an `ok` from `[no tests to run]` must not pass the step); the mutant (a `-run` that matches nothing) is red, restored.
- The workflow guards that inspect `.github/workflows/` pass with the change (named, with result lines).
- Evidence: the step command's output, the mutant, the guards, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #3817` on its own line; body: the step added and why the assertion does not trust `ok`, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-3817-nocgo-worker-tests-ci` and nothing else. Merge is by the agent; never merge on red.
