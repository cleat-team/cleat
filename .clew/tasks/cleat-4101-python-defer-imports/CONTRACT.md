# Contract: cleat-4101-python-defer-imports (measure remaining Python defer-segment imports; verify part-3 refusal)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `python-sdk/tests/test_defer_stop.py`
- `python-sdk/tests/test_defer.py`
- `python-sdk/tests/test_defer_phase_method.py`
- `python-sdk/cleat_sdk/host_calls.py`
- `docs/determinism.md`
- **Not**: the typed `durable-defer` signature; the kill path; the C# SDK; changing a stop point unless the measurement shows it is wrong (and then say so in the PR body and ask before changing it). Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Each remaining mode is measured with a real store, control first and defer-segment second, the affected row seeded before reading it; the completed table is in the PR body with MEASURED labels and the commands/result lines.
- Part 3's typed `call-failure` refusal for `resolve_promise`/`reject_promise` is verified on a real store, or the gap is stated.
- Any mode not measurable for a harness reason is named with the exact reason and follow-up.
- Docs corrected only where the measurements show a wrong statement; Python tests pass; per-dialect store run with only that dialect's DSN; guards; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD`.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4101` on its own line; body: the completed table, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4101-python-defer-imports` and nothing else. Merge is by the agent; never merge on red.
