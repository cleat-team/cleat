# Contract: cleat-4183-a-rule-go-harness: the normative rule, the engine harness, and Go

**Parent:** cleat-4183-ts-defer-suspension-semantics

Base: `develop`. The PR targets `develop`.

## Deliver

1. **ABI.md: a new section `#### 2.10c A defer body that suspends`**, placed directly after §2.10a/§2.10b, in the defer section. It states R1 and R2 normatively ("an SDK MUST …") with the reasons below, including the fuel/budget point and the replay point. It states the **R2 residue**: a host drain cannot finish a sleeping body's post-wait work in any SDK, because the segment is finalized (`finishDeferPhase`). It names the holding tests by predicate, not by census: "each SDK's conformance is held by a test whose name contains `DeferSuspensionRule`; `go test -list DeferSuspensionRule ./engine/ ./tests/typescript/ ./tests/csharp/`". It records **which SDKs matched when the rule was written** in the past tense, labelled READ from the code at `6bb0c9b5`, as a table of six SDKs by two drains. The prediction is below. `cleat-4183-g-record-measured-conformance` later replaces the READ labels with the children's measurements, so write the table as its own block that G can rewrite in place. Also fix ABI.md line ~67 (the cleat#4285 paragraph) and §2.10a only where they now contradict the rule. Change nothing else.
2. **The engine harness, `engine/defer_suspension_rule_test.go`** (build tag `cgo`, package `engine`), which the Rust, Java and Python children call:
   ```go
   type deferSuspensionArm struct { Result string; Suspended *SuspendResult; Ops []string; History []EventRecord; Err error }
   // runDeferSuspensionArms runs arms H, G1 and G2 of the fixture on wasmBytes through a wasmtime backend registered for langs.
   func runDeferSuspensionArms(t *testing.T, wasmBytes []byte, langs []string, entry string, input []byte) (h, g1, g2 deferSuspensionArm)
   // assertDeferSuspensionRule fails, naming the SDK, the arm and the rule (R1 or R2), on any departure from the table.
   func assertDeferSuspensionRule(t *testing.T, sdk string, h, g1, g2 deferSuspensionArm)
   ```
   The want-lists are package-level vars, `deferSuspensionWantH`, `deferSuspensionWantG1` and `deferSuspensionWantG2`, so the other children read the same lists. They use `mockCaller` and `operationsCalled` (already in the package).
3. **The Go fixture and test.** Add `DeferSuspendsInDrain` to a Go test guest. Prefer `testdata/deferfunc/workflow.go` if it builds the way `engine/defer_segment_test.go` builds its Go guests; otherwise a sibling `testdata/` guest, and say why. Add `TestGoDeferSuspensionRule` in the same file as the harness, through the helper.
4. **The Go SDK change, predicted (MEASURE FIRST).** Read from `wasm/exports.go`: the guest drain re-panics `cleat.SuspendSentinel`, so it already stops (R1 ✓). In the host drain, `_cleatRunDeferred` takes the table, re-panics at the first suspending body, and `__cleat_run_deferred` swallows the panic, so the later bodies are lost (R2 ✗). Predicted change: `_cleatRunDeferred(propagateSuspend bool)`. `writeRunDeferred` (the guest wrapper) passes `true`, and `__cleat_run_deferred` passes `false`, which recovers the sentinel per body and moves on. If the Go SDK also latches a guest-side "suspended" state that refuses later calls, clear it per body in the host drain only. Update the generated-code tests in `wasm/` that pin the emitted text, and rewrite the comments in `wasm/exports.go` that state the old behaviour (one is about the sentinel "must reach the entry point wrapper"). Write the justification in the past tense.
5. `changelog.d/4183-go-host-drain-continues.md`.

## Prediction for ABI.md's READ table (`6bb0c9b5`)

| SDK | guest drain (R1: stop) | host drain (R2: continue) |
|---|---|---|
| Go | stops ✓ | stops, later bodies lost ✗ |
| Java | stops ✓ | stops, later bodies lost ✗ |
| TypeScript | stops ✓ | stops ✗ (`await` of a never-settling promise, and `guarded()` refuses) |
| Rust | continues ✗ | continues ✓ |
| Python | stops ✓ | continues ✓ |
| C# | stops ✓ | continues ✓ |

