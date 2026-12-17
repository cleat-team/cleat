# Contract: cleat#5116 D-I design — enforced fleet-wide schedule coverage (docs only)

The base is current `develop`. The PR targets `develop`. Read issue cleat#5116 in full, `docs/design/tenant-provisioning-api.md` §6 Q5 (especially step 1, the schedule-guard rule and the "registry of an earlier draft (S5r)" passage), §9 D-I, and the tree places it cites, before planning.

## Scope

- Docs-only design deliverable: one new design document (e.g. `docs/design/schedule-coverage-guard.md`, linked from the design index if one exists) answering #5116: the reads with `file:line`; both halves of the mechanism (enforced exclusion; coverage of every non-co-located schedule backend); (r1)-(r5) met and addressed one by one; a comparison of candidate mechanisms with a choice; the `42501` case per path; failure table with named tests/mutants for later tasks; ordered work slices with deps, UNMEASURED sizes, done-when, deploy order and in-flight behaviour; what #3552's gated slices (S5c/S5d/S5e/S5) still need; open questions for the owner with recommendations; UNMEASURED list.
- Every code-dependent sentence is READ with `file:line`, DERIVED with its reads, or UNMEASURED; no design sentence rests on an UNMEASURED fact.
- **Not:** implementation, migrations, tests, workflow changes, re-designing the guarded drain slices themselves, changing the per-database seal decision (recorded not recommended), implementing any slice.

## Files

- The new design document (and a link from the design index if one exists), `changelog.d/` only if the guard classifies a docs change as needing a fragment (else a `no-changelog:` line). Nothing else without a recorded deviation.

## Tests and safety

- Docs only: no code, no test, no container, no database. A claim that needs a run is UNMEASURED with what would settle it.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; never print/copy credentials.
- Reviewers read: the reads and their line cites, each of (r1)-(r5) addressed, the choice and its reasons, the `42501` behaviour on each path, the failure table's named tests, the slice order and what S5c-S5e/S5 still need, and that no sentence rests on an unmeasured fact.

## Other

- `Closes #5116` and `Refs #3552` on their own lines; READY PR; body with summary, reads list, the choice, open questions, UNMEASURED; Deviations (or none); changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
