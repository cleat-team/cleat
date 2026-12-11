cleat#4930 first step: the implementation-leak inventory — what the product exposes of its engine, judged against a Temporal-like second implementation

**Only the part under "For this task" is yours.**

**Scope, first line: measurement only — ONE new document under `docs/design/` (suggested `docs/design/implementation-boundary.md`), no code, no doc edits outside it, no workflow changes, no tags. This is not a serial-hold task; stop only if an open PR is editing a file this task must edit. Your phase is not done until the branch is committed and pushed.**

## Why this task exists

The owner's 0.8.0 direction: reduce what the product exposes of its implementation so a second implementation behind the same contract is possible — explicitly Temporal-like (away from DB-only infrastructure, higher perf/scaling). This inventory is the first step: every place a user, embedder, plugin author or operator can currently depend on something that is implementation, not contract, judged against that target. It sizes the existing 0.8.0 spine issues (#4877 OpenAPI, #4878 deploy surface, #4879 plugin database handle, #4880/#4881 operator docs and guards, #4882 engine package stability, #4883 black-box contract suite) and finds what they miss.

**READ at your head, and quote what you find (two of these before starting):** #4930 and its comment recording the owner's target; `docs/design/` for the closest existing boundary/architecture docs; `engine/`'s exported identifiers (`go doc`); `cleatctl`'s SQL reach; the plugin API's table access; the CLI's schema-shaped flags.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4930` on a line of its own, whose body says "Closes nothing."**

1. **The document** states, first: what the contract IS (the HTTP API and the SDKs as the only stability surfaces; anything else is implementation), with the owner's Temporal-like target quoted. Then, per area — operator docs and schema references; engine package exported surface; `cleatctl`; plugin API; SDKs and host internals; CLI flags; any other hit — the concrete leaks, each with `file:line` READ and one line on what an independent (non-SQL, higher-throughput) implementation would have to replicate or be broken by.
2. **A prioritized gap list.** For each gap: severity (does it block a second implementation, mislead an operator, or merely inconvenience), the smallest change that closes toward "HTTP API + SDKs are the only stability surfaces", and a mapping to an EXISTING issue where one covers it (cite the number; do not duplicate) or the exact title and body of a proposed new issue. Cap the proposed new issues at what you actually measured; do not invent coverage.
3. **File the proposed issues if the token allows** (`gh issue create -R cleat-team/cleat`); if refused, say so and put the exact texts in the PR body appendix. Do not close, merge or relabel anything.
4. **No code, no doc edits outside your one document.** State in the PR body how you verified that (`git diff --stat`).

**Not for this task:** implementing any gap; editing docs it catalogs; judging aesthetics; guessing at leaks you could not point at.

## Acceptance

- The document with the boundary statement, the per-area leaks (each READ and located), and the prioritized gaps with existing-issue mappings or exact proposed texts; the issues filed or the appendix; the diff stat.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
