# Contract: cleat#5039 - delete the stub-tier spike tree and its EXEMPT word

The base is current `develop`. The PR targets `develop`. Read issue cleat#5039, `docs/design/stub-tier-findings.md` ("Fate" paragraph), `spike/stub-tier/`, `tests/contractsuite/stub_tier_test.go` and its callers, and `scripts/check-ci-package-coverage.sh` before planning.

## Scope

- Delete `spike/stub-tier/`, the stub-tier hook in `tests/contractsuite/` and its three call sites, and the spike's EXEMPT word in `scripts/check-ci-package-coverage.sh`.
- Keep `docs/design/stub-tier-findings.md` and the rest of the contract suite.
- **Not:** other stub-tier issues, changing the findings document.

## Files

`spike/stub-tier/`, `tests/contractsuite/stub_tier_test.go` and its call sites, `scripts/check-ci-package-coverage.sh`, `changelog.d/5039-*.md` or a `no-changelog:` line per repo policy.

## Tests and safety

- Run `scripts/check-ci-package-coverage.sh` and the contract suite tests before/after; record the EXEMPT word is gone and no test or script still names the spike tree. No `$RANDOM`.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.
- No `$RANDOM`, no live internet; if any test skips, read the skips per dialect and add the `scripts/skip-ledger.d/*.tsv` fragment. Before the first push run the tree-scanning guards the repo names (they catch testdata fixtures, t.Skip and doc claims that targeted tests miss).
## Other

- `Refs #5039` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
