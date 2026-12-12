cleat#4958 + #4959: fix the carried documentation defects in the contract statement and the tier-capability design

**Scope, first line: two design documents only — `docs/design/implementation-boundary.md` (#4958) and `docs/design/tier-capabilities.md` (#4959). No code, no workflow, no schema.**

## Why this task exists

Two merged design docs carried review findings that a slice implementer would read the wrong way. These are documentation-consistency fixes; the issues (#4958, #4959) quote them, and the sentences are quoted again here so the task does not depend on reading GitHub. **READ each cited line at your head first** — line numbers may have moved; fix what the sentence says, not the number.

## #4958 — `docs/design/implementation-boundary.md`

1. **The embedder row (`:128`) blesses the Go SDK module `cleat/` without the "less the items in 1a.5" carve-out** that the SDK row (`:126`), section 1's rule line and 1a.5 carry. The same document's area 2.7 classifies `cleat/wasmtest` — a package in that module — as leaks (exported engine-typed signatures), and 1a.5/#4938 lists it as engine types and store interfaces that are not contract. "Not the `engine` package" does not cover it. Fix: add the qualifier, or name `cleat/wasmtest` (#4938) as the module's non-contract exception, in the same style the other rows use.
2. **The revised 1a.3 rule (`:208-209`) is looser than the owner's clause and the doc's own 1a.1.** "new developer-surface material that is true on one tier only and is **neither declared nor enumerable** is a defect": "neither D nor E" means "not D and not E", so material that is declared but not enumerable (or vice versa) escapes a rule 1a.1 states absolutely. Fix: align the wording with 1a.1, or state deliberately why one condition suffices and which.

## #4959 — `docs/design/tier-capabilities.md`

1. **The `unavailable` → "not granted" redefinition is not carried into the prose that says what an excluded shape does.** `:224` redefines it (a MySQL administrator who turns the feed on makes the route answer 200 while the served form keeps it `unavailable`), but D13 (`:39`) still says an excluded shape "does not serve an id", the file-form comment (`:199`) still says the change feed is "served in this shape and no other", and §6.3's heading (`:226`) still says "an id it does not serve everywhere" — all false under E25, where the code serves it and only the tiers grant is missing. `:208` says "serves right now" where `:186` makes "claims" deliberate. Fix: use "does not claim" / "not granted" / "claimed in this shape and no other" in D13, `:195`, `:199`, `:208` and the `:226` heading, as `:214` and `:233` already do.
2. **`conformance` is listed as applying R1–R10 and R4(ii) is said to apply to `serve` and `conformance` "since the process must hold its own file form" (`:248`, `:265`, `:233`)** — but the `conformance` CI tier guard has no served form and no process; R4(i)/(ii) both read a served form the guard does not have, for the same reason `:271` excludes `validate`. Fix: say which consumer holds both forms, or restrict R4 to `serve`.
3. **`c433f0a0` ("mark the capability-check report as proposed output") landed after that review.** Check its sentence against R4's wording and the worked examples; fold any inconsistency into this fix.

## Acceptance

- Each quoted sentence is corrected or explicitly justified; `grep` at your head shows the old contradictory wording gone and the rule consistent with 1a.1 / the owner's clause.
- Red-before: quote the exact contradicting lines as they stand at the parent commit (they are quoted above; show them in context) and the corrected form after.
- Docs only: `no-changelog: docs only`. No code, no workflow, no schema; nothing promoted.
- PR READY, `Refs #4958` and `Refs #4959` on their own lines (do not close them unless every item is fixed and the body says so per item; `Closes` both only if all five fixes are in).

CONTRACT.md is binding and wins where this file and it disagree.
