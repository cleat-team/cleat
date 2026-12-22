cleat#4193 S6: migrate C# to the conformance table and add its required hostcalls leg

## Why this task exists

Slice S6 of the cross-SDK conformance suite (cleat#4193, `docs/design/cross-sdk-conformance.md` §8 S6
row): **migrate C#** — `conformance_script` in `packages/cleat-csharp/conformance/`; its leg added to
the S7a workflow as S5's are, with its `expected_unsupported` and op-table `method`s; move each
`group_*_test.go` behaviour into a case; retire a `Group*.cs` entry only when the table has an equal or
stronger row.

## For this task

Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full (§3.2–3.6, §4, §5.2–5.4, §6.1–6.6,
§7.1–7.5, §8 S6 row), the merged `tests/hostcalls/` tree and the Go and Python guests, the S5 guests if
merged, `packages/cleat-csharp/conformance/`, `tests/csharp/group_*_test.go` and the C# SDK's bindings
before planning.

- Write `conformance_script` under `packages/cleat-csharp/conformance/` (thin guest per §5.2 for every
  op the call table has on its ABI), its build glue, `expected_unsupported` (from the C# bindings),
  op-table `method`s, `ambient.outside` set and in-step patterns, and `known-failures.json` rows with
  exact departures.
- Move each `group_*_test.go` behaviour into a case file in `tests/hostcalls/cases/`; retire a
  `Group*.cs` entry only when the table has an equal or stronger row. Every C# test deleted is traced to
  a case id in the PR body.
- Add the `hostcalls (csharp)` leg to `.github/workflows/hostcalls.yml` (`CLEAT_REQUIRE_TOOLCHAINS=csharp`
  as `csharp-tier2.yml:73`; setup as `csharp-tier2.yml`), the C# `leg` → `required` in
  `tests/hostcalls/inventory.json`, and update the coverage baseline and any workflow guard entry; C#
  `wait-for-event` stays `listed pending`.
- Done when: every C# test deleted is traced to a case id in the PR body; C# `wait-for-event` stays
  `listed pending`; the C# leg is `required` and runs the whole table in the aggregate with its bracket
  probe passing; all legs and the aggregate pass on this PR. Expected defects to find: the C# `wait.txt`
  gaps and C# reads with no entry today (now, random, log, run-id, poll-cancellation, defer-phase).
- **Not:** other SDKs; changing Go/Python rows; the design document; #4184.

## Acceptance

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification (the
  aggregate matrix, the deleted-test → case-id trace, any defect found and filed with its issue number,
  the script outputs and tree-scanning guards, red-before/mutation evidence), Deviations (or none),
  Not done, changelog per repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
