# Contract: cleat#4421 — CI job running component tests under maymorestack

The base is current `develop`. The PR targets `develop`. Read issue cleat#4421 (body and both measurement comments), `.github/workflows/*.yml`, `tiers.yaml`, `.github/required-checks.txt`, `scripts/check-workflow-guards.py`, `scripts/check-required-contexts.py`, and `docs/contributor/` CI docs before planning.

## Scope

- Measure cold `all=` build and test time on a CI-like runner; decide scheduled vs PR job and which tests (`TestAComponentGetsTheWorkflowsInsecureEntropyAtEveryWasiMinor`, a real-callback component test such as `TestPythonWorkflowCanCallTheStdlibFunctionsThatImportLate`), with wasm-tools installed and toolchain requirements set so skips cannot hide the check; record the measurement and decision in the PR body.
- Add the CI job (new `.github/workflows/` file or a job in the right existing workflow) that runs the tests with `-gcflags='all=-d=maymorestack=runtime.mayMoreStackMove'`; follow existing workflow conventions (runner labels, timeouts, install steps) and guard scripts; if it is made a required check it must report on every PR and on `merge_group`, with the required-context lists updated and `scripts/check-required-contexts.py` passing.
- **Not:** product-code or test changes, the C-trampoline idea from the issue, other CI jobs.

## Files

`.github/workflows/` (new workflow or existing ci.yml as decided), `tiers.yaml` and `.github/required-checks.txt` only if the check is made required, `changelog.d/4421-*.md` or a `no-changelog:` line. Nothing else without a recorded deviation; if a guard script itself must change to admit the new job, record it as a deviation and keep the edit to that guard.

## Tests and safety

- Run `scripts/check-workflow-guards.py`, `scripts/check-required-contexts.py` (if contexts touched), `actionlint` and any other tree-scanning guards named in the repo; record the cold `all=` build measurement and how the job fails on a red command (e.g. run the workflow command locally, and show the job's failure on a forced-failing step or state UNMEASURED with reason).
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Reviewers read: the measurement, the job's toolchain steps and the no-skip requirement, the workflow guards, the required-check rules, and the workflow-file push permission (a workflow change needs the owner lane if the agent token is refused).

## Other

- `Closes #4421` on its own line (say if the C-trampoline idea stays open); READY PR; body with summary, measurements, decision, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
