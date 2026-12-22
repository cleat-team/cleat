serial-after: cleat-5164-5165-5166-expressibility

A contended `set_scope` inside a defer drain must stop the drain (cleat#5191, filed by S4d 2026-12-22; owner decided 2026-12-22 to fix in 0.8.0). Base: current `develop` (includes #5194 S4d, #5195 #5176/#5177, #5189 #5145). One task: the engine change, the ABI rule, the conformance evidence, the S4d `na` replacements, and the #5193 cite fixes.

## Scope

`engine/scope.go` + tests: a contended `set_scope` (the `a.held` branch) stops a guest defer drain — later cleanup bodies do not run until wake; the mechanism (a stop sentinel answer, drain-loop stop on the armed suspension, or a §2.10c addition) is chosen in the plan and recorded. `ABI.md` §2.10c and the set-scope section updated. `tests/hostcalls/cases/set-scope.json`: the three `departs (#5191)` `na` replace with real assertions. `#5193` stale prose cites corrected in the files this task touches. Done when: the contended set_scope in a defer drain produces the stopping trace on both Go and Python legs, the three outcomes assert it, mutation rows are red for their own reasons, and both legs + aggregate + guards pass on the PR.

**Not:** other host calls, other set-scope behaviour outside the drain, SDK API changes, the design document beyond a cite, S5/S6.

## Files

`engine/scope.go`, `engine/scope_acquire_failure_test.go`, `engine/stop_at_last_stoppable.go` (only if needed), `engine/stop_correspondence_guard_test.go` (only if a stop surface changes), `ABI.md`, `docs/design/cross-sdk-conformance.md` (only if a rule or cite needs it), `tests/hostcalls/cases/*.json` (`set-scope.json` and the #5193 cite fixes only), `tests/hostcalls/testdata/guests/go/workflow.go`, `tests/hostcalls/testdata/guests/python/workflow.py` (only if the measured traces need), `tests/hostcalls/guard/applicability.go`, `tests/hostcalls/runner/d0reg_knownpositive_test.go`, `tests/hostcalls/runner/` or `tests/hostcalls/guard/` only if a template or rule needs it (name it in the PR body), `changelog.d/`, new engine test files (name each in the PR body).

## Parallel wave (coordinator, 2026-12-22)

Dispatched alongside the S5/S6/expressibility wave. Shared hub files stay append-only in this task's own section; the coordinator resolves union merge conflicts at merge time: `tests/hostcalls/cases/*.json` (only `set-scope.json` and the #5193 cite fixes), `tests/hostcalls/runner/`, `tests/hostcalls/guard/`, `tests/hostcalls/inventory.json` and `calls.json` (only if a row needs it), `ABI.md` / cites. Do not edit another task's files or reformat shared files. Do not force-push or rebase over another PR's files.

## Tests and safety

Run both hostcalls legs as the workflow does, the aggregate over both artifacts, `go vet ./...`, the engine tests around scope and the defer rule, the guard/runner tests, the repo's tree-scanning guards and the skip budgets before the first push; report unrun checks UNMEASURED with reason. No dialect-gated tests expected; if one is added, run per dialect with only that DSN, read skips, add the skip-ledger fragment. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: the mechanism against §2.10c R1/R2 and the non-drain behaviour; the case against the measured traces; the cites.

## PR

READY; `Closes #5191`, `Refs #5193`, `Refs #4193` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent.
