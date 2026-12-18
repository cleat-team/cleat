# Contract: cleat#4193 S2 — the Python script guest

serial-after: cleat-4193-s1b-2b-go-guest-k3-2

The base is current `develop` **after S1b-2b (PR #5139) has merged**. The PR targets `develop`. Read
cleat#4193, `docs/design/cross-sdk-conformance.md` in full (§3.3–3.6, §5.2–5.4, §6.1–6.6, §7.4–7.5, §8 S2
row), the merged `tests/hostcalls/` package and `python-sdk/cleat_sdk/host_calls.py` before planning.

## Scope

- Python script guest (component, brackets, `$from`, `defer` with step-list body, handle and adapter field
  names) under `tests/hostcalls/testdata/guests/python/`, with its build glue; Python's op-table `method`s
  and `expected_unsupported` from `python-sdk/cleat_sdk/host_calls.py` (three core-only K3 rows excluded).
- The Python leg green on K3, `TestD0KnownPositive` through the Python guest, bracket probe, language check
  rejecting a Go guest handed to the Python leg; full selected Python leg on a fresh invocation.
- The §3.6 `durable-poll-update` `d0` prediction handled per the S2 row (issue + no merge until the engine
  change or the ABI recorded departure; do not ledger a tier-1 failure). A sourceless-flag UNMEASURED has
  no ledger route.
- S2's own fixtures/mutations/red-before; no §6.2 fixture.
- **Not:** S3–S8, Go/other SDKs, engine changes, other #4193 slices, design doc, #4184.

## Files

`tests/hostcalls/`.

## Tests and safety

- Run the full selected Python leg on a fresh invocation, the guard/runner tests, the repo's tree-scanning
  guards before the first push (skip-baseline/skip-ledger for any tag-gated test or t.Skip, testdata
  fixtures, docs consistency), and `go vet`. Report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not
  create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials;
  check the low-disk marker before heavy work.
- Reviewers read: the Python guest against the design; op table and expected_unsupported from the Python
  SDK source; the language check; no later-slice code or engine change.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations
  (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is
  by the agent.
