# Contract: cleat#4361 — vet PY014 follow-ups

The base is current `develop`. The PR targets `develop`. Read issue cleat#4361 and `python-sdk/cleat_sdk/vet.py` (and its tests), `examples/python-langchain/research_agent.py`, `python-sdk/README.md` (the "present without a top-level import" list) before planning.

## Scope

- Item 1: confirm `if not TYPE_CHECKING:` handling; add the test that kills the "not TYPE_CHECKING not recognised" mutant (import in its `else` must not count); show the mutant goes red.
- Item 2: make PY014 accurate/quiet for always-present modules — choose and implement one of: exempt the measured builtin set with a staleness test, or move shipped examples' in-function imports to top level (or both if small). A shipped example must not print PY014. Record the decision and reason.
- Tests for both, red-before recorded. **Not:** changing PY014/PY015 scope elsewhere; Go vet; wide prompt/doc rewrites beyond what the item needs.

## Files

`python-sdk/cleat_sdk/vet.py` + its tests, `examples/python-langchain/research_agent.py` (if chosen), `python-sdk/README.md` if the exemption list changes, `changelog.d/4361-*.md`.

## Tests and safety

- No `$RANDOM`; deterministic fixtures; no live network/DB. If any test skips, add the `scripts/skip-ledger.d/` fragment and follow the per-dialect rule (none expected).
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.

## Other

- `Refs #4361` on its own line; READY PR; body with summary, verification (red-before), Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
