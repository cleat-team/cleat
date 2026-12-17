cleat#4281 chaos: a crash test that reaches the cleat_fetch host call (fetchStep, G1b)

## Why this task exists

In the fault-injection harness (#4169), `fetch` is the one G1 host call with no crash test from any guest. `cleat_fetch` moved onto the step dispatcher as `fetchStep` (G1b, #4232); the ops added in #4280 cover `signal_workflow`, the cron calls and `durable_send`, not `fetch`. Both harness guests route fetch through `DurableCall` ("http"/"fetch"), and a black-box worker cannot reach a counting endpoint in the test process because the egress floor always refuses loopback and `AllowLoopback` is test-only (forbidden in production code by `TestNoProductionCodeAllowsLoopbackEgress`).

## For this task (issue cleat#4281)

First establish by reading (issue says this was not enumerated): which SDKs import `cleat_fetch` directly (candidates: Rust and Java) and what a harness guest needs to reach `fetchStep`. Then add a crash test in the fault-injection harness for `cleat_fetch` / `fetchStep`:
- a guest in a language whose SDK imports `cleat_fetch` directly (add the minimal harness guest/fixture if none exists);
- an endpoint the egress floor permits that is observable from the harness, so "a replay did not fetch again" is a count at the endpoint, not an inference from history;
- the same shape as the #4280 ops: a known positive made by mutating the engine so a replay of `fetchStep` fetches again, shown red, then the clean result.
Do not set `AllowLoopback` in production code. If the reads show the test needs a larger piece (e.g. a new guest SDK path) that cannot fit this task, say so in the plan and either deliver the smallest complete slice or record the blocking piece under Not done with the issue reference — do not claim coverage without the red-before known positive.

## Acceptance

- `Refs #4281` on its own line; READY PR; the new crash test (and guest if added) runs under the harness; known-positive red-before and clean pass recorded; skip-ledger fragments for any skipping test; Deviations (or none), Not done; changelog fragment `changelog.d/4281-*.md`; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
