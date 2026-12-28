# Contract: cleat-5316-early-refusal-test-gaps (test gaps for two early refusals)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`cmd/cleat-worker/a_schedule_create_route_refuses_bad_fields_test.go` (new; a route test of the schedule create 400s), `cmd/cleat-worker/a_migration_is_a_deploy_step_test.go` only if the schema-behind refusal is not already asserted there (name in the PR what was READ). No production code. No production code. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- Each new test fails before the fix it pins would be removed (the refusal is the code under test; a test that passes with validation deleted is not pinning it) — check by mutation where the code exists to mutate (do not edit production code in the PR; mutate locally, record the red, restore).
- The test asserts the exact status and message quoted, and that nothing was written.
- READ vs MEASURED is honest about which of the two gaps was real.
- A test that waits has a bounded timeout; never sleeps to settle.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes nothing.` on its own line; `Refs #5316`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5316-early-refusal-test-gaps`; merge is by the agent; never merge on red.