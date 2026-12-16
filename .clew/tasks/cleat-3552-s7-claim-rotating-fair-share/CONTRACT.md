# Contract: cleat#3552 S7 — work-conserving share in claimRotating

The base is current `develop`. The PR targets `develop`. Slice S7 of `docs/design/tenant-provisioning-api.md` §7 and §10; the recommendation is the specification.

## Requirement

- Change `claimRotating` so unused per-visit share is redistributed inside a tick: after the visit loop, give remaining capacity to tenants that returned their full share this tick, in one extra bounded round. Worker-local, unweighted, adds statements only when work exists; no shared counters, no new tables, no weighting.
- Keep existing bounds and claim behaviour otherwise: limit ≤ 20 and ≤ free slots minus sticky claims; tenant with no store open still advances the cursor; a tick that fills the batch early stops early as before.
- Record a before/after measurement of one bursting tenant among N idle tenants (N stated), with the method, raw numbers and where run. The design's idle-pass measurements are the baseline context; this measurement is the slice's own.

## Files

- `cmd/cleat-worker/rotating_claim.go` and focused tests, `changelog.d/3552-s7-*.md`; measurement in the PR body (or a small measured note under docs if the design says).
- **Not:** `docs/design/tenant-provisioning-api.md`, other 3552 slices, shared rotation state across workers.

## Tests

- Unit/smoke tests for distribution of remaining capacity to full-share tenants, no-work (no extra statements), exhausted capacity, bounded extra round, and existing cursor/batch-stop behaviour preserved; each new assertion has its red-before. Run affected suites, tree-scanning guards, `git diff --check`.

## Other

- `Refs #3552` on its own line; READY PR; body with before/after measurement numbers, N, method, Deviations (or none), Not done; changelog fragment. Commits end with trailers contiguous and last; merge is by the agent.