## Files

- `ABI.md` (§2.10c new, and the two contradicted sentences)
- `engine/defer_suspension_rule_test.go` (new)
- `wasm/exports.go` and the `wasm/` tests that pin its emitted text
- the Go test guest named in Deliver 3 (`testdata/deferfunc/` or a new `testdata/<dir>/`)
- `changelog.d/4183-go-host-drain-continues.md`, `scripts/skip-ledger.d/<new fragment>` if needed
- **Not:** any other SDK, `packages/cleat-ts/DIVERGENCES.md`, the engine's non-test code

## Coupling

- cleat-4183-b-typescript-host-drain: MEDIUM. B links to §2.10c. Serialised by the edge.
- cleat-4183-c-rust-guest-drain, cleat-4183-d-java-host-drain, cleat-4183-e-python-fixture: MEDIUM. They call the helper. Serialised by the edges.
- cleat-4183-f-csharp-fixture: MEDIUM (links to §2.10c, and mirrors the want-lists).
- cleat-4183-g-record-measured-conformance: TIGHT (G rewrites the READ table in ABI.md). Serialised by the edge.

## Acceptance

`go test ./engine/ -run 'DeferSuspensionRule' -count=1 -v` shows `TestGoDeferSuspensionRule` RUN and PASS, and failed before the Go change on arm H only. `go test ./wasm/ -count=1` is green. `go test -list DeferSuspensionRule ./engine/` lists it. The helper's own known-positive is the unchanged Go SDK failing arm H. Show that output in the PR body; it is the proof the harness can fail. The engine package suite has no new test failure and no package failure.

## The rule (decided by the parent; do not re-decide it)

**One rule for every SDK. It depends on WHO runs the drain, because only one of the two drains is ever resumed.**

- **R1 — a drain the GUEST runs** (its own entry wrapper, after the workflow body returned or threw, in an ordinary segment) **stops at the first body that suspends.** No later body runs in that segment, none of their calls reaches the host, and the segment returns the suspension. On resume the replay re-registers the table, the suspending body continues past its wait, and the later bodies run after it: in LIFO order, once each.
- **R2 — a drain the HOST runs** (`__cleat_run_deferred` on a core module, WIT `run-deferred` on a component: a defer segment, or after a kill) **continues past a body that suspends.** Every later body runs, and its calls reach the host. The suspending body's own work after its wait is not done in any SDK, because nothing resumes a host drain: `cmd/cleat-worker/setup.go` `finishDeferPhase` finalizes the segment whatever it returns.

Why, read from the code at `6bb0c9b5` (the reasons are written into ABI.md by `cleat-4183-a-rule-go-harness`):
- **R1, stop:** continuing records the later bodies' calls after a pending wait, and the next resume runs them again. `engine/a_pending_child_row_with_a_guest_drain_behind_it_on_a_real_run_test.go` MEASURED that (cleat#4537: ops `[B A]` again on the wake, and the chain broken). Continuing also runs an older body's cleanup while a newer one is still mid-wait, which breaks LIFO.
- **R2, continue:** stopping consumes cleanup that nothing will run, because the table has already been taken (IMPROVEMENT-PLAN 3.81). The host drain runs under the bounded defer budget (`runGuestDefersAfterSuspend`/`AfterKill`, `DefaultWasmtimeDeferBudget`), so continuing spends more of a budget that is already bounded, not an unbounded one.
- Python (`run_deferred(propagate_suspend=…)`) and C# (`DeferTable.Drain(propagateSuspend)`) already implement exactly this split, read from the code.

## The fixture (identical in every SDK)

