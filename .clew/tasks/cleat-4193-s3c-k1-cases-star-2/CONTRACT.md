**Parent:** cleat-4193-s3-k1-go-python

serial-after: cleat-5170-durable-create-promise-result-2


This is the S3c decomposition child of cleat-4193-s3-k1-go-python, dispatched as a leaf task after the S3 decomposition's round-3 review impasse. The coordinator amended the sibling S3a/S3b contracts on `clew/clew_state` (commit 3b572820); this contract is unchanged. Dispatch only after `cleat-4193-s3b-k1-cases-core` merges. Review artifact: `task_state/cleat-4193-s3-k1-go-python/artifacts/review-decomp-round3-ec7a32ba-*.md`.

## Scope

The six fake-dependent K1 identities, whole case files per §3.3 (same floor, citation traps and na rules as S3b's contract — read it; the R.diverge variant follows the pattern S3b established on durable-call), plus the fetch decision executed, plus the final JSON state.

## Per-call decisions already taken (verify each against engine source while writing)

- The cron cases select S3a's `workflow-store` fake for S.value and assert the schedule_store.* boundaries; N.no-store is the unselected default run ("no workflow store configured: workflow %s cannot schedule/list …", engine/schedules.go:165-168, :363).
- durable-list-crons is the only D3.answers K1 row: its d0 template (runner/d0.go:20-45) expects the marker `2 service refused stop` — verify the template holds unmodified; with the store unselected the neverRefuse spec (engine/schedules.go:316) answers an error, not a list — the case states which answer it asserts.
- plugin-call's N.no-store records no event at all (engine/plugins.go:629-632), so it is a fresh-only observation and cannot carry R.recorded for the same step: the credit comes from a case that does not claim the replay (exploration §2.5b). plugin-call-streaming's no-registry path records a synthetic finished error chunk (:907-910).
- F credits where the WIT result cannot carry a failure to the guest (delete-cron's no-result, python-sdk/wit/cleat.wit:540, discarded at host_calls.py:4059; the plain-string answers) are na on that ABI — decide per call from the WIT, do not assume symmetry.
- Code 4 is ABI-split (exploration §2.3): on core only the five durable-call-layout functions return the code-4 word; for child/fetch/cron/side-effect-shaped calls an F.code4 credit is component-only, which with these rows' identities means na-on-core with the reason.
- fetch: NO case file and NO flip. The row stays pending on S3a's issue (c). Python binds wit:fetch via host_fetch (host_calls.py:2174) and could cover it, but no legal case file exists until the guard decision lands (exploration R4, measured). The PR's Not done names fetch pending on that issue; the aggregate shows wit:fetch (python) and core:cleat_fetch (go, permanent) as listed.

## JSON flips and final state

- calls.json: the six rows -> required in the same commit as their files (guard/calls.go:139-156).
- inventory.json: the six -> covered for go/python as their bindings allow; fetch stays listed; the stale-entry rules of design §3.4 (an expected_unsupported identity with a non-unsupported tuple fails) respected.
- guard/check_test.go: extend S3b's rewrite to the final state (every K1 row required with its file; K1+K3 covered-or-listed for go/python). Same deviation flagging as S3b.
- scripts/sdk-host-call-coverage-baseline.json regenerated if the new arms execute further methods (they will: the cron and plugin methods on Go, cron/plugin on Python).

## Departures

None expected. known-failures.json is touched only if a recorded departure is made, which needs an ABI.md record outside this task's ## Files — a tier-1 departure takes the S3b create-promise route instead (file, list pending, report, merge gated).

## Verification

As S3b (both legs locally, aggregate over both artifacts, go vet, guard/runner tests, tree-scanning guards, ratchet), plus the parent's done-when: the aggregate output showing every K1 identity covered or listed pending with its issue for go and python. Mutation/red-before evidence in the PR body per S3b's contract. Changelog fragment changelog.d/4193-<slug>.md (section: added). PR: `Refs #4193` on its own line, `Closes nothing.`, READY, trailers contiguous and last; merge is by the agent; never merge on red.

## Files

tests/hostcalls/cases/ (6 new files), tests/hostcalls/calls.json, tests/hostcalls/inventory.json, tests/hostcalls/runner/optable.go, tests/hostcalls/testdata/guests/go/ and tests/hostcalls/testdata/guests/python/ (K1 arms only), tests/hostcalls/guard/check_test.go (flagged deviation), scripts/sdk-host-call-coverage-baseline.json (flagged deviation), changelog.d/, tests/hostcalls/runner/ only if a case exposes a fake gap, tests/hostcalls/known-failures.json only if a recorded departure is made (none expected).

## Coupling

- cleat-4193-s3a-runner-fakes: TIGHT — consumes the fakes, vocabulary and boundary names verbatim.
- cleat-4193-s3b-k1-cases-core: TIGHT — five shared files plus check_test.go; serialized by the edge.