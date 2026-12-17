cleat#5088 3552 S7 follow-up: commit or replace the s7_claim_share_probe_test.go PostgreSQL measurement probe

Issue cleat#5088 (read in full), follow-up from PR #5086: the PostgreSQL before/after measurement was produced by a task-local probe s7_claim_share_probe_test.go (TestS7ClaimSharePostgres under the tenantscale build tag) that is not committed; the documented command selects no test on a clean checkout. Decide and do one: commit the probe under //go:build tenantscale in cmd/cleat-worker so the measurement is reproducible from the tree (re-running it and recording the result), or re-run the measurement with a committed probe and record the result; correct the reproduction record so the command works from a clean checkout. Keep the tenantscale build tag; run the probe or record UNMEASURED with reason.

## Acceptance
- `Refs #5088` on its own line; READY PR; body with summary, verification (re-run output or committed probe evidence), Deviations (or none), Not done; changelog per repo policy (test-only likely a `no-changelog:` line); skip-ledger fragments for any skipping test; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
