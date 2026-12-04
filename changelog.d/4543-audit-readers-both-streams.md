---
section: upgrade
---
- **The audit log's read side learned that a tenant has two chains (cleat#4543, slice S2 part A).** `GET /audit/events`, `GET /audit/export` and `GET /audit/verify` now take a `stream=access|domain` parameter, and each chain has its own retention window: the new plugin config key `domain_retention_days` (default 90) governs the domain chain, `retention_days` the access chain. No production code writes a domain row until the next slice, so with nothing in the domain chain every read still returns what it returned before.
  - `GET /audit/verify` with no `stream=` now verifies **both** chains and answers `{"ok": bool, "chains": {"access": <report>, "domain": <report>}}`. With `stream=access|domain` it answers the previous shape **plus a `stream` field**. A consumer that read the old no-parameter body should read `chains.access` instead, or pass `stream=access` to keep the old shape.
  - The export's `checkpoint` record gains a `stream` field naming the chain it is a checkpoint of. An export is one chain per call, `access` by default.
  - A cursor issued before this change carries no stream and reads as `access`; it is refused (a `400`) on a read that now resolves to `domain`. Start again without a cursor.
