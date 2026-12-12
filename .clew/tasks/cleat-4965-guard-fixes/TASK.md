cleat#4965: the capability guard must validate each served state's source, and must fail when an extractor finds nothing

**Scope, first line: `contract/contract.go`'s served-form validation and `scripts/check-capabilities.py`'s extractors and their tests. No new features.**

## The two defects (carried from PR #4964's review, filed as #4965)

1. **R4(i) is implemented as disjointness only.** `contract/contract.go:604-639` checks the three served-form states are pairwise disjoint, but the design's R4(i) is "pairwise disjoint, **and each state names its source**". `StateSource.Kind`'s closed vocabulary (`ByFlag`, `ByDatabaseSetting`, `ByDialect`, `BySharding`, `:56-59`) is never validated — each constant appears exactly twice (declaration + one producer). `Validate` accepts a served form whose every `by:` is empty or nonsense.
2. **Two extractors have no vacuity check.** `scripts/check-capabilities.py:335-361,354-361`: `parse_wit` derives `world_funcs` from one regex (`world\s+cleat-workflow\s*\{(.*?)\n\}`); if it stops matching, `world_funcs` is empty and R8's primary closure silently checks nothing while printing `OK`, and `--self-test` cannot catch it because its fixtures bypass `parse_wit`. Same shape for the ABI-interface extractor behind R9.

## For this task

1. Validate the `by:` source: kind must be one of the closed vocabulary, and every `disabled`/`unavailable` entry must name its source (and the design's required fields for that kind). A served form with an empty or unknown `by` must fail `validate` mode with the named finding (`invalid-tier-set`), not pass.
2. Fail closed on an extractor that finds nothing: an empty world/export/ABI-interface set is an error, not a vacuous pass.
3. **Tests, both directions.** A served form with a bogus `by` fails; the valid forms pass. A fixture that goes through `parse_wit` (not around it) reds when the world regex stops matching — show it red before the fix and green after. The same for the ABI-interface extractor.

## Acceptance

- Both mutations shown red-then-green; `go build`, `go vet`, `go test ./contract/`, the `--self-test`, and the repo's tree-scanning guards.
- `Refs #4965` and `Refs #4946`. One changelog fragment if the repo policy counts a guard change as visible; otherwise the policy line quoted.

CONTRACT.md is binding and wins where this file and it disagree.
