# Contract: cleat#3552 S4b — AdoptRecoveryKey and ErrRecoveryKeyLapsed

The base is current `develop` (includes S1, S2, S3, S4, S4a, S5a, S5b, S5p, S5s, S7). The PR targets `develop`. Slice S4b of `docs/design/tenant-provisioning-api.md` §3 (Q3), §9 D-B and §10 is the specification; re-read the current tree and the design's S4b bullets.

## Scope

Deliver S4b only:
- `AdoptRecoveryKey` and `ErrRecoveryKeyLapsed` on the backendkit Provisioner, per §3/§10 S4b: store the recovery key first as a `Recovery` `Current` behind the step-1 retry fence (`Consumed`, `RetiringRecovery`, and the install gate's two probes: every named key dead, `rk` live), then `RotateKey` from it.
- Own the two new `KeyRecord` fields `RetiringRecovery` and `Consumed` (and units/docs per the design); set the flag at `RotateKey` step 5.
- One helper that applies the record's rule for every CAS in the package: a next record that clears a `Retiring` with `RetiringRecovery` set appends that id to `Consumed`; every other CAS copies `Consumed`. Cover RotateKey step 6, S3's whole-record replacement and the adoption's install with it.
- Done when the tests against a fake worker (models the recovery route's guard: refused while any key is live; the 15-minute lapse on a fake clock) and the in-memory store show cases **(9a), (9b), (9c), (9d), (9e), (9f), (9g), (9h), (9i), (9j), (9k), (9l), (9m), (9n), (9o)** as specified in §10 S4b, with the mutations listed there (skip cleanup when Current is a recovery key; mint before storing the recovery key; each fence mutation: delete guard (a)/the Consumed row; append to Consumed only at step 6; narrow (b) to Current only; etc.) each red on the named assertion/sentinel and request count, and green restored.

## Files

- `cleat/backendkit/` (key record + store helpers, provisioner handshake/rotation/adoption files, new adoption tests, fake worker + in-memory store extensions), `changelog.d/3552-s4b-*.md`, docs if the design names them.
- **Not:** S5k (drop-checked / ExpectAudit / incarnation), S2b (role from create route), tenant API routes, unrelated key-management methods.

## Tests and safety

- Go tests for `cleat/backendkit` (and any package touched) with the repo's Go toolchain; run the new tests plus the existing backendkit suite. Record each new assertion's red-before and the design's mutations per CLAUDE.md rule 6; report unrun mutations UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; never print/copy credentials.
- Reviewers read: record fields and rule helper, step-5 flag and step-6 helper use, the install gate's two probes, retry-fence semantics and the named cases/mutations against §3/§10.

## Other

- `Refs #3552` on its own line; READY PR; body with case/mutation matrix, Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
