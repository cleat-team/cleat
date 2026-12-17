# Contract: cleat#5088 - commit or replace the S7 PostgreSQL measurement probe

The base is current `develop`. The PR targets `develop`. Read issue cleat#5088, PR #5086's record and the `tenantscale` build-tag tests under `cmd/cleat-worker/` before planning.

## Scope

- Commit the S7 claim-share probe under `//go:build tenantscale` in `cmd/cleat-worker` (so `go test -tags tenantscale ./cmd/cleat-worker -run '^TestS7ClaimSharePostgres$'` works from a clean checkout) and run/record it, or re-run the measurement with a committed probe and record the result; fix the reproduction text.
- **Not:** changing the S7 claim share behaviour.

## Files

`cmd/cleat-worker/s7_claim_share_probe_test.go` (or the committed probe file name), `scripts/skip-ledger.d/*.tsv` if the probe skips without a DSN, `changelog.d/5088-*.md` or a `no-changelog:` line per repo policy.

## Tests and safety

- Run the probe with a local PostgreSQL if available and record the result; else record UNMEASURED with the reason. Do not leave a skipping test without its skip-ledger line. No `$RANDOM`.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.
- No `$RANDOM`, no live internet; if any test skips, read the skips per dialect and add the `scripts/skip-ledger.d/*.tsv` fragment. Before the first push run the tree-scanning guards the repo names (they catch testdata fixtures, t.Skip and doc claims that targeted tests miss).
## Other

- `Refs #5088` on its own line; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
