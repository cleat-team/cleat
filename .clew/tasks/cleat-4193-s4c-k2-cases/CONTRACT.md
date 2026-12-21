# Contract: cleat-4193-s4c — K2: 8 case files, arms, flips, covered

**Parent:** cleat-4193-s4-k2-k4-go-python
serial-after: cleat-4193-s4b-scaffold-templates

## Scope

1. **8 case files** in `tests/hostcalls/cases/`: `durable-sleep`, `durable-await-signals`, `durable-await-child`, `durable-await-all-children`, `durable-await-any-child`, `durable-await-promise`, `durable-wait-for-event`, `durable-wait-for-event-resumable` — roughly 20 of S4's ~35 cases. K2's floor carries 12 floor IDs including four `L.timeout.*` plus `U.wait`/`D1.*`/`D2.continue`/`R.wake`. No case may use `only_abi` (the guard refuses it when every op has both targets, `guard/applicability.go:70-79` — every K2 row does).
2. **Arms** in both guests for the 8 ops (`durable-defer` already has an arm and belongs to S4d's files): Go `tests/hostcalls/testdata/guests/go/workflow.go` (`dispatch` at `:185-594`), Python `workflow.py` (`_dispatch` at `:119`). Measured constraints:
   - Python arms keep the exact 4-space `if op ` form (`runner/optable_test.go:139-193` recognises only that);
   - Python dataclass returns are not JSON-serialisable (`await_signals`→`SignalResult`, `await_all_children`→`list[ChildResult]`, `await_any_child`→`ChildResult`, `await_promise`→`PromiseResult`, `host_calls.py:635,756,787`) — convert before `_ok(`;
   - Python has only `_string`/`_int` arg helpers (`workflow.py:102-118`): the `*_ms` twins (`sleep_ms`, `await_signals_ms`, `await_promise_ms`, `wait_for_event_ms`) dispatch the same WIT function, so arms call the `_ms` form with `_int`;
   - Go `DurableSleep` returns nothing (`cleat/runtime_workflow.go:15,19`); `AwaitAllChildren`/`AwaitAnyChild` take `[]string` (`runtime_children.go:66,74`) — the runner's `handle_in` normalises both shapes;
   - `wait_for_event_resumable`: the Go op-table row declares `composite-only: WaitForEventResumable`, `method: WaitForEvent` (`wasm/adapter_metadata.go:144`, design §6.6); **Python's row is `method: wait_for_event_ms`** and its arm calls `h.wait_for_event_ms(` with `_int`, so the substring check `"h."+row.Method+"("` (`runner/optable_test.go:101`) passes — `wait_for_event` would fail it on the `_`/`(` boundary. `wait_for_event_ms` is public in `python_surface()` (`scripts/sdk-host-call-coverage.py:55-65`, underscore-prefixed excluded) while `_wait_for_event_resumable_ms` is private (`host_calls.py:2912`), and it is the Python twin of Go's composite (`cleat/runtime_signals.go:345-355` calls the resumable adapter from `WaitForEvent`).
3. **Op-table rows** for the 8 ops in `runner/optable.go` (+ `optable_test.go`), including the resumable wait's in-step pattern `(@<call>)* (target code=9 (@<call>)*)* target`: re-entry tokens earn `I.*`, the final token every other credit; `I.deadline-unchanged` needs `pair_in` equality at every re-entry and the final answer at the first deadline.
4. **`calls.json`**: the 8 K2 rows → `required`, each flip **in the same commit as its file** (the guard requires `(row.Cases == "required") == file exists`, `guard/calls.go:139-156`). The `d_slot` values are S1b-1's; re-derive them (`grep -nE '^\s+Refuse: ' engine/*.go | grep -v _test`) and record the agreement in the PR body.
5. **Host seeds and wake blocks** for every handle-taking K2 X (a `running` child, a `pending` promise), wakes settling by name using S4a's key set (the four settlements, `deliver_signal`, `advance_clock`) (`await-all-children`'s wake settles **every** seed; `await-any-child`'s settles **at least one**, the answer naming the settled member). **`$from` produce-then-use** (`durable-create-promise` → `durable-resolve-promise` → `durable-await-promise` with `{"$from": …}`) in `fresh` and `replay` — `$from` support already exists (`runner/seeds.go:144-157`).
6. **Timeouts**: `L.timeout.neg`, `.zero`, `.max` as cases; **`L.timeout.wrap` is a stop-and-file, not a bare `na`** (planner decision 3): this child **files the issue** — the evidence: `cleat.wit:211` types `timeout-ms: u64`, the core import takes `i64` (2^63 is not representable without the arm reinterpreting the sign), the case schema has no per-ABI `want`, and `only_abi` is refused on a both-ABI row (`guard/applicability.go:70-79`) — and states the route in it: the schema gains a per-ABI value, or `only_abi`'s redundancy rule is relaxed. Each K2 file's `na` reason cites the issue number, and the PR body's Deviations names it. **This amends the parent CONTRACT.md's 'timeouts `L.timeout.neg`, `.zero`, `.max`, `.wrap`' clause: `.wrap` ships as the filed issue, not as a case.** Standing L rows: #4144/#4189 (`6c8678a5`, timeout ≤ 0 does not wait) and zero timeouts record one event and replay from it — cite **`ABI.md:811` and `ABI.md:1355`**, never `:1317` (planner decision 4: `:1317` has drifted to `#### 2.34 cleat_create_promise`).
7. **`durable-sleep`'s `d0` tuple** pins `D0.suspends` (a derivation until this run; design §3.6 note); its replay is served by the clock, so `R.recorded` reads "the replay emits no second sleep and the run does not suspend".
8. **`inventory.json`**: `ambient.pattern` (a key that exists nowhere today, `grep -c pattern tests/hostcalls/inventory.json` = 0) with the resumable-wait pattern, plus the matching `ambient.in_step` role entries **per SDK** (`@durable-poll-update`, resolving per ABI through the call table; a pattern element that is not a declared in-step role is a guard error before any run, `guard/tokens.go:319-321`). K2 identities → `covered` for Go and Python, except Python's `wit:durable-await-child` (item 9).
9. **`known-failures.json`**: Python `durable-await-child` `g1`, `g2`, `h` entries, `abi_cite: "ABI.md:714"` (measured correct: O1), `departures` copied from the first run's exact failed assertions and values (design §7.5, "from one observed run"). **Two passes by construction**: commit cases and arms → run the Python leg → copy the departures → add the entries → re-run green. The entry makes those tuples `known` (`runner/leg.go:725-728`, `guard/ledger.go:86`), which the subtest logs and passes — a ledger entry, never a skip. Any other tier-1 departure is a stop-and-file, not an entry.
10. **`guard/check_test.go` `TestGatedMilestoneRealTree`** rewritten for the mid-S4 state **in the same commit as the first flip** (it fails the moment a K2/K4 row flips: the K1 pending set is closed and the non-K1/K3 `required` arm errors).
11. **`scripts/sdk-host-call-coverage-baseline.json`** updated with `--update-executed` (the new arms execute methods covered-but-not-executed today); skip-baseline/skip-ledger lines for any new skip site.

## Files

- `tests/hostcalls/cases/` (8 new K2 files), `tests/hostcalls/calls.json`, `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`, `tests/hostcalls/testdata/guests/go/`, `tests/hostcalls/testdata/guests/python/` (**K2 arms only**), `tests/hostcalls/runner/optable.go`, `tests/hostcalls/runner/optable_test.go`, `tests/hostcalls/guard/check_test.go`, `scripts/sdk-host-call-coverage-baseline.json`, `scripts/skip-baseline.txt`, `scripts/skip-ledger.d/`, `changelog.d/`.

## Coupling

- `cleat-4193-s4a-runner-wake-seeds`: **MEDIUM** — consumes the wake mode, fakes and substitutions through case files only.
- `cleat-4193-s4b-scaffold-templates`: **TIGHT** — the `D1.*`/`D2.continue`/`R.wake` credits run through S4b's templates and modes.
- `cleat-4193-s4d-k4-cases`: **TIGHT** — both children edit the same two guest files, `optable.go`, `calls.json` and `inventory.json`. Runs strictly after it.

## Tests and mutation

- Run the Go leg and the Python leg (py3.12 venv from `python-sdk/componentize-py-requirements.txt`, `componentize-py==0.25.1`; system python3 is 3.9 and a 0.25.0 in the user site-packages must **not** be used), the guard/runner tests, `go vet`, and the repo's tree-scanning guards (skip-baseline/skip-ledger, testdata fixtures, docs consistency) before the first push.
- Mutations per repo rule 6 for each new guard behaviour the cases depend on, recorded in the PR body.
- Shared machine: no `go clean -cache`/`-modcache`, no pruning; ephemeral containers only, on unused ports, removed on every exit path; check the low-disk marker before heavy work; never delete files this task did not create.
- No database-backed tests; if one appears, per-dialect DSN rules and a skip-ledger fragment apply.

## Done when

- Both legs green; the aggregate prints every K2 identity `covered` for Go and Python or the named exception.
- The Python `durable-await-child` ledger entry's departures are copied from the observed run, and the leg is green after them.
- The guard's tree check passes at the mid-S4 state; the PR body carries the mutation table and the re-derived `d_slot` agreement.
