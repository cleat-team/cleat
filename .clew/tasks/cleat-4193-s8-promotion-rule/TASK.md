cleat#4193 S8: the tier promotion predicate over the inventory and results, checked by a test

## Why this task exists

Slice S8 of the cross-SDK conformance suite (cleat#4193, `docs/design/cross-sdk-conformance.md` §8 S8
row): #4185's bar as a predicate over `tests/hostcalls/inventory.json` and the result files — for
example "no `pending:` entry in K1–K4 for this SDK, no known failure in D0–D2, R or L, no
`failure_gaps`, no `expected_unsupported` entry" — checked by a test, roughly 100 lines. Runs beside S3
(disjoint files).

## For this task

Read cleat#4193, #4185, `docs/design/cross-sdk-conformance.md` (§3.2, §4, §6.1–6.6, §7.4–7.5, §8 S8
row), the merged `tests/hostcalls/guard` package, the aggregate command and `inventory.json` before
planning.

- Write the promotion predicate as a pure function over the inventory and results (a struct/tree, no
  environment reads) in `tests/hostcalls/guard/` in new files (do not edit the existing guard files
  unless a change is unavoidable; if it is, name it in the PR body) and a test that exercises it with
  fixtures: an SDK that meets the bar, one that misses each clause with its named violation, a tier-2
  SDK that meets it named for promotion, and a tier-1 SDK already promoted.
- Evaluate and print the predicate in the aggregate command for every SDK whose `leg` is `required` (a
  summary line naming each SDK's verdict and the unmet clauses; a tier-2 SDK that meets the bar is named
  as promotable). Do not change any SDK's tier or leg here.
- Done when: the predicate is evaluated and printed for every SDK whose `leg` is `required`, a tier-2
  SDK that meets it is named, the test passes, and the aggregate and both legs still pass on this PR.
- **Not:** moving tiers or legs (#4185), S3–S7, engine changes, the design document; the `hostcalls
  (go)`/`hostcalls (python)` legs' work.

## Acceptance

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification (test
  output and the aggregate's printed predicate lines), Deviations (or none), Not done, changelog per
  repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
