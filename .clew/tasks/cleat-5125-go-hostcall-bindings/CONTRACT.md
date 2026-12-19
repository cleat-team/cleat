# Contract: cleat#5125 — resolve Go's six expected_unsupported host-call identities

serial-after: cleat-4193-s2-python-script-guest
Read cleat#5125, `docs/design/cross-sdk-conformance.md` in full (§3.4, §5.2–5.4, §6.6, §8 S1b-1/S1b-2/S8
rows), `tests/hostcalls/` (inventory, calls, cases, guest, op table, runner and guard), `wasm/hostfunctions_completeness_test.go`,
`cleat/runtime_workflow.go`, `scripts/sdk-host-call-coverage.py` and the merged #5139 tree before planning.

## Scope

- Decide each of the six Go `expected_unsupported` identities (`core:cleat_uuid`, `core:cleat_json_parse`,
  `core:cleat_json_stringify`, `core:cleat_interrupt_requested`, `core:cleat_fetch`, `core:cleat_defer_phase`):
  a real Go binding/arm path whose conformance tuples pass, or a recorded permanent departure the design
  allows (naming any owner decision or design-rule change it needs; never widen a guard silently).
- Where a binding is added: guest arm calls the adapter field name on `h`, op table `method` agrees, the
  `scripts/sdk-host-call-coverage.py` surface check passes, the inventory entry and `expected_unsupported`
  agree (same issue for `pending:`; a stale entry fails the leg), and the Go leg passes.
- Tests per §6.2/§8 for each resolution; mutations red then restored for the guards that change (removing a
  binding keeps an unexpected unsupported; a stale expected entry fails).
- **Not:** S2–S8, any other #4193 slice, other SDKs, #4184, #915, the suite's design rules rewritten to fit.

## Files

`tests/hostcalls/`, `cleat/`, `wasm/`, `scripts/sdk-host-call-coverage.py`, `docs/design/cross-sdk-conformance.md`.

## Tests and safety

- Run the full selected Go leg (`CLEAT_HOSTCALLS_SDK=go go test ./tests/hostcalls/... -count=1`, unfiltered
  for the leg), the affected guard/runner tests, the repo's tree-scanning guards before the first push
  (skip-baseline/skip-ledger if any tag-gated test is added, `scripts/check-skips.sh`, docs consistency), and
  `go vet`. Report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not
  create; never print/copy credentials; check the low-disk marker before heavy work.
- Reviewers read: each of the six has a decision and evidence; no guard widened silently; the Go leg is
  green with no undeclared or stale expected_unsupported.

## Other

- `Refs #5125`, `Refs #4193` on own lines; `Closes nothing.`; READY PR; body with summary, decisions,
  verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers
  contiguous and last; merge is by the agent.
