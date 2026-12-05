---
section: upgrade
---
- **A workflow's `record_event` writes the audit log's `domain` chain, and a read that does not select it
  stops returning those events (cleat#4543).** This is slice S3, the release that changes what a read
  returns. `GET /audit/events` with `path=`, `user_id=` or no filter reads the `access` chain only; add
  `stream=domain`, or use `run_id=` or `method=workflow:record_event` (both imply it), to read workflow
  events written after this release. `GET /audit/export` also stays one chain per call and defaults to
  `access`, so a default export no longer contains post-split workflow rows: pass `stream=domain` (or use
  `cleatctl audit export`, which writes both chains by default). Events written before this release stay in
  the `access` chain and are still returned as the last phases of a domain read, so a run that straddles the
  split reads whole. `record_event` also fills the `run_id` column, which the row hash does not cover, so a
  verifier cannot detect a change to it. Retention is per chain: `domain_retention_days` (default 90,
  independently of `retention_days`) now governs workflow events, so lowering only `retention_days` leaves
  them on the 90-day window. **Stop every older worker before upgrading:** a pre-S3 binary's retry check is
  stream-specific (`AND stream = $3`), so a step it replays whose event an S3 worker already recorded in
  `domain` is not found in `access`, and its INSERT collides on the event id -- `record_event` fails on that
  worker. (A pre-S1 binary carries the separate hazard S1's own fragment names: it cannot use the widened
  per-stream head key.)
