# Contract: cleat#4184 — TypeScript differential sweep against Node

The base is current `develop`. The PR targets `develop`.

## Files

- Tests and fixtures for the sweep under the existing TypeScript test areas (read the tree for where the QuickJS/Javy guest tests live), `packages/cleat-ts/DIVERGENCES.md`, `tiers.yaml`'s TS-list wording only if the sweep's coverage is recorded there, small fixes in `packages/cleat-ts/` only where a divergence is fixed, a skip-ledger fragment for any new test that can skip in CI.
- **Not**: the vendored `crates/cleat-js-plugin/vendor/**` (report a finding instead), other SDKs, the engine, `.github/workflows/**` unless a minimal job change is needed for the sweep (say so in the PR body).

## Behaviour

- Node and the TypeScript guest run the same case list; a difference in result, throw or shape is reported with the case name.
- Every difference is fixed or a loud DIVERGENCES.md row with observed vs expected; never silent.
- **The vendored-QuickJS reporting exception is narrow.** Only a difference whose fix requires editing the vendored QuickJS source (`crates/cleat-js-plugin/vendor/**`, which is Not edited here) may be reported as a PR-body finding instead of fixed or recorded LOUD. A plugin-native difference outside the vendored source is not under that exception: it is fixed (a small local fix with its test, red-before) or recorded as a loud row; if neither can be done within the budget it is escalated (category E) and the PR is not opened.
- A wrapper or guard for a difference must preserve the original call for every input it cannot classify as mismatched: it may match only inputs with a demonstrated or reasoned mismatch, and its controls include agreeing inputs inside the proposed class. If no such predicate exists, ship no wrapper (class E or LOUD as above).
- The coverage list is explicit and not claimed complete.

## Safety

- Shared machine; no prune or `go clean -cache`/`-modcache`; never touch the dogfood box or others' containers; never read, print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` absent before heavy work.

## Review phases

**Review phases read and think; they run nothing.** A reviewer checks the case list is systematic, each difference is fixed or loudly recorded, and the CI gate really runs the sweep.

## Other

- **`Refs #4184`, `Refs #4185`** on their own lines. READY, not a draft.
- The body carries: case list; differences; CI; Deviations (or "none"); Not done.
- **Time:** 240-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: a fragment if observable TypeScript behaviour changes, else `no-changelog: <reason>`.
