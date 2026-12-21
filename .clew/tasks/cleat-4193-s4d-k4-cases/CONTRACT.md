# Contract: cleat-4193-s4d — K4: 9 case files, arms, flips, covered; final tree state

**Parent:** cleat-4193-s4-k2-k4-go-python
serial-after: cleat-4193-s4c-k2-cases

## Scope

1. **9 case files** in `tests/hostcalls/cases/` (10 K4 calls, minus `durable-defer-phase`, whose row stays `pending` — item 4): `durable-continue-as-new`, `continue-as-new-versioned`, `durable-defer`, `set-scope`, `durable-acquire-lock`, `durable-release-lock`, `set-query-state`, `durable-register-update-handler`, `durable-complete-update` — roughly 15 cases. Per-call facts read from the tree:
   - `durable-continue-as-new` and `continue-as-new-versioned` **suspend the run** with reason `continue_as_new` (`engine/lifecycle.go:52,62`): the guest writes no outcome list, the tuple ends `end suspended continue_as_new`, and `S.value` is `na`.
   - `durable-defer`: both guests already have the arm. Its `D0.registration` is component-only → the `d0reg` mode and template from S4b; on core the outcome is `na` with the `engine/stop_at_last_stoppable.go:133-140` citation.
   - `set-scope`: `U.wait` and `U.busy` (busy virtual object). `U.busy` needs the contended concurrency-key store from S4a (the `wake` mode is `U.*`'s second mode). **The busy case also runs the `g1`/`g2`/`h` scaffold**, earning `D1.stop`, `D1.wake` and `D2.continue`: §3.2 (`:257`) — "A K4 call that can suspend (set-scope on a busy object) adds them" — and §8's dependency note (`:1762-1763`) name set-scope as exactly the K4 call that runs the scaffold, and `freshSetScope` (`engine/scope.go:178-220`) suspends on a contended key while the g1 scenario does not refuse it. The `:425-433` companion rule is written for a **handle-taking** `D2.continue`, and set-scope takes no `$handle`, so it does not bind — `D2.continue` is credited through `h` directly. Go `SetScope` returns one value and swallows the host error (`cleat/runtime_workflow.go:165,172-181`).
   - `durable-acquire-lock`: `S.not-acquired` — a contended store answers `(false, nil)` → `LockAcquired: 0` code 0, **recorded, not a suspension** (`engine/locking.go:87-114`). **`N.no-store` is `na` with the recorded reason** (planner decision 2): with `concurrencyKeyStore == nil` the step records `LockAcquired: 0` with no `Err` and returns `packAcquireLockResult(false, 0)` — bit-for-bit the contended answer, so no case can distinguish a missing store from contention; an engine change to add a message is out of scope.
   - `durable-release-lock`: `Refuse: neverRefuse` (`engine/locking.go:129`).
   - `set-query-state`: WIT `-> u64`; Go returns nothing.
   - `durable-register-update-handler`: WIT takes **only `name`** (`python-sdk/wit/cleat.wit:352`), so `V.` has one parameter — not the 3-argument Go method; the Python arm synthesises a callable returning `JsonText` (`host_calls.py:3003`).
   - `durable-complete-update`: WIT `(request-id, outcome, err)`.
2. **Arms** for the new ops in both guests (same measured constraints as S4c's list: the 4-space Python `if op ` form, `_ms`/`_int` helpers, dataclass conversion where a return is a dataclass, `pythonArms` recognition at `runner/optable_test.go:139-193`).
3. **Op-table rows**; **`calls.json` flips in the same commit as each file** (`guard/calls.go:139-156`); the **`d_slot` of every `neverRefuse` K4 step re-derived** (`grep -nE '^\s+Refuse: ' engine/*.go | grep -v _test`) as `D3.answers` with `by: spec-refuse`, the agreement recorded in the PR body; `inventory.json` K4 identities → `covered` for Go and Python with the exceptions in item 4.
4. **`durable-defer-phase`: the row stays `pending:` on a filed issue** (planner decision 1, a **third exception** named in the PR body's Deviations). Go has no method (`wasm/hostfunctions_completeness_test.go:33`, already a `permanent:` record); Python binds it only as the module function `_import_cleat_defer_phase` (`python-sdk/cleat_sdk/host_calls.py:887`) with no public `HostCalls` method, so no arm can contain `h.<Method>(` and the op-table check cannot pass. **File the issue from this evidence**, leave the row `pending: <issue>`, leave Python's `wit:durable-defer-phase` `listed pending: <issue>`, and leave Go's `core:cleat_defer_phase` under its `permanent:` record. **This is a deviation from the parent CONTRACT.md's two-exception limit and its '18 case files (8 K2, 10 K4)' clause — this contract amends that wording to '17 case files (8 K2, 9 K4)' with `durable-defer-phase` `pending:` on its issue; it is recorded in the PR body's Deviations**, so a completion check against the parent's literal text reads it as a recorded amendment. Do not amend the guard's `permanentFor` core-only rule and do not add a binding — either is outside this slice's scope.
5. **`guard/check_test.go` `TestGatedMilestoneRealTree`** rewritten to the **final** state: every K2/K4 row `required` with its file except `durable-defer-phase` `pending:` on its issue, and the three S3 pendings (`#5169`, `#5166`, `#5176`) unchanged.
6. Coverage baseline update (`--update-executed`); skip-baseline/skip-ledger lines for any new skip site; changelog fragment.

## Files

- `tests/hostcalls/cases/` (9 new K4 files), `tests/hostcalls/calls.json`, `tests/hostcalls/inventory.json`, `tests/hostcalls/testdata/guests/go/`, `tests/hostcalls/testdata/guests/python/` (**K4 arms only**), `tests/hostcalls/runner/optable.go`, `tests/hostcalls/runner/optable_test.go`, `tests/hostcalls/guard/check_test.go`, `scripts/sdk-host-call-coverage-baseline.json`, `scripts/skip-baseline.txt`, `scripts/skip-ledger.d/`, `changelog.d/`.

## Coupling

- `cleat-4193-s4a-runner-wake-seeds`: **MEDIUM** — consumes the wake mode and the concurrency-key store through case files only.
- `cleat-4193-s4b-scaffold-templates`: **TIGHT** — `durable-defer`'s `D0.registration` runs through S4b's `d0reg` mode and template; the `set-scope` busy case also runs S4b's `g1`/`g2`/`h` for `D1.stop`/`D1.wake`/`D2.continue` (§3.2 `:257`, §8 `:1762-1763`).
- `cleat-4193-s4c-k2-cases`: **TIGHT** — this child's final `TestGatedMilestoneRealTree` state and its every-K2/K4-covered Done-when are written against S4c's flips and coverage, and both children edit the same two guest files, `optable.go`, `calls.json`, `inventory.json`, `guard/check_test.go`, the coverage baseline and the skip files. Runs strictly after it.

## Tests and mutation

- Run the Go leg and the Python leg (py3.12 venv from `python-sdk/componentize-py-requirements.txt`, `componentize-py==0.25.1`), the guard/runner tests, `go vet`, and the repo's tree-scanning guards before the first push.
- Mutations per repo rule 6 for each new guard behaviour, recorded in the PR body.
- Shared machine: no `go clean -cache`/`-modcache`, no pruning; ephemeral containers only, on unused ports, removed on every exit path; check the low-disk marker before heavy work; never delete files this task did not create.
- No database-backed tests; if one appears, per-dialect DSN rules and a skip-ledger fragment apply.

## Done when

- Every K2/K4 identity is `covered` for Go and Python or one of the **three** stated exceptions: (1) Go's `core:cleat_defer_phase` under `permanentFor`; (2) Python's `wit:durable-await-child` `listed pending: … #4537` with its `g1`/`g2`/`h` ledger entries; (3) `wit:durable-defer-phase` `listed pending:` on the issue this child files.
- 9 of the 10 K4 rows `required` with their files; both legs and the aggregate green; the guard's tree check passes at the gated milestone; the PR body carries the mutation table and names the third exception under Deviations.
