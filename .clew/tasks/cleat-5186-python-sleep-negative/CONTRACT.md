# Contract: cleat-5186-python-sleep-negative (Python sleep clamps a negative duration to 0)

serial-after: cleat-5341-python-now-replay

Real serial hold: cleat-5341-python-now-replay (dispatched 10:57Z) edits the python-sdk (`local_host.py`) and adds tests under `python-sdk/tests/`, which this task's tests also live in; dispatch after 5341 merges, or proceed with the overlap declared (different files: 5341 edits `local_host.py`, this edits `host_calls.py`). Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`python-sdk/cleat_sdk/host_calls.py` (the `sleep_ms` clamp only), the python-sdk test file(s) (`python-sdk/tests/test_a_positive_timeout_never_becomes_zero.py` or a new file — name it in the PR), `changelog.d/5186-*.md` only if the repo's changelog rules count it. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- `sleep_ms(-1)` and `sleep(-1)` reach the host as 0; positive values pass unchanged; the clamp is at the one place the SDK hands the duration to the host (not scattered).
- Any other u64 duration import in the file is listed and checked (clamped or not a duration).
- The test reads the value the host is given (as the wait-clamp test does), and the mutant red is shown.
- Python-only change; no Go/WIT change.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5186` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5186-python-sleep-negative`; merge is by the agent; never merge on red.
