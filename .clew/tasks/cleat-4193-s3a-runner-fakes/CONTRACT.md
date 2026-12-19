**Parent:** cleat-4193-s3-k1-go-python


This is the S3a decomposition child of cleat-4193-s3-k1-go-python, dispatched as a leaf task after the S3 decomposition's round-3 review impasse (1 BLOCKER, 2 SHOULD_FIX). The coordinator amended this child's CONTRACT.md on `clew/clew_state` (commit 3b572820): the WorkflowStore fake carries one panicking stub per interface method (an embedded nil interface's panic does not name the method in the recovered value), and the three new boundary names (`schedule_store.*`, `fetch.*`, `plugin.*`) must be registered in both `Boundaries` and `Recording` at runner/fakes.go:56,:59 so S3c's want.effects assertions are measured. S3b follows when this merges; then S3c. Review artifact: `task_state/cleat-4193-s3-k1-go-python/artifacts/review-decomp-round3-ec7a32ba-*.md`.

## Scope

Make the runner able to serve the six K1 identities the engine refuses today for want of configuration — durable-schedule-cron, durable-delete-cron, durable-list-crons (workflow store: engine/schedules.go:165-168, :363), fetch (Fetcher: engine/lifecycle.go:648-657) and plugin-call / plugin-call-streaming (plugin registries: engine/plugins.go:686-692) — and file the three follow-up issues. No case file, no calls.json or inventory.json edit, no guard/ or schema change (guard/ is outside the parent CONTRACT's ## Files; the case schema does not change).

## Deliverables (all in tests/hostcalls/runner/)

1. Fakes, selected per case, absent by default:
   - a Fetcher fake (the interface is one method, engine/types.go:490-492) with a canned success answer and a failure mode;
   - a plugin registry fake: engine.NewPluginRegistry() plus Register of one canned plugin whose operation succeeds or fails by operation name (mirroring the service script's shape), and a stream registry fake yielding a small chunk sequence for plugin-call-streaming; observed through engine.WithPluginCallObserver (engine/engine.go:340);
   - a WorkflowStore fake: a struct carrying one panicking stub per engine.WorkflowStore method (each stub panics naming itself and the method) that overrides the methods the engine's cron path actually calls (ListSchedules, CreateSchedule, DeleteSchedule — engine/schedules.go:174, :193, :262, :365; re-derive from the tree before writing) with the fake behaviour. Do NOT embed the interface with only the overridden methods: a promoted call on a nil embedded interface panics as a nil-pointer dereference that does not put the method's name in the recovered value, which the invariant and its test require.
2. Selection without a schema change: extend the runner's host.stores vocabulary (runner/leg.go:238) with `workflow-store`, `fetcher`, `plugin`. Absence (the default) leaves engine construction unchanged (runner/exec.go:113-129) — which is exactly the N.no-store observation for these six.
3. Observability: every fake's accesses land in the ordered access log under new effect-boundary names (`schedule_store.*`, `fetch.*`, `plugin.*` — exact names fixed here and written in the runner's doc comment; S3c's cases assert them via want.effects). Register the three new boundary names in the runner's two closed lists, `Boundaries` and `Recording` (runner/fakes.go:56, :59): a name the fakes record but `Recording` omits returns UNMEASURED from access.go's Unrecorded ("boundary X is named in want.effects and the runner records no accesses to it: UNMEASURED") and an access on a name outside `Boundaries` is silently permitted by `Unnamed`. S3c's cron/plugin effect assertions depend on both.
4. Extend the existing promise/child store fakes with the write paths K1's start calls need (promise create/set-state for durable-create/-resolve/-reject-promise; child create for durable-child-workflow(-with-options)): enumerate from engine source (engine/promises.go:88-119; the child start path in engine/children.go) which methods the engine calls, implement exactly those, panic naming the method on any other call.
5. Invariants: with no store selected, every existing K3 tuple and both legs stay green (engine construction unchanged); a method outside the overridden set fails loudly, never silently returns a zero.

## Issues filed with gh (numbers in this task's final message; the sibling children cite them)

- (a) L.payload.at / L.payload.over / L.response.over are unexpressible: guard.Case has no limit field (guard/schema.go:26-37; DisallowUnknownFields at :209-219), no arg directive generates a large payload, and nothing sets/restores engine.MaxWasmStringLen (engine/memory.go:88,94). K1's L IDs go na with this issue until the mechanism exists.
- (b) N.no-store is unexpressible for the promise/child-store calls: the fixture always builds both stores (runner/leg.go:257) and host.stores can only add update/signal.
- (c) the fetch only_abi gap (exploration R4, measured): with a core identity on the row (core:cleat_fetch), applicability (guard/applicability.go:70-79) rejects only_abi: ["component"] as redundant, so a required fetch row reddens the Go leg with unsupported tuples and no legal declaration exists. fetch's row stays pending in S3; this issue tracks the guard/spec decision.

## Tests and verification

- Each fake has a test that builds the engine the way Run does, exercises the op, and asserts the boundary access; a test per fake that the unselected default still refuses with the engine's exact no-store text; a test that a store method outside the overridden set panics naming itself.
- Mutations: remove the fetcher wiring and watch the fetch S.value test redden; remove one overridden schedule method and watch the cron test redden; restore each and verify by content (diff against the commit, not the index).
- go vet; the runner package tests; the Go leg (CLEAT_HOSTCALLS_SDK=go CLEAT_REQUIRE_TOOLCHAINS=go go test -count=1 ./tests/hostcalls/) and the Python leg (componentize-py 0.25.1 in a py3.12 venv — build it first, exploration R1; system python3 is 3.9) both stay green.
- PR: `Refs #4193` on its own line, `Closes nothing.`, READY, trailers contiguous and last; tests/hostcalls is test code, so no changelog fragment is required by policy, but follow S1b-2b's precedent if in doubt.

## Files

tests/hostcalls/runner/ only (fakes, leg.go, exec.go, their tests). Runner edits are permitted by the parent CONTRACT ("runner/ only if an op or fixture needs it"): six K1 ops need them.

## Coupling

- cleat-4193-s3c-k1-cases-star: TIGHT — it consumes the vocabulary, fakes and boundary names verbatim (serialized by the edge).
- cleat-4193-s3b-k1-cases-core: MEDIUM — it consumes the extended promise/child fakes and the issue numbers; no shared files.