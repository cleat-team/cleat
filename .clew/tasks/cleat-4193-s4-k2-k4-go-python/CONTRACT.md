# Contract: cleat#4193 S4 — classes K2 and K4 for Go and Python

serial-after: cleat-4193-s3c-k1-cases-star-2

The base is current `develop` **after S3 has merged**. The PR targets `develop`. Read cleat#4193,
`docs/design/cross-sdk-conformance.md` (§3.2–3.6, §4, §5.2–5.4, §6.1–6.6, §7.4–7.5, §8 S4 row), the
merged `tests/hostcalls/` tree, ABI.md §2.10c, `:811`, `:1317`, `:714`, and issues #4144, #4189,
#4153, #4537 before planning.

## Scope

- `wake` replay mode + host seeds (running child, pending promise) with `wake` blocks settling by name;
  `$from` produce-then-use cases in `fresh` and `replay`; `g1`/`g2`/`h` templates; the resumable wait's
  in-step pattern and Go's `composite-only: WaitForEventResumable` / `method: WaitForEvent`;
  `D0.registration` for components; K2/K4 `neverRefuse` steps' `d_slot` re-derived as `D3.answers` with
  `by: spec-refuse`; the Go sleep cross-check against `TestGoDeferSuspensionRule`.
- 18 case files (8 K2, 10 K4), roughly 35 cases; K2/K4 `calls.json` rows → `required` with their files;
  inventory K2/K4 identities → `covered` for Go and Python with only the two S4-row exceptions: §3.4
  `expected_unsupported` identities stay `listed pending` with their issue; Python's
  `wit:durable-await-child` stays `listed pending: … #4537` with its `g1`/`g2`/`h` tuples in
  `known-failures.json` (`abi_cite: "ABI.md:714"`, exact `departures` of their first run). Any other
  tier-1 departure is a stop-and-file, not an entry.
- The §6.2 fixtures marked S4 (early stop in `g1`; `d0reg`, `g1`, `g2`, `h` template pins) and S4's
  own mutations/red-before.
- **Not:** S5/S6 SDKs, CI workflow changes, engine changes (a tier-1 stop-and-file is a separate PR),
  the design document, #4184.

## Files

- `tests/hostcalls/cases/` (new K2/K4 case files)
- `tests/hostcalls/calls.json`, `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`
- `tests/hostcalls/testdata/guests/go/`, `tests/hostcalls/testdata/guests/python/` (K2/K4 arms only)
- `tests/hostcalls/runner/` (wake mode, seeds, templates, fixtures, tests)
- `tests/hostcalls/guard/` only if an S4 fixture needs it (name any edit in the PR body)
- `changelog.d/` fragment per repo policy

## Tests and safety

- Run the full selected Go and Python legs and the aggregate command locally as the workflow does, the
  guard/runner tests, the Go sleep cross-check, and the repo's tree-scanning guards before the first
  push (skip-baseline/skip-ledger for tag-gated tests or `t.Skip`, testdata fixtures, docs
  consistency); run `go vet`. Report unrun checks UNMEASURED with reason. Never merge on red.
- Per-dialect DSN rules only if DB-backed tests are added; none expected — if a test is dialect-gated,
  run per dialect with only that DSN, read skips, add the skip-ledger fragment.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not
  create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials;
  check the low-disk marker before heavy work.
- Reviewers read: case files and templates against §3.3–3.6; the two tier-1 exceptions against the S4
  row and §7.5; the runner's wake/seeds changes; guests untouched beyond K2/K4 arms.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations
  (or none), Not done, changelog per repo policy; commits end with trailers contiguous and last; merge
  is by the agent.
