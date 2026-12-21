# Contract: cleat-4193-s4a — runner foundations: wake mode, seeds, handles, lock store

**Parent:** cleat-4193-s4-k2-k4-go-python
serial-after: cleat-4193-s3c-k1-cases-star-2 (base = current `develop` after S3 merged)

## Scope

`tests/hostcalls/runner/` only. **Not:** case files, `calls.json` flips, guests, templates, `inventory.json`, `known-failures.json`. This child changes how the engine is built and how a run is repeated; it is reviewed apart from the data files, as S3a was.

1. **The `wake` replay mode** (`runner/leg.go` — `RunTuple`'s mode default at `leg.go:471-489` returns `unmeasured("mode %s is not run by this slice (S4 writes the g1, g2, h, d0reg and wake modes)")`, and `replayMode` at `:645-658` refuses `replay.expect: "wake"`): run fresh, apply the case's `wake` block to the **same** stores the fresh run used, replay the fresh history. The wake block's key set, named here because S4c writes the blocks and may use it in full: `complete_child`, `fail_child` (kind `child`), `resolve_promise`, `reject_promise` (kind `promise`) — each a single object or a list of objects carrying `name`, the shape `guard.wakeSettlements` (`guard/handles.go:214-244`) already tracks; `deliver_signal` with `{"name": …, "payload": …}` (design `:317`'s own case example; §3.5 `:590`), which the runner validates and applies to the signal store — **and `deliver_signal` ships with a test in this child** (decided round 3): the signal boundary exists (`runner/exec.go:149`, `host.stores: ["signal"]`, fakes.go's signal store), the hand-built wake fixture below delivers a signal between the two runs, and **`guard.wakeSettlements` does not see `deliver_signal`** — no guard edit is made, and the runner's application plus this fixture are its checks; S4c's `await-signals` `g2` wake uses the key (design `:317`), where the g2 tuple's own token comparison is the second check; and the clock action `advance_clock` with `{"ms": N}` — the runner's spelling, since the design names no literal for "a clock an hour on" (§3.5 `:590`). (`Input.WakeMs` exists at `exec.go:33-34`, `WithClock(S0+WakeMs)` at `:144`; nothing sets it today.) A wake naming a seed the case never declared is a named error, not a silent no-op. **This child owns the `runner/leg_test.go:184-185` edit**: `:185` pins `replayMode("wake")` returning an error — the very refusal `:645-658` carries — so enabling `replay.expect: "wake"` breaks that assertion here, and S4a updates it to the wake behaviour and deletes the `:655` refusal string. S4a also rewords the mode-switch default string at `leg.go:488` to name only the modes still unwritten (`g1`, `g2`, `h`, `d0reg`); S4b deletes it when its four modes land.
2. **Reusable stores.** `fixture()` builds new stores on every call (`leg.go:333-334`) and `mk()` calls it twice (`:498-507`); refactor so the wake half replays against the stores the fresh run used. Without this a wake settles a promise the run never awaited and the failure reads as a template mismatch.
3. **Per-element handle substitution.** `substituteHandles` (`leg.go:147`, `handleRef = ^\{"\$handle": …\}$`) matches only a whole top-level argument value; extend it to elements inside a JSON array argument (`await-all-children`/`await-any-child` take a JSON array of ids, `python-sdk/wit/cleat.wit:250,258`), and implement `$unknown` (validated by `guard/handles.go:103-113`, substituted by nobody today).
4. **`handle_in` comparison.** `Dispatch.HandleIn` is recorded (`guard/results.go:56`, `exec.go:188`) and the guard accepts `handle_in@<path>` (`guard/ledger.go:47`); no runner code compares it. Add the comparison (ordered list, exact length) on the `checkWant`/`checkD0` path.
5. **Forwarded pairs.** Wire `guard.ForwardedPairs` (`guard/tokens.go:198-231`, today called only by `guard/credit_test.go`) into the resumable-wait comparison path: `pair_in` of each next target dispatch equals `pair_out` of the previous re-entry, deadline **and** attempt.
6. **Concurrency-key store.** A new `ConcurrencyKeyStore` fake (the runner's `WorkflowStore` panics on the three concurrency-key methods, `fakes.go:809-830`), `Input.ConcurrencyKeyStore`, wired through `engine.WithConcurrencyKeyStore` (`engine/engine.go:262`), recording at a `lock` boundary; `runner/seeds.go:38-41` **gains** `lock:` seeds — `ParseSeeds` accepts `child:`/`promise:` only today, with `state`/`result`/`error` under `DisallowUnknownFields`; the lock seed's shape is `{"holder": "self"}` (design `:368`), so the parser adds a `holder` field rather than reusing the state/result/error shape (the guard already accepts `lock:`, `guard/handles.go:30`) — including a contended state. S4d's `U.busy` case keys its seed on the `vo:<type>:<instance>` scope the run takes; this child ships the mechanism, S4d's contract the case.
7. **Claim-shaped plugin fake.** The runner's `conformance/echo` answers `{"ok":true}` (`fakes.go:376`); `waitForEventClaimFound` requires a boolean `found` field (`engine/wait_for_event.go:280-291`), so `durable-wait-for-event` cannot succeed against the current fakes. Add a function answering `found:false` then `found:true`. **No streaming sibling** (decided): the claim is dispatched through `s.PluginCall` — `engine/wait_for_event.go:169-171`, "attempt the claim, through the recorded plugin path" — and every re-claim is another `PluginCall` dispatch; `engine/wait_for_event.go` references no `plugin_call_streaming` (measured by grep). The claim fake serves S4c's resumable case the same way — every claim attempt there is a resumable dispatch (`core:cleat_wait_for_event_resumable`), which is the identity that row covers.
8. **No-promise-store selector.** `host.stores` names are closed (`leg.go:233-247`) and promise/child stores are always built (`exec.go:76-82`); add a selector that omits the promise store, for `N.no-store` on `durable-await-promise` (`errNoPromiseStore`, `engine/promises.go:15`).

## Files

- `tests/hostcalls/runner/` — `leg.go`, `leg_test.go`, `exec.go`, `fakes.go`, `stores.go`, `seeds.go`, `replay.go`, plus new `_test.go` files. Nothing outside `tests/hostcalls/runner/` without naming the edit in the PR body.

## Coupling

- `cleat-4193-s4b-scaffold-templates`: **TIGHT** — S4b adds the `g1`/`g2`/`h`/`d0reg` arms to the same two mode switches in `leg.go` and replays through the store-reuse refactor this child lands. Runs strictly after it.
- `cleat-4193-s4c-k2-cases`: **MEDIUM** — S4c consumes the wake mode and fakes through case files only; no shared file.
- `cleat-4193-s4d-k4-cases`: **MEDIUM** — as S4c.

## Tests and mutation

- One hand-built fixture (a runner `_test.go`, the `TestD0KnownPositive` pattern, not a case file) proving a promise settled between two runs **and a signal delivered between two runs** are seen by the replay; a wrong-member `handle_in` control (a forwarder of `[c1, c1]` where `[c1, c2]` was expected fails by name at index 1; length and reorder each their own run).
- Every new mechanism carries a mutation recorded in the PR body per repo rule 6: mutate → the named test goes red **for the stated reason** (read the failure; a compile error is not a falsification) → restore, restore verified by content and by an unmutated green run.
- Run the Go leg (`CLEAT_HOSTCALLS_SDK=go CLEAT_REQUIRE_TOOLCHAINS=go go test -count=1 ./tests/hostcalls/`) and the Python leg, the runner package tests, and `go vet`, before the first push. **No existing tuple changes status.**
- Shared machine: no `go clean -cache`/`-modcache`, no pruning; ephemeral containers only, on unused ports, removed on every exit path; check the low-disk marker before heavy work; never delete files this task did not create.

## Done when

- The `wake` mode runs a hand-built wake case end to end on both legs, settling a promise **and delivering a signal** by name.
- Every item 1-8 above has its test and its recorded mutation.
- Both legs green; no existing tuple changes status; the PR body carries the mutation table.
