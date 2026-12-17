cleat#4421 CI: run a component test under maymorestack so a pointer-typed callback id is caught deterministically

## Why this task exists

cleat#4421: cleat#4417 saw `fatal error: invalid pointer found on stack` in 2 of 105 readable Tier 1 Gate logs for the last 150 runs. `go test -count=1 -gcflags='all=-d=maymorestack=runtime.mayMoreStackMove' ./engine/ -run '^TestAComponentGetsTheWorkflowsInsecureEntropyAtEveryWasiMinor$'` reproduces it on the unfixed develop (measured darwin-arm64 7a66799b and linux/amd64 in the issue comments, aborts in registerWasiDeterminismImports on 0x1) and passes on the fix (#4420, ea2c6876); a real Python component test (`TestPythonWorkflowCanCallTheStdlibFunctionsThatImportLate`, requires wasm-tools 1.261.0 and `CLEAT_REQUIRE_TOOLCHAINS=python` or it skips) also passed under it on amd64. The issue asks for this to run in CI and lists what to decide: a scheduled job or a PR job, which tests, and what a cold `all=` build costs, which nobody has timed. A check made required must report on every PR and on `merge_group`.

## For this task

Read cleat#4421 and both its measurement comments, the workflow files under `.github/workflows/`, `tiers.yaml`, and the repo's workflow guards before planning. Then:
- Measure the cold `all=` build cost and the two tests' run time on a CI-like runner (state machine, Go version, command, wall time; exact commands in the PR body).
- Decide and record in the PR body (with the measurement as the reason) whether this is a **scheduled** job or a **PR** job, and which tests run under the flag: at least `TestAComponentGetsTheWorkflowsInsecureEntropyAtEveryWasiMinor` and a real-callback component test (e.g. `TestPythonWorkflowCanCallTheStdlibFunctionsThatImportLate`), with toolchains required so a missing wasm-tools cannot silently skip (`CLEAT_REQUIRE_TOOLCHAINS`).
- Add the job to CI (a new workflow file, or a job in the right existing workflow) following the repo's conventions: runner labels, job and step names, timeout, toolchain install, the `-gcflags='all=-d=maymorestack=runtime.mayMoreStackMove'` run, merging required checks must report on every PR and `merge_group` if made required. If a required-context list (`tiers.yaml`, `.github/required-checks.txt`) is touched, run `scripts/check-required-contexts.py`; run `scripts/check-workflow-guards.py` and the other tree-scanning guards.
- Do not change product code or the tests under test; a CI job that runs the command and fails on a real pointer fault is the deliverable. The issue's "also open, same family" C-trampoline idea is not this task.

## Acceptance
- `Closes #4421` (say in the body if the same-family trampoline idea stays open); READY PR; body with summary, the measured timings and commands, the decision and why, verification that the new job reports/runs as configured (and that it fails when the command fails), Deviations (or none), Not done; changelog per repo policy (or `no-changelog:`); trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
