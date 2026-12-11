cleat#4946: design the tier capability set and the workflow-vs-tier validation contract (design only)

**Scope, first line: a design document under `docs/design/`. No implementation, no code, no workflow file, no service change.**

## Why this task exists

Part of the 0.8.0 spine (#4930). The inventory that sizes this landed in #4943 (`docs/design/implementation-boundary.md`). cleat#4946 states the gap: nothing declares what a deployment tier actually supports, and nothing validates a workflow against a tier before it runs, so "the developer contract is tier-invisible" rests on discipline and a workflow that needs a missing capability fails at runtime instead of at admission. **Design first** — the shape of the capability set and the validation contract is what unblocks sizing; the implementation follows as its own slice.

## For this task

Write `docs/design/tier-capabilities.md` (a new design doc) that answers the three asks in #4946:

1. **A tier advertises a capability set, in a machine-readable form.** Define what a *capability* is (the durable-call surface a tier implements; the ordering, change-feed and idempotency guarantees it makes; the limits it enforces) and the concrete form: the file/schema or API object, its fields, and where it lives. State that it is operator-contract data — the part of the implementation an operator is allowed to see.
2. **Tooling validates a workflow against a tier's capability set.** Define the validation contract: what it reads (the workflow, the target tier's advertised set), when it runs (CLI and/or admission path), what it reports, and its exit codes. It must be able to report two distinct findings: (a) *this tier lacks a capability the developer contract defines*, and (b) *this workflow uses a developer-contract feature no tier implements*.
3. **The capability set is a subset of the developer contract, never a superset.** Design the check that enforces this, and say what a tier advertising an unknown capability does.

Then **decompose the implementation** into slices (the capability artefact and its loader/API; the validator; wiring into the CLI/admission; the conformance link to #4883) with a rough size and dependency order each. The agent token cannot create issues, so the decomposition goes in the PR body, in issue-body form, for the coordinator to file.

**Read first, and cite what you read:** `docs/design/implementation-boundary.md`, #4930, #4935–#4941, #4883, and the actual guarantees the current implementation makes (the engine's durable-call surface and the HTTP API). Every claim is READ or derived from those; anything you cannot settle is UNMEASURED with what would settle it. **Do not** invent a new meaning for "tier": this is a deployment tier (database-only vs a Temporal-like implementation), not the tier 1/2/3 of `tiers.yaml`. Do not implement the design in this task, and do not edit the inventory doc's classifications.

## Acceptance

- The design doc defines the capability set's shape, the validation contract's inputs/outputs/exit codes, the subset rule and its enforcement, and the decomposition in issue-body form.
- Every claim READ, derived or UNMEASURED — nothing invented; the doc names the files a reader should check.
- Docs only: `no-changelog: design doc only` per CLAUDE.md's rule that docs need no fragment.
- No code, no workflow, no service or schema change; nothing promoted.

CONTRACT.md is binding and wins where this file and it disagree.
