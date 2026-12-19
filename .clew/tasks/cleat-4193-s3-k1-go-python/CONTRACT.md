# Contract: cleat#4193 S3 — class K1 for Go and Python

serial-after: cleat-4193-s7a-hostcalls-ci-go-python

The base is current `develop` **after S7a (`hostcalls.yml`) has merged**, so the gated milestone and the
CI legs are live. The PR targets `develop`. Read cleat#4193, `docs/design/cross-sdk-conformance.md`
(§3.1–3.8, §4, §5.2–5.4, §6.1–6.6, §7.4–7.5, §8 S3 row), the merged `tests/hostcalls/` tree, and
issues #4102, #4107, #4130, #4132 before planning.

## Scope

- K1's 20 case files (19 WIT, `cleat_start_detached`), each whole per §3.3: S, the code table of every
  call with each `produced_at` cited to a verified production site, the `d_slot`, R, L payload rows, V
  per WIT parameter, `N.no-store`; roughly 40 cases. Dispatch arms only where the Go/Python guests lack
  a K1 op.
- `tests/hostcalls/calls.json`: K1 rows → `required` in the same PR as their files.
- `tests/hostcalls/inventory.json`: K1 and K3 rows → `covered` for Go and Python, except identities in a
  SDK's `expected_unsupported` (`listed pending`, same issue, no credit).
- Done when: every K1 identity is `covered` for Go and Python in this PR's aggregate, or `listed pending`
  with an issue; both legs and the aggregate pass on this PR.
- Any of the #4102/#4107/#4130/#4132 defect shapes found still open: file the issue and handle per the
  design (tier-1 failure: issue + no merge until the engine change or the ABI-recorded departure per
  §7.5). A sourceless-flag UNMEASURED tuple: red, no ledger route.
- S3's own fixtures/mutations/red-before.
- **Not:** K2/K4, other SDKs, CI workflow changes, engine changes, the design document, #4184, the
  required-context follow-up.

## Files

- `tests/hostcalls/cases/` (new K1 case files)
- `tests/hostcalls/calls.json`
- `tests/hostcalls/inventory.json`
- `tests/hostcalls/known-failures.json` (only if a recorded departure is made)
- `tests/hostcalls/testdata/guests/go/`, `tests/hostcalls/testdata/guests/python/` (K1 dispatch arms only)
- `tests/hostcalls/runner/` only if an op or fixture needs it
- `changelog.d/` fragment per repo policy

## Tests and safety

- Run the full selected Go and Python legs and the aggregate command locally as the workflow does, plus
  the guard/runner tests and the repo's tree-scanning guards before the first push
  (skip-baseline/skip-ledger for tag-gated tests or `t.Skip`, testdata fixtures, docs consistency); run
  `go vet`. Report anything unrun as UNMEASURED with reason. Never merge on red.
- Per-dialect DSN rules only if DB-backed tests are added; none expected — if a test is dialect-gated,
  run per dialect with only that DSN, read skips, add the skip-ledger fragment.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not
  create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials;
  check the low-disk marker before heavy work.
- Reviewers read: case files against §3.3 and §3.8; `produced_at` citations against the token rule;
  inventory/calls changes against the S3 row; guests untouched beyond K1 arms.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations
  (or none), Not done, changelog per repo policy; commits end with trailers contiguous and last; merge is
  by the agent.
