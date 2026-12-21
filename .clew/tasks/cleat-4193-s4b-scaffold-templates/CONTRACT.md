# Contract: cleat-4193-s4b — the g1/g2/h/d0reg scaffold templates and the Go sleep cross-check

**Parent:** cleat-4193-s4-k2-k4-go-python
serial-after: cleat-4193-s4a-runner-wake-seeds

## Scope

1. **Four modes** in `leg.go`'s two switches (`:471-489`, `:514-584`): `g1` (fresh first segment, arm G1 setup, `engine/defer_suspension_rule_test.go:108-111`), `g2` (replay of `g1`'s history with the case's `wake` block applied and the clock an hour on, arm G2, `:113-118`), `h` (arm H, `:102-106`; its precondition is `body` absent — an observed `2 service` without `refused stop` is **UNMEASURED**, "arm H never reached a host drain", not failed); `d0reg` (history cut after the registration — cut from `[]engine.EventRecord` with `runner/replay.go:65` `cloneHistory` or a new helper — replayed with `WithDeferPhase()` and `WithStopAtLastStoppable()`, `engine/engine.go:841`). Delete the mode-switch default string at `leg.go:488` when the four modes land (the default keeps returning `unmeasured` for genuinely unknown modes). `runner/leg_test.go:184-185` is **S4a's** edit, not this child's: `:185` pins the `replay.expect: "wake"` refusal at `leg.go:645-658`, which S4a removes; no test pins the `:488` default string.
2. **Four template generators** in a new file beside `runner/d0.go` (`D0Template`/`CompareD0`, `d0.go:28-130`, are the pattern): `G1Template`, `G2Template`, `HTemplate`, `D0RegTemplate`, each returning `(tokens, omitted, error)`. The literals are design §3.6's table (`docs/design/cross-sdk-conformance.md:676-684`); effects columns `[body, newer_before]`, `[newer_after, older]`, `[newer_before, older]`, `[cleanup]` — a written copy of `deferSuspensionWantG1/G2/H` and the d0 row (`engine/defer_suspension_rule_test.go:36-41`). Note what is structural and must survive the flag-source rule: the stopped step's missing `close`, any later `open`, `drain host`, `return` (the guest's own bracket — `g1`/`g2` drain as **guest**, `h` as **host**), `end`. `h` leaves two steps unclosed, one per body (`2` and `1.1`).
3. **The reason is filled from X, never hard-coded** — the slice's most delicate piece: the terminal token is `end suspended <X's reason>`, and each X carries its own reason (`cleat_sleep(%dms)` at `engine/durablecalls.go:1007`; `await_child(%s)`, `await_any_child(%s)`, `await_all_children(%s)` at `engine/children.go:361,639,801`, `await_promise(%s)` at `engine/promises.go:243`, `await_signals(%s, %dms)` at `engine/signaller.go:248`). The reason is **always derived by the runner from X's `$handle`-substituted args**, never stated by the case: the terminal token IS the reason (§3.6, `:679-684`), so a case-supplied reason is a case-supplied template token and could never disagree with the run — collapsing to one derivation the two-derivation falsification the template exists for (`:716-718`). Each X's engine string: `cleat_sleep(%dms)` (`engine/durablecalls.go:1007`), `await_child(%s)` (`engine/children.go:361`), `await_any_child(%s)` (`:639`), `await_all_children(%s)` (`:801`), `await_promise(%s)` (`engine/promises.go:243`), `await_signals(%s, %dms)` (`engine/signaller.go:248`); `durable-sleep(60000)` must produce exactly `cleat_sleep(60000ms)`.
4. **`checkTemplate` path** in `checkWant`/`checkD0` (`leg.go:775-807`): `g1`/`g2`/`h`/`d0reg` take their sequence from the template, never from the case (`want.trace` is written by the case for `wake` only); plus the `handle_in@<path>` and `guard.ForwardedPairs` comparisons from S4a, plus `want.answer` outside `d0`.
5. **The §6.2 fixtures marked S4**, hand-built in runner tests (the S1b-2 fixture pattern):
   - the **early stop in `g1`**: observed tokens end `open 1.0, 1.0 service, close 1.0, end suspended` (X never entered) → the first difference is `end suspended` where the template has `open 1.1`, and the tuple is **UNMEASURED**, not passed;
   - the **wrong handle**: an unseeded id reaches `handle_in`; `D2.continue` not earned, naming `handle_in`; a forwarder of the seeded id passes;
   - the **wrong list member**: `[c1,c1]`, `[c1]`, `[c2,c1]` each their own run, failing at the named index or length; the correct forwarder passes;
   - the **two-child wake and wrong member**: all-children answers both outcomes in input order after both seeds settle; any-child answers `c1`'s outcome after `c1` settles; the `[c2,c1]` forwarder loses the companion credit at index 0 even though `c2` is a seeded child;
   - the **bracket rule is per body**: the literal `h` sequence with two unclosed steps passes; removing `close 0.0` or `close 1.0` fails by name.
6. **The Go sleep cross-check**: run a **hand-built Go fixture guest** — a minimal workflow this test provides itself (written to a temp dir or checked in under `tests/hostcalls/runner/testdata/`), one `cleat_sleep(60000)` call, built with the `cleat build --target go` mechanism `BuildGoGuest` uses (`runner/build.go:43-58`) — with X = `durable-sleep(60000)` through `g1`, `g2` and `h`; **never the engine's `engine/testdata/deferfunc` fixture** (`engine/defer_suspension_rule_test.go:201`), which lives in the engine's module and is not reachable from `tests/hostcalls/`. The templates' effects must agree with `TestGoDeferSuspensionRule`'s want-lists (`engine/defer_suspension_rule_test.go:200-207`) — `g1`+`g2` = `[body, newer_before, newer_after, older]`. The templates are a written copy of the want-lists precisely so this run can falsify them; a disagreement is quoted in the PR body and resolved before merge.
7. **`d0reg` is component-only**: on core, `armStopAtLastStoppable` returns at once (`engine/stop_at_last_stoppable.go:133-140`), so the core-ABI outcome is `na` with that citation in the outcome table. Its precondition is that the cut history is `[call, defer]`, checked and reported as a named precondition failure, never a pass.

## Files

- `tests/hostcalls/runner/` — `leg.go`, `leg_test.go`, a new `templates.go` + `templates_test.go` beside `d0.go`/`d0_test.go`, and `testdata/` under `runner/` for the cross-check fixture if it is checked in rather than written. A `tests/hostcalls/guard/` edit only if a fixture needs one — name any such edit in the PR body.

## Coupling

- `cleat-4193-s4a-runner-wake-seeds`: **TIGHT** — this child's modes replay through S4a's store-reuse refactor and extend S4a's mode switches.
- `cleat-4193-s4c-k2-cases`: **TIGHT** — S4c's K2 cases earn `D1.*`/`D2.continue`/`R.wake` through these templates and modes.
- `cleat-4193-s4d-k4-cases`: **TIGHT** — S4d's `durable-defer` case earns `D0.registration` through `d0reg`; S4d's `set-scope` busy case also runs `g1`/`g2`/`h` through these modes for `D1.stop`/`D1.wake`/`D2.continue` (§3.2 `:257`, §8 `:1762-1763`).

## Tests and mutation

- Each template pinned literally by a `_test.go` (the `d0_test.go:18-39` `TestD0TemplatesPinned` pattern), and the guard's trace checks (the bracket rule per body included) passing on each generated template.
- Each template and mode carries a recorded mutation per repo rule 6 (mutate → the named test red for the stated reason → restore, restore verified by content and by an unmutated green run).
- Run the Go leg, the Python leg, the runner package tests, and `go vet` before the first push. No case files, no `calls.json` flips, no guests — no existing tuple changes status.
- Shared machine: no `go clean -cache`/`-modcache`, no pruning; ephemeral containers only, on unused ports, removed on every exit path; check the low-disk marker before heavy work; never delete files this task did not create.

## Done when

- The four template pins pass; the cross-check agrees (or the disagreement is resolved in the PR body).
- The early-stop fixture reports UNMEASURED-not-passed; the wrong-handle and two-child controls fail and pass by name.
- Both legs green; the PR body carries the mutation table and the cross-check result.
