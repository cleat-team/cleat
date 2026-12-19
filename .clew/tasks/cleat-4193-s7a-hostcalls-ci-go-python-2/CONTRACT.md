# Contract: cleat#4193 S7a — hostcalls.yml CI wiring for Go and Python (redraft -2)

serial-after: cleat-4193-s7a-hostcalls-ci-go-python

The base is current `develop` **after S2 (PR #5146) has merged**. The PR targets `develop`. Read
cleat#4193, `docs/design/cross-sdk-conformance.md` (§6.1–6.6, §7.1–7.5, §8 S7a row), the merged
`tests/hostcalls/` package, `scripts/pr-edit-already-green.py`, `scripts/sdk-host-call-coverage.py`,
`.github/workflows/tier2-gate.yml` and the workflow guard scripts before planning.

This is the redraft after the round-3 plan review impasse. Both BLOCKERs: `artifacts/plan.md` was a
330-byte stray tool-call fragment (a failed write; the second in the task) and the reviewed rev 2
was destroyed. The contract text is unchanged; adopt it and apply the carried plan findings from
`task_state/cleat-4193-s7a-hostcalls-ci-go-python/artifacts/review-plan-round3-*.md`: the pure
core's seam must carry `root`, `invocation` and the checked-line emission; pin one artifact root
for `results-<sdk>.json` (or walk the download dir); fixture row 10 asserts
`guard.CheckResults`' wording (`guard/check.go:304`); set `GH_TOKEN: ${{ github.token }}` on the
aggregate job's jobs-API and artifact-count steps. Verify every plan write on disk before
submitting (the write failed twice).

## Scope

- `.github/workflows/hostcalls.yml` per §7.2: no `paths:` filter; triggers and the one-line concurrency
  group copied from `tier2-gate.yml` (including `edited` and `merge_group`); `edit-gate` copied from
  `tier2-gate.yml` with `--workflow hostcalls.yml` and `--require` for the aggregate and every required
  leg read from `tests/hostcalls/inventory.json`; legs `hostcalls (go)` and `hostcalls (python)` as
  `go test -count=1 -json ./tests/hostcalls/...` with `CLEAT_HOSTCALLS_SDK` and `CLEAT_REQUIRE_TOOLCHAINS`
  declared, `needs: [edit-gate]`, skipped on a green-head body edit, artifacts uploaded `if: always()`;
  aggregate `needs: [edit-gate, hostcalls (go), hostcalls (python)]`, `if: ${{ always() }}`, never
  skipping, reporting `success` on a green-head body edit with its steps guarded, wasmtime archive step,
  no `continue-on-error`, summary matrix to the job summary; `permissions: contents: read` and
  `actions: read`; `timeout-minutes` on every job.
- `tests/hostcalls/cmd/hostcalls-aggregate` (`main`), `go run ./tests/hostcalls/cmd/hostcalls-aggregate
  -results <dir> -jobs <file>`: §7.4 step 5 exactly (jobs API conclusions by job name, recomputed E and
  per-required-outcome check and `cases_digest`, tuple-by-tuple artifact reconciliation with the ledger and
  `expected_unsupported` rules, then `CheckTree` and `CheckResults`, summary matrix, exit 2 UNMEASURED /
  1 failure / 0 otherwise; no `-results` exits 2 with `-results not given`; prints `checked <n> of <m>
  covered (identity, SDK) pairs against O`).
- `--require <job name>` (repeatable) in `scripts/pr-edit-already-green.py` and its two `--self-test`
  cases (§7.2); behaviour without the option unchanged.
- The §6.2 fixtures whose Written-in column names S7a, run as a test, with the aggregate side of the
  shared rows (S1b-2's leg half already exists): missing replay tuple; failed leg with a current artifact
  missing a tuple; `cancelled` leg with no artifact; no `-results`; two `covered` rows in O with the
  checked-line text; working binding removed with case file kept; one core-only row, two ABIs; helper
  loses its target; declared gap in a helper; required case file deleted. Each violation asserted by text.
- `tests/hostcalls/inventory.json`: Go and Python `leg` set to `required`, every row still `listed
  pending`; `scripts/sdk-host-call-coverage.py`: Go and Python guest paths in `EXECUTED` and in the two
  SDKs' fixture globs, baseline updated for `--check-executed`; skip-ledger decision per job (§7.2);
  workflow-guards entry for the new workflow.
- The workflow's presence switches the guard to the gated milestone (§6.4): the guard must pass on the
  tree in the S7a state of §6.4's table (Go/Python `leg: required`, every identity still `listed
  pending`, K3 rows `required`, Python's `expected_unsupported` declared).
- **Not:** `tiers.yaml` / `.github/required-checks.txt` / branch-protection changes (the follow-up request
  is recorded in the PR body with one named filer); S3–S8; engine changes; the design document; #4184.

## Files

- `.github/workflows/hostcalls.yml` (new)
- `tests/hostcalls/cmd/hostcalls-aggregate/` (new), `tests/hostcalls/` (aggregate fixtures/tests,
  `inventory.json`; do not rewrite the runner or guests beyond what the fixtures need)
- `scripts/pr-edit-already-green.py` (with its self-test)
- `scripts/sdk-host-call-coverage.py`, `scripts/sdk-host-call-coverage-baseline.json`
- `scripts/skip-ledger.d/` and `scripts/skip-baseline.txt` only if the skip-ledger decision needs them
- `scripts/check-workflow-guards.py` (entry/registry for the new workflow, if it keeps one)
- `changelog.d/` fragment per repo policy

## Tests and safety

- Run every check the S7a row's done-when (1) names and paste each output into the PR body; run the Go
  tests for `./tests/hostcalls/...` and the repo's tree-scanning guards before the first push
  (skip-baseline/skip-ledger for tag-gated tests or `t.Skip`, testdata fixtures, workflow guards, docs
  consistency); run `go vet`. Report anything unrun as UNMEASURED with reason.
- Run per-dialect DSN rules only if DB-backed tests are added; none expected. If a test is dialect-gated:
  run per dialect with only that DSN, read skips, add the skip-ledger fragment.
- The PR's own workflow run must be green: both legs `hostcalls (go)` / `hostcalls (python)` and the
  aggregate pass on the PR head. Live body-edit and throwaway-PR proofs (S7a done-when (3) and (4)): run
  them if creating and closing PRs is possible with the token; otherwise say so in the PR body and the
  coordinator runs them on the open PR. Never merge on red.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not
  create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials;
  check the low-disk marker before heavy work.
- Reviewers read: the workflow against §7.2 and `tier2-gate.yml`; the aggregate against §7.4 step 5 and
  §6.5; `--require` against §7.2; the fixtures against the S7a row and §6.2; no later-slice code.

## Other

- `Refs #4193` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations
  (or none), Not done (the required-context follow-up with named filer; the aggregate is a gate by
  practice until then), changelog per repo policy; commits end with trailers contiguous and last; merge
  is by the agent.
