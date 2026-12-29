# Contract: cleat-5341-python-now-replay (Python LocalHostCalls replays its recorded local calls)

No serial-after: Python-only files (`python-sdk/cleat_sdk/local_host.py` and its tests); no in-flight cleat task (cleat-3552-s5-6-back-out-drain, PR #5357) names them. Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`python-sdk/cleat_sdk/local_host.py`, the python-sdk test file(s) for record/replay (`python-sdk/tests/test_host_calls.py` or a new file — name it in the PR), `python-sdk/tests/` helpers only if the round-trip test needs one (name it), `changelog.d/5341-*.md` only if the repo's changelog rules count it. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- Every `_record(` site in `local_host.py` is either replay-consumed or deliberately not recorded — the PR lists them all; no other recorded call (random, current_workflow_id, current_run_id, version, min_version) keeps the mismatch.
- Record-mode behaviour unchanged; the recorded method names in the event log unchanged (existing logs stay readable).
- The round-trip test fails before (the issue's `expected 'sleep_ms', got 'now'`) and passes after; mutant per replay branch red.
- Python-only change; no Go/WIT change.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5341` on its own line; `Refs #5313`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5341-python-now-replay`; merge is by the agent; never merge on red.
