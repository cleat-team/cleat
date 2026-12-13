cleat#4883: a thin black-box contract suite over the HTTP API, run on all three dialects

**Scope, first line: a new test suite that drives a running worker only through its HTTP API, with workflows built by the normal SDKs. No engine, worker or SDK behaviour changes.**

## Why this task exists

`tiers.yaml` claims PostgreSQL, MySQL and SQL Server; most behaviour tests are written against the engine package, so they exercise internals rather than the contract a client sees. #4877's whole-API document now exists on develop, so the suite can be generated-checked against it. Ten scenarios, grown over time, run per dialect through the existing skip-ledger mechanism — this is the 0.8.0 spine's "make the contract executable" (#4930), and tier slice 4's dependency.

## For this task

Start with the issue's ten scenarios, in the repo's harness idiom (a Go test package that starts its own worker against the per-dialect database the other suites use):

1. start a workflow and read its result; 2. a signal that wakes a suspended workflow; 3. a durable timer firing; 4. a child workflow completing; 5. a worker killed mid-run and the run completing exactly once on another worker; 6. a redeploy of a new version while a run is in flight; 7. tenant isolation across two tenants (a read of the other tenant's run is refused); 8. an idempotent re-start with the same key; 9. an error from a step surfacing in the run's result; 10. (choose a tenth the issue's list implies — say which and why).

Rules:
- The suite uses **only** the HTTP API and the SDKs; it must not import `engine` or read engine tables (the one exception #4883 allows: killing a worker is a process signal, not a table read).
- Each scenario asserts observable behaviour (status, body, the result read back), never a schema detail by name.
- Per-dialect runs reuse the existing skip ledger convention: a scenario that cannot run on a dialect gets a ledger line and a named reason — never a silent skip.
- State plainly what the suite does **not** cover yet (the "most ids will be unmeasured for a long time" honesty of the design's §10).

## Acceptance

- `go test` for the suite green on PostgreSQL; the same suite runs on MySQL and SQL Server under the repo's per-dialect mechanism; every skip ledgered.
- The suite's package imports no `engine` (say how you proved it).
- `Closes #4883`, `Refs #4930`, `Refs #4877`. One changelog fragment (a CI-visible suite), or the policy line.
- Deviations named: any scenario not built, with what would settle it.

CONTRACT.md is binding and wins where this file and it disagree.
