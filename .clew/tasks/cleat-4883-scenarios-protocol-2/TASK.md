cleat-4883 scenarios 8-10 (re-dispatch): continue feature/cleat-4883-scenarios-protocol, review it, open the PR

**Scope, first line: finish the half-done work on an existing branch — no re-implementation.**

## Why this task exists

The original task `cleat-4883-scenarios-protocol` implemented scenarios 8, 9 and 10 of #4883 plus the route-document guard and pushed them to `feature/cleat-4883-scenarios-protocol` at `52ccf23d8377a90d20ae866c499b05f17fce2fb8`. Its run was then abandoned: every review phase in it was pinned to the OpenCode Go reviewer pair, whose balance emptied at 20:51 ET on 12-13 (HTTP 402 on every attempt), and a run cannot pick up a reviewer change. The work itself is intact on the branch.

## For this task

1. Start from that branch, not from develop: fetch `feature/cleat-4883-scenarios-protocol`, review what is there against the original scope below, and fix what the review finds.
2. Run the package's tests on all three dialects locally (the harness is `tests/contractsuite/`, merged by `cleat-4883-harness`); the route-document guard reads the generated `GET /api/openapi.json` surface.
3. Open the PR to develop with the original acceptance in its body plus a short "re-dispatch" note naming the abandoned run and the branch it continued.
4. If the branch turns out to be empty or contradicts the harness on develop, say so and re-implement from the harness rather than forcing the branch.

## Original task text (unchanged scope)

Scenarios 8-10 of #4883 on the harness as delivered: an idempotent restart with the same key (replay flag and the 409 input-mismatch body), a step error surfacing in the run's error field through a scripted-400 recorder operation, and a cancel scenario that drives BOTH documented forms — the cooperative cancel (stores the request, run finalizes done with the fixture's result, second cancel refused 409 state_conflict) and the pre-emptive cancel (run settles terminally cancelled, same 409 refusal) — plus the route-document guard asserting the static surface of GET /api/openapi.json and the start arm as its documented exception (#4877's executable link).

## Acceptance

- The three scenarios and the route-document guard exist and pass on postgres, mysql and mssql locally; skips only through `skipDialect`.
- The package still compiles with every sibling's identifiers (the `protocol` prefix rule in the contract below is unchanged).
- `Refs #4883`. `no-changelog: tests only`.
- The body names the branch, the commit it continued from, the abandoned run, Deviations (or "none") and Not done.

CONTRACT.md is binding and wins where this file and it disagree.
