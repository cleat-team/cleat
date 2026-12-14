cleat#5003 stub-tier spike: a second implementation behind the contract, run against the conformance suite

**Scope, first line: a spike under `spike/stub-tier/` and a findings report — never shipped.**

## Why this task exists

The #4883 suite now exists and runs against our own database tier. A stub tier is the difference between "the contract is checkable" and "the contract is checked": it is a genuinely different store behind the same HTTP contract, and every place it cannot follow the suite is a finding about the contract, not about the spike.

## For this task

1. Build the spike: a minimal worker with an **in-memory journal plus a write-ahead file** (or SQLite — say which and why), serving `GET /api/admin/capabilities` in the **served form** and the HTTP subset the suite needs for **five scenarios**: start-and-read-result, a signal waking a suspended run, a durable timer firing, tenant isolation across two tenants, and an idempotent re-start. One worker loop; no plugins, no schedules, no history-pagination guarantees.
2. Each of the suite's other scenarios reports **`unmeasured`/unsupported with its reason**, through the mechanism the suite already has for that; do not fake a pass.
3. Run the **unmodified** #4883 suite against it, one command, and put the verbatim pass/fail/unmeasured output in the PR.
4. Write `docs/design/stub-tier-findings.md` with three lists: contract gaps (what the suite needed that the docs did not state, each with the scenario that exposed it); assumptions that do not hold for a second store (ordering, idempotency, journal semantics the scenarios rely on implicitly); and what the spike deliberately did not implement, with why it is or is not a contract concern.
5. Say in the PR body whether the spike tree is **deleted after the findings land** or archived, and where.

## Not in scope

Productionisation, performance, durability beyond the five scenarios, plugins, migration machinery, multi-worker pools.

## Acceptance

- `Refs #4883`, `Refs #5003`. `no-changelog: a spike and a findings document` (or the fragment the policy requires if any user-visible behaviour changes — none should).
- The body carries: the store choice and why; the five scenarios and their results verbatim; the three findings lists (also in the doc); Deviations (or "none"); Not done.
- The spike does not import the engine's store implementation for its own storage (it may import SDK types); a reviewer checks this.

CONTRACT.md is binding and wins where this file and it disagree.
