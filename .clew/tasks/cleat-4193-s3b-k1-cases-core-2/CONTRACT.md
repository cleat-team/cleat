**Parent:** cleat-4193-s3-k1-go-python

serial-after: cleat-4193-s3a-runner-fakes


This is the S3b decomposition child of cleat-4193-s3-k1-go-python, dispatched as a leaf task after the S3 decomposition's round-3 review impasse. The coordinator amended this child's CONTRACT.md on `clew/clew_state` (commit 3b572820) to add the missing 14th identity, `durable-run-detached` (K1; a separate row from `cleat_start_detached`, op `run_detached`, identities `{wit: durable-run-detached, core: cleat_run_detached}`, d_slot D0.refused/inline, returns_word true; no store fake needed — the child store is always configured), with its case file, calls.json flip, Go (`RunDetached`) and Python (`run_detached`) arms, OpTable row and inventory credit. Dispatch only after `cleat-4193-s3a-runner-fakes` merges. Review artifact: `task_state/cleat-4193-s3-k1-go-python/artifacts/review-decomp-round3-ec7a32ba-*.md`.

## Scope

The 14 K1 identities that need no new runner mechanism (durable-run-detached is here: a separate K1 row from cleat_start_detached, op `run_detached`, identities `{wit: durable-run-detached, core: cleat_run_detached}`, d_slot D0.refused/inline, returns_word true; it needs no store fake, the child store is always configured). Per identity: tests/hostcalls/cases/<call>.json written whole per design §3.3 — every floor ID (S.value, the full 0-8 codes table with produced_at verified by the guard's token rule, the row's d_slot ID, R.recorded, R.diverge, the V.<param> list per WIT parameter, N.no-store) credited or na with a >=16-char reason; fresh + replay + d0 cases; a replay.steps variant for R.diverge. cleat_start_detached's params list is written by hand (core-only, no WIT parameter names, design §3.2).

## Per-call decisions already taken (verify each against engine source while writing)

