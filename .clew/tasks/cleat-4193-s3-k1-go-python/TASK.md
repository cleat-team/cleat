cleat#4193 S3: class K1 case files for Go and Python; K1 and K3 rows covered for both

## Why this task exists

Slice S3 of the cross-SDK conformance suite (cleat#4193, `docs/design/cross-sdk-conformance.md` §8 S3 row):
class **K1** for Go and Python — S, the code table of every call with each `produced_at` cited to a
production site, the `d_slot`, R, L payload rows, V per WIT parameter, `N.no-store`, and
`cleat_start_detached` with its own op. K1's call-table rows move to `required` in the same PR as their
files; K1 and K3 rows move to `covered` for Go and Python. The gated milestone and the CI legs are live
since S7a (`hostcalls.yml`).

## For this task

Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full (§3.1–3.8, §4, §5.2–5.4, §6.1–6.6,
§7.4–7.5, §8 S3 row), the merged `tests/hostcalls/` tree and the two guests, and the issues #4102, #4107,
#4130, #4132 before planning.

- Write K1's 20 case files (19 WIT, `cleat_start_detached` with its own op), each whole per §3.3: S, the
  code table with every `produced_at` cited to a production site verified by the guard's token rule, the
  `d_slot`, R, L payload rows, V per WIT parameter, `N.no-store`; roughly 40 cases. Dispatch arms only
  in the Go and Python guests where K1 needs an op they lack.
- `tests/hostcalls/calls.json`: K1 rows → `required` in the same PR as their files.
- `tests/hostcalls/inventory.json`: K1 and K3 rows → `covered` for Go and Python, except an identity a
  SDK declares in `expected_unsupported` (stays `listed pending` with the same issue, earns no credit).
- Done when: every K1 identity is `covered` for Go and Python in this PR's aggregate, or `listed pending`
  with an issue; the `hostcalls (go)` and `hostcalls (python)` legs and the aggregate pass on this PR.
- The suite is expected to find none of the #4102/#4107/#4130/#4132 shapes still open; its first job is
  to prove that. A `durable-create-promise` refusal that reads as an empty promise id on a component
  (predicted in §3.6) is handled as S2 handled `durable-poll-update`: tier-1 failure — file the issue,
  and do not merge until either the engine change lands (its own PR, §9) or `ABI.md` records the
  departure with that issue so the tuple is a recorded departure under §7.5 (`abi_cite`, exact
  `departures`) and the identity is `listed pending` for that SDK with the issue. If the tuple passes,
  say the prediction was wrong. A K1 tuple UNMEASURED only for a sourceless flag has no ledger route:
  red, no merge.
- Fixtures/mutations/red-before for what S3 adds; no §6.2 fixture is written in S3 unless the row names
  one.
- **Not:** K2/K4 (S4), other SDKs (S5/S6), CI workflow changes beyond what the gated milestone requires
  (S7a), engine changes, the design document, #4184, the required-context follow-up.

## Acceptance

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification (the
  aggregate output showing every K1/K3 identity covered or listed pending with its issue; any defect
  found, filed, with its issue number; the guard and tree-scanning guards; red-before/mutation evidence),
  Deviations (or none), Not done, changelog per repo policy; trailers contiguous and last; merge is by
  the agent.
- CONTRACT.md is binding.
