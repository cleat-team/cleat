cleat#5039 Delete the stub-tier spike tree and its EXEMPT word after #5024

Issue cleat#5039 (read in full): PR #5024 merged spike/stub-tier/, the suite hook tests/contractsuite/stub_tier_test.go and its three call sites, and one EXEMPT word in scripts/check-ci-package-coverage.sh; the spike's findings document stays. Remove spike/stub-tier/, the stub hook and its call sites, and the spike's EXEMPT word; keep docs/design/stub-tier-findings.md and the conformance/contract suite otherwise intact. Run scripts/check-ci-package-coverage.sh and the contract suite tests; show the coverage script passes without the EXEMPT word. Record any remaining reference to the spike tree.

## Acceptance
- `Refs #5039` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy (likely a `no-changelog:` line with reason); trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
