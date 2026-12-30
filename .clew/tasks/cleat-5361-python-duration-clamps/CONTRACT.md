# Contract: cleat-5361-python-duration-clamps (Python SDK: negative durations on retry intervals, heartbeat interval, promise TTL and schedule delay clamp to 0 instead of trapping at the u64 boundary)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`python-sdk/cleat_sdk/host_calls.py`, `python-sdk/tests/test_a_negative_sleep_completes_at_once.py`, a new test file under `python-sdk/tests/` (name it: `python-sdk/tests/test_negative_durations.py`), one new `changelog.d/` fragment.

**Not**: the WIT (`python-sdk/wit/cleat.wit`), the host/engine side, any other SDK, `sleep_ms`, `_host_timeout_ms`, `python-sdk/componentize-py-requirements.txt` (an open Dependabot PR holds it). Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Every duration-shaped `u64` import the SDK passes is clamped or named as an exception with its reason; the PR lists each of the five with negative and zero behaviour and the host's handling of 0 quoted from the code.
- The tests read what the host is given, with fakes that trap on a negative exactly as componentize-py does; a named mutant makes them red.
- `cd python-sdk && pytest -q` (or the repo's target) with its result line; `bash scripts/lint.sh`; changelog fragment follows `changelog.d/README.md` (`section: fixed`); only the listed files changed.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: each of the five and its behaviour, the tests and mutant, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5361-python-duration-clamps` and nothing else. Merge is by the agent; never merge on red.
