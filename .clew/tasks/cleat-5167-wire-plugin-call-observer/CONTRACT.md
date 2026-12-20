serial-after: cleat-5170-durable-create-promise-result-2

The engine half of cleat#5167 (owner wants the conformance gaps in 0.8.0): make `WithPluginCallObserver` observe real plugin invocations. Small engine change.

## Scope

Wire `e.pluginCallObserver` into the real plugin invocation path(s) in `engine/plugins.go` (note which path(s) and whether replay fires it), update the option's reachability exemption/comment where the guard requires it, and test it through a real plugin call. No runner behaviour change; no public option shape change.

## Files

`engine/plugins.go`, `engine/engine.go` (comment only if needed), `engine/engine_option_reachability_test.go`, `engine/an_exempted_option_says_why_at_its_declaration_test.go` (only the exemption/comment that this change makes stale), `engine/engine_core_test.go`, new engine test file(s), `tests/hostcalls/runner/fakes.go` (comment lines only), plus any other file the plan proves is required (name it in the PR body).

## Tests and safety

`go vet ./engine/...`; run the new tests and the engine plugin tests; report unrun checks UNMEASURED with reason. Mutation per rule 6 with restore verified by content. No dialect-gated tests expected.

## PR

READY; `Closes #5167`; `Refs #4193`; body carries Summary, Verification, Deviations (or none), Not done; trailers contiguous and last. Merge by the agent; never merge on red.
