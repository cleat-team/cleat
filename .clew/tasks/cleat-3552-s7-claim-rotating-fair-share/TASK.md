cleat#3552 S7: work-conserving share in claimRotating, with before/after measurement

## Why this task exists

Slice S7 of `docs/design/tenant-provisioning-api.md` §7 (Q6 Fairness at scale) and §10. With the defaults, the rotating claim gives one bursting tenant among many idle tenants at most `share` (1) claim per visit and does not redistribute unused share. S7 makes the share work-conserving inside a tick for that case, worker-local and unweighted, and measures it before and after.

## For this task (design §7 recommendation, §10 S7)

- Implement the work-conserving share in `claimRotating` (`cmd/cleat-worker/rotating_claim.go`): after the visit loop, give remaining capacity to tenants that returned their full share this tick (one extra bounded round); worker-local, unweighted, adds statements only when work exists; keep per-visit share semantics and bounds; no weighting, no shared counters, no new tables.
- Done when a before/after measurement of one bursting tenant among N idle tenants is recorded: the bursting tenant's claims per tick/pass with the old share and with the work-conserving share, N stated, on the design's measured setup; include the method and raw numbers (and where run). Smoke-unit tests cover the redistribution, no-work case, capacity exhaustion and bounded extra round.

Files: `cmd/cleat-worker/rotating_claim.go` and tests, `docs/design/tenant-provisioning-api.md` untouched (the PR body carries the measurement; if a measured note exists add under docs/benchmarks or docs/design only as the design says — otherwise PR body only), `changelog.d/3552-s7-*.md`. Not: the Python/other slices S3/S4/S4a/S5*, `engine/sharded_store.go` rotation semantics, `docs/design/tenant-provisioning-api.md` edits.

## Acceptance

- `Refs #3552` on its own line; READY PR; targeted tests and tree-scanning guards green; red-before for the redistribution and bounded round; PR body with the before/after measurement numbers, N, method, and Deviations (or none)/Not done; changelog fragment.
- CONTRACT.md is binding.