Entry point `defer_suspends_in_drain` (spelled in the SDK's own convention; the test names the spelling), input `{}`:

1. register defer **OLDER**: call service `cleanup`, operation `older`, payload `{}`;
2. register defer **NEWER**: call `cleanup`/`newer_before`, then a durable **sleep of 60000 ms**, then call `cleanup`/`newer_after`;
3. the body calls `work`/`body`, then returns the string `"done"`.

Each call is checked the SDK's idiomatic way (`?` in Rust, an exception elsewhere), so a suspension unwinds the body that saw it.

**Three arms.** Each uses a fresh recording `ServiceCaller`. "ops" means the operation names that reached it, in order.

| arm | how | expect |
|---|---|---|
| **H** host drain | `WithDeferPhase()`, empty history | no error; suspended; ops == `[newer_before, older]` (`body` refused, `newer_after` never reached) |
| **G1** guest drain, first segment | ordinary `Execute`, empty history | suspended (the sleep); ops == `[body, newer_before]` |
| **G2** guest drain, wake | `Replay` with G1's returned history, and a clock past the sleep (`WithClock(now+1h)`, or shift the recorded timestamps as `TestPythonDeferRegisteredBeforeASleepDoesNotRunAtTheSuspension` does) | not suspended, result `done`; ops == `[newer_after, older]` |

Also assert that G1.ops followed by G2.ops is exactly `[body, newer_before, newer_after, older]`, so each call happens once across the two segments.

**Preconditions are reported, never passed.** If G1 does not suspend, the sleep completed and nothing was measured. That is `t.Fatalf("PRECONDITION FAILED (UNMEASURED): …")`, not a pass. Likewise if H's body call was not refused.

Every test that holds the rule has `DeferSuspensionRule` in its name, so `go test -list 'DeferSuspensionRule' <pkg>` finds it.

## Measure before you change

Run the new test against the **unchanged** SDK first, and keep the output. That red or green run is this SDK's "today", the evidence the parent's acceptance asks for. Put it in the PR body, per arm, as **MEASURED** with the date and the command. If "today" disagrees with the prediction below, the measurement wins: change what the rule needs and say so under Deviations. If the measured behaviour cannot be made to satisfy the rule without an engine change, stop. Report it as a finding rather than changing the engine.

## Rules every child follows (CLAUDE.md, "Rules every PR follows")

- **Mutate every new guard** (rule 6). Per arm: the mutation, the test that went red for the reason stated (not a compile error), the restore verified by content (`diff -q`), then the unmutated run green. A mutation that no arm turns red is reported as a finding.
- **A skip-ledger fragment** (`scripts/skip-ledger.d/`, read its README) for any new test that can skip in a CI job, such as a toolchain that is absent. Confirm with `go test -list` that the CI job's `-run` pattern selects the new test. A test that runs in no job is not a guard.
- **Changelog:** a `changelog.d/4183-<slug>.md` fragment when the SDK's behaviour changes; otherwise `no-changelog: <reason>` in the PR body.
- **PR body:** `Refs #4183` on its own line, plus a line `Closes nothing.`; it does not close the issue (check `closingIssuesReferences` after opening). Sections: the rule (a link to ABI.md §2.10c), MEASURED today per arm, the change, the fixture results per arm after the change, mutations, Deviations (or "none"), Not done. Public wording only (rule 4).
- **Build** with CGO on and `make wasmtime-archive` in the worktree (rule 8). Read fail **and** package-fail counts from `go test -json`, not `ok`. Read skip NAMES.
- **Safety (parent CONTRACT):** the machine is shared. Never `go clean -cache`/`-modcache` or prune. Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read or print a credential. These tests need no database; if one ever does, use ephemeral ports and `docker rm -f -v` on every exit path.
- **Commits** are signed off by hand (this clone has no hooks), and the trailers are contiguous and last. The PR is READY, not a draft, and is merged by the agent once `mergeStateStatus` is `CLEAN` on two consecutive samples.
- **Time:** 180 minutes.

## Out of scope for every child

- D1 / #4182 (defers lost when the guest never polls).
- Any other DIVERGENCES row, and `tiers.yaml`.
- The engine. In particular the `guestDrainIsExempt` exemption (cleat#3429) and its pinned test stay as they are: they serve a guest whose wait returns a value rather than stopping (Python component `await_child`).
- Completing a sleeping body's post-wait work in a host drain. That is the residue of R2 in every SDK, stated in ABI.md and in each PR's Not done.
