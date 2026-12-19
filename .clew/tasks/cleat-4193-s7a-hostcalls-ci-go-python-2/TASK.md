cleat#4193 S7a: hostcalls.yml CI wiring for Go and Python, edit-gate --require, aggregate command, leg required

## Why this task exists

Slice S7a of the cross-SDK conformance suite (cleat#4193, `docs/design/cross-sdk-conformance.md` §8 S7a row):
the CI wiring for **Go and Python** — `.github/workflows/hostcalls.yml` (edit-gate, `hostcalls (go)`,
`hostcalls (python)`, aggregate), the aggregate command (`tests/hostcalls/cmd/hostcalls-aggregate`, §6.5,
§7.4 step 5), the `--require` option in `scripts/pr-edit-already-green.py` with its two self-test cases
(§7.2), the S7a fixtures of §6.2 run as a test, both SDKs' `leg` set to `required`, the Go and Python guest
paths added to `EXECUTED` and fixture globs in `scripts/sdk-host-call-coverage.py` with its baseline
updated (§6.6), the skip-ledger decision per job, and the workflow-guards entry. Adding the workflow **is
the switch to the gated milestone** (§6.4): the guard then runs its gated-milestone checks, including
`covered` requiring a credit in O and the tier-1 leg-required rule, and reads the tree with the workflow
tracked.

## For this task

Read cleat#4193, `docs/design/cross-sdk-conformance.md` in full (§6.1–6.6, §7.1–7.5, §8 S7a row), the
merged `tests/hostcalls/` package (guard, runner, `conformance_test.go`, `inventory.json`,
`known-failures.json`, cases), `scripts/pr-edit-already-green.py`, `scripts/sdk-host-call-coverage.py`,
`.github/workflows/tier2-gate.yml` (the model for triggers, concurrency, edit-gate, aggregate `if: always()`
and the body-edit `success` rule), and the workflow guard scripts before planning.

- `.github/workflows/hostcalls.yml` per §7.2: one workflow, no `paths:` filter; triggers copied from
  `tier2-gate.yml` (`push` to main, `pull_request` branches main/develop/release/** types opened,
  synchronize, reopened, **edited**, and `merge_group`); the one-line concurrency group with the `edited`
  carve-out and cancel-in-progress for pull requests only; `edit-gate` copied from `tier2-gate.yml` with
  `--workflow hostcalls.yml` and `--require` for the aggregate and for each `hostcalls (<sdk>)` leg whose
  SDK's `leg` is `required` in `tests/hostcalls/inventory.json` (read in the gate step); legs
  `needs: [edit-gate]` with the skip guard; aggregate `needs: [edit-gate, hostcalls (go), hostcalls
  (python)]` and `if: ${{ always() }}`, reporting `success` (not `skipped`) on a green-head body edit with
  its steps guarded as §7.2 says; `permissions: contents: read` and `actions: read`; `timeout-minutes` on
  every job; the wasmtime archive step on every job that runs `go`, aggregate included; no
  `continue-on-error` in a required context's job; each leg `go test -count=1 -json ./tests/hostcalls/...`
  with `CLEAT_HOSTCALLS_SDK=<sdk>` and `CLEAT_REQUIRE_TOOLCHAINS` declaring its toolchain (python leg as
  `chaos.yml` does), saving its `-json` stream and result file as artifacts with `if: always()` upload.
- The aggregate command `tests/hostcalls/cmd/hostcalls-aggregate` (`main`), invoked as
  `go run ./tests/hostcalls/cmd/hostcalls-aggregate -results <dir> -jobs <file>`: §7.4 step 5 in order —
  leg job conclusions from this run attempt's jobs API file by job name (`success` required for each
  required leg; `failure` → exit 1 naming the leg; `cancelled`/`skipped`/missing → UNMEASURED exit 2; a
  leg that did not conclude `success` contributes no credit); recomputed `ExpectedSet` for each required
  SDK plus the per-required-outcome check and `cases_digest` equality; artifact reconciliation tuple by
  tuple (header fields, tuple set equals E, statuses, `known` matching an exact ledger entry,
  `unsupported` only for `expected_unsupported`, stale and helper-op-gap rules re-derived from recorded
  outcome kinds); then `guard.CheckTree` and `guard.CheckResults` over O; summary matrix to the job summary
  (rows identities, columns SDKs, counts beside each verdict, markers); exit 2 for anything UNMEASURED,
  1 for a failure, 0 otherwise. No `-results` is UNMEASURED exit 2, never 0; the aggregate prints
  `checked <n> of <m> covered (identity, SDK) pairs against O` with `m` counted from the inventory
  independently of the loop that checks it (§6.5).
- `--require <job name>` in `scripts/pr-edit-already-green.py` (repeatable; §7.2): each named job must
  have a latest non-skipped conclusion and it must be `success`, else `skip=false` naming the job; without
  the option behaviour is unchanged. Two `--self-test` cases: every job that ran succeeded with
  `hostcalls (python)` absent (`skip=true` without `--require`, `skip=false` naming it with it), and the
  required job's only conclusion `skipped` (`skip=false`).
- The §6.2 fixtures whose Written-in column names S7a, run as a test (aggregate side of the shared
  rows too): missing replay tuple; failed leg with a current artifact missing a tuple (names conclusion
  `failure` and the tuple, exit 1); leg `cancelled` with no artifact (UNMEASURED, exit 2); no `-results`
  (exit 2 UNMEASURED); two `covered` rows passing in O with the `checked 2 of 2 ...` line; working
  binding removed with its case file kept (unexpected unsupported from O, exit 1); one core-only row,
  two ABIs (aggregate side); a helper losing its target while another case of the same required call
  still runs (aggregate side); a declared gap in a helper (aggregate side); required case file deleted
  while the others run (aggregate side). Name each violation by text.
- `tests/hostcalls/inventory.json`: Go and Python `leg` → `required` (every row stays `listed pending`;
  no `covered` at this slice); `scripts/sdk-host-call-coverage.py`: add the Go and Python guest paths to
  `EXECUTED` and to the two SDKs' fixture globs, update the baseline so `--check-executed` passes;
  skip-ledger decision per job (exclude `./tests/hostcalls/` from any generic job that would skip SDK
  subtrees without declaring a toolchain, or add the fragment per test name and job key);
  `scripts/check-workflow-guards.py` entry/registry for the new workflow.
- **Out of scope:** adding the aggregate to `tiers.yaml` / `.github/required-checks.txt` /
  branch protection — the §8 follow-up request is recorded in the PR body only; S3–S8; engine changes;
  the design document; #4184.
- Done when: (1) `bash scripts/check-workflow-pr-triggers.sh`, `bash scripts/check-workflow-concurrency.sh
  --self-test` and without it, `python3 scripts/check-workflow-guards.py`, `python3
  scripts/check-workflow-job-timeouts.py`, `python3 scripts/sdk-host-call-coverage.py --check-executed`
  and `python3 scripts/pr-edit-already-green.py --self-test` each exit 0 with the new workflow, outputs in
  the PR body; (2) the workflow's two legs and the aggregate pass on the PR, every S7a fixture passes by
  text; (3) a body edit on the PR after it is green shows `edit-gate` `skip=true`, both legs `skipped`,
  the aggregate `success`, `mergeStateStatus` CLEAN on two consecutive samples, run URL in the body; (4)
  the five throwaway-PR failure cases of the S7a row's done-when (deleted `cases/durable-log.json`, removed
  `replay` block, removed Go guest `version` arm, helper step changed to `json_parse` with
  `only_abi`, and a red leg whose body is edited while red) each fail as the row says, URLs in the PR
  body, each PR closed after its run. If the agent's token can create and close PRs, run (3) and (4)
  itself; if not, state that in the PR body and the coordinator executes them on the open PR.

## Acceptance

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification (the six
  script outputs, the PR's own run URLs, the body-edit run URL, the throwaway-PR URLs or the note that
  the coordinator runs them), Deviations (or none), Not done (the required-context follow-up: aggregate
  name into `tiers.yaml`'s `required_contexts` and `.github/required-checks.txt` plus branch protection
  on develop, filed as one follow-up with a named filer; the aggregate is a gate by practice until then),
  changelog per repo policy; trailers contiguous and last.
- CONTRACT.md is binding.

This is a redraft of `cleat-4193-s7a-hostcalls-ci-go-python` after its round-3 plan review impasse (2 BLOCKER, 8 SHOULD_FIX both reviewers). Both BLOCKERs were the same: `artifacts/plan.md` held only a 330-byte stray `<tool_call>` fragment (the second failed write of that file in the task); the reviewed rev 2 (335 lines) was destroyed and no copy survives. The reviewers agreed rev 2 was one mechanical revision from converging; the plan-level findings to apply on the rewrite are: (1) the pure core's signature must carry `root`, `invocation` and the checked-line emission (it calls `legmeta.Header(root, tree, sdk, invocation, false)` and prints the `checked <n> of <m> ...` line that a fixture asserts); (2) the leg artifact's two path roots put `results-<sdk>.json` where `-results <dir>` will not glob it — pin one root or walk the download directory; (3) fixture row 10 must assert `guard.CheckResults`' wording (`tests/hostcalls/guard/check.go:304`), not `runner.ApplyUnsupported`'s; (4) the aggregate job's jobs-API and artifact-count steps need `GH_TOKEN: ${{ github.token }}` (as `tier2-gate.yml:189`). Round-2 NITs (see the round-3 review artifacts) are worth taking: `envInvocation` references, `Calls.Calls` not `Calls.Cases`, `-jobs` flag/file split, status rule scoped to `unsupported`, `CGO_ENABLED: "1"`, the real `chaos.yml` python block lines 291-298 + 319-329, the download-artifact count gate, and the required-artifact rule scoped to qualifying legs. Write the full plan to `artifacts/plan.md`, then verify the write by size and a head/tail read (`wc -c`, `head`, `tail`, `cat`) before declaring the round submitted — the write failed twice in this task. The plan's build-then-run deviation (D1) from the contract's literal `go run` is acceptable when recorded in the plan and PR Deviations. Review artifacts: `task_state/cleat-4193-s7a-hostcalls-ci-go-python/artifacts/review-plan-round3-*.md`.
