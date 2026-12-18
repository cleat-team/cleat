cleat#4193 S2: the Python script guest for the host-call conformance suite

## Why this task exists

Slice S2 of the cross-SDK conformance suite (cleat#4193, `docs/design/cross-sdk-conformance.md` §8 S2 row):
the **Python script guest** (component, brackets, `defer`) and the same K3 cases the Go guest runs, plus
Python's op-table `method`s and `expected_unsupported` read from `python-sdk/cleat_sdk/host_calls.py`.
S1b-2b (PR #5139) merged or landing first; read its `tests/hostcalls/` tree, the runner and the Go guest.

## For this task

Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full (§3.3–3.6, §5.2–5.4, §6.1–6.6, §7.4–7.5,
§8 S2 row), the merged Go guest, op table, runner and `tests/hostcalls/` package, and
`python-sdk/cleat_sdk/host_calls.py` before planning.

- Build the Python script guest under `tests/hostcalls/testdata/guests/python/` (component; brackets,
  `$from`, `defer` op with step-list body, handle and adapter field names per the design; build glue using
  the repo's existing componentize-py path and a 3.12 venv as the design names).
- Python's op table `method`s and its `expected_unsupported` written by reading
  `python-sdk/cleat_sdk/host_calls.py` (the three core-only K3 rows are outside Python's E and need no
  entry); the cases run as the same whole case files, K3 rows stay `required`.
- Done when: the Python leg is green on K3 and `TestD0KnownPositive` passes through the Python guest with
  `CLEAT_REQUIRE_TOOLCHAINS=python`; the bracket probe passes; the language check rejects a Go guest handed
  to the Python leg; the full selected Python leg runs on a fresh invocation (unfiltered for the leg).
- If `durable-poll-update`'s `d0` tuple fails as §3.6 predicts (the guest runs past a refusal it cannot
  see), that is a tier-1 failure, not a ledger entry: follow the S2 row — file the issue and do not merge
  until either the engine change that hands the stop to a component guest lands (its own PR, §9) or
  `ABI.md` records the departure with that issue in this PR's own changes so the tuple is a recorded
  departure under §7.5 (`abi_cite`, exact `departures`, `wit:durable-poll-update` listed pending for Python
  with that issue). If the tuple passes, say the prediction was wrong. A K3 tuple UNMEASURED only because
  a flag has no source has no ledger route: red, no merge.
- No §6.2 fixture is written in S2 (every check was written in S0, S1b-1 or S1b-2); mutations/red-before
  for what S2 adds (guest arm/bracket/defer paths, language check, expected_unsupported rules).
- **Not:** S3–S8 (K1, K2, other SDKs, CI wiring); any engine change; other #4193 slices; the design document;
  #4184.

## Acceptance

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification (Python leg
  fresh invocation, per-dialect DSN rules where DB-backed with skips read and skip-ledger fragments,
  red-before/mutation evidence), Deviations (or none), Not done; changelog per repo policy; trailers
  contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