- L.payload.at / L.payload.over / L.response.over: na on all 13 files, citing S3a's issue (a). N.no-store for durable-create/-resolve/-reject-promise and durable-child-workflow(-with-options): na citing S3a's issue (b). Per-call N.no-store for the rest is decided from the engine (e.g. durable-signal-workflow can run with no signal store selected — expressible today).
- codes citation traps (exploration §2.3): code 4 cites engine/memory.go:447 or engine/component_cgo.go:1349/:1372 or engine/heartbeats.go:77 — never the tokenless `return uint64(badParamDurableCall)` sites; code 2 cites engine/callerrors.go:232, never :86 (declaration regex). Codes 0, 1, 3, 5 have no engine constant: the guard supplies their na.
- Goroutine traps (exploration §2.5a): durable-send and durable-schedule-invoke must NOT assert svc/* in want.effects (the service access lands on a goroutine that outlives the step) — assert durable history and outcomes only. durable-signal-workflow's fresh effect order is deliver-then-record (cleat#4102, engine/signaller.go:750-779).
- side-effect makes two dispatches in one step (asks side_effect_recorded, then writes; cleat/runtime.go:1456-1470): the case's expected sequence carries the role token and inventory ambient.in_step gains the side_effect pattern per SDK (exploration R6). Go's side_effect row (method SideEffect, wasm/usage.go:171) must coexist with side_effect_recorded's composite-only declaration (runner/optable.go:42-43).

## R.diverge first use (exploration R3)

Establish the pattern on durable-call FIRST — its replay.steps variant is the first real use of the mechanism (replay.go:35-63, leg.go:445-482; proven only by an in-memory test, leg_test.go:109-133) — then copy to the other 12. If the first case exposes a runner gap, fix it in runner/ and say so in the PR body; do not restructure S3a's fakes.

## Arms and op table

- Go guest (tests/hostcalls/testdata/guests/go/workflow.go) and Python guest (tests/hostcalls/testdata/guests/python/workflow.py) arms where the identity binds; OpTable rows (runner/optable.go) with the surface method names: Go DurableCall / DurableCallWithRetry / DurableCallWithHeartbeat / DurableSend / ScheduleInvoke / SignalWorkflow / ChildWorkflow / ChildWorkflowWithOptions / CreatePromise / ResolvePromise / RejectPromise / SideEffect / RunDetached / StartDetached (wasm/usage.go); Python call / call_with_retry / call_with_heartbeat / send / schedule_invoke / signal_workflow / child_workflow / child_workflow_with_options / create_promise / resolve_promise / reject_promise / side_effect / run_detached (python-sdk/cleat_sdk/host_calls.py). start_detached has no Python binding (grep start_detached python-sdk/ -> nothing): no Python arm, no Python OpTable row — correct, because the row has no wit identity so Python's E never sees it (design §3.3, §7.4 step 1).
- Arms satisfy TestOpTableRowsAreTheGuestsArms / TestPythonOpTableRowsAreTheGuestsArms (Python arms are 4-space `if op` lines inside _dispatch, runner/optable_test.go:139-193).

## JSON flips

- calls.json: each of the 14 rows flips to required in the SAME COMMIT as its case file (guard/calls.go:139-156: (row.Cases == "required") == file exists).
- inventory.json: these identities -> covered for go and python (cleat_start_detached: Go only — core-only row), and the K3 identities -> covered for go and python EXCEPT those a listing already holds: Go keeps core:cleat_uuid, core:cleat_json_parse, core:cleat_json_stringify, core:cleat_interrupt_requested listed (permanent, cleat#5125); Python keeps wit:durable-poll-update listed pending #5145 (known-failures.json entry stands).

## Tree test and baseline (two flagged deviations)

- tests/hostcalls/guard/check_test.go TestGatedMilestoneRealTree is rewritten to describe the S3 state (K1 rows required with files; K1+K3 covered for go/python; remaining rows pending). DEVIATION flagged for the coordinator: guard/check_test.go is outside the parent CONTRACT's ## Files, but the flips break four of its assertions by name (check_test.go:28-34, :38-44, :46-52, :60-71) and no pass state exists without the rewrite (exploration §2.7).
- scripts/sdk-host-call-coverage-baseline.json regenerated with --update-executed in the same PR (the two-way ratchet fails CI otherwise; exploration §2.8 lists the newly executed methods per SDK). DEVIATION flagged the same way: scripts/ is outside ## Files.

## Departures

- A durable-create-promise d0 tuple on Python that runs past the refusal (the §3.6 prediction, half-stale since cleat#4335 — measure it, do not quote the design text) is a tier-1 departure: file the issue, set wit:durable-create-promise listed pending with it, add NO known-failures entry (the abi_cite needs an ABI.md record and ABI.md is outside this task's ## Files), state in the PR body that merge is gated on the engine change or the ABI.md record per the parent TASK.md, and report the departure in the final message for coordinator routing. If the tuple passes, say the prediction was wrong.
- The #4102/#4107/#4130/#4132 shapes: the cases assert the fixed behaviour; the suite's first job is to prove none is still open. Any departure found: stop-and-file per the parent TASK.md; no merge-around.

## Verification

Both legs locally (Go; Python with the py3.12 venv, exploration R1), the aggregate over both artifacts as the workflow does, go vet, the guard/runner tests, the repo's tree-scanning guards (skip-baseline/skip-ledger, testdata fixtures, docs consistency), the coverage ratchet green after --update-executed. Mutation/red-before evidence in the PR body: drop one case file's credit and watch the guard name the missing outcome; flip one row's required without the file and watch guard/calls.go refuse; restore both, verify by content. Changelog fragment changelog.d/4193-<slug>.md (section: added), as S1b-2b did. PR: `Refs #4193` on its own line, `Closes nothing.`, READY, trailers contiguous and last; merge is by the agent; never merge on red.

## Files

tests/hostcalls/cases/ (14 new files), tests/hostcalls/calls.json, tests/hostcalls/inventory.json, tests/hostcalls/runner/optable.go, tests/hostcalls/testdata/guests/go/ and tests/hostcalls/testdata/guests/python/ (K1 arms only), tests/hostcalls/guard/check_test.go (flagged deviation), scripts/sdk-host-call-coverage-baseline.json (flagged deviation), changelog.d/, and tests/hostcalls/runner/ only if a real case exposes a fake gap (extend; do not restructure S3a's work).

## Coupling

- cleat-4193-s3c-k1-cases-star: TIGHT — five shared files (optable.go, both guests, calls.json, inventory.json) plus check_test.go; serialized by the edge.
- cleat-4193-s3a-runner-fakes: MEDIUM — consumes its fakes and issue numbers; no shared files.