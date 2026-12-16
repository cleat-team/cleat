cleat#4647 S3: listing by published state key (order_by=state.<key>)

## Why this task exists

Slice S3 of `docs/design/order-by-state-key.md` §6 and §2/§5.8. S1a, S1b and S1c provide declarations, projection and the three stores; `order_by=state.<key>` is still a 400. S3 implements the listing: parse, 400s, routing, two arms with refill, cursor v2, sharded order, reselection, marker rule and docs.

## For this task (design §2, §5.8, §6 S3)

Implement the design's S3 row exactly: parse, the 400s, routing, resolver, two arms with refill, `ListSortValue`, cursor v2 with its decode rules, key binding and route-first precedence, final-page hydration under `MaxStateBytes`, the sharded comparator and per-shard limit, the marker rule, the sharded eligibility check (per-shard catalog read for the byte-equivalent collation and definition comparison, 422 `ErrStateOrderShardNotEligible`, operator DDL and its docs; §2), the `(sort value, id, shard name)` order with cursor `sh`, the reselection rule with `ErrListReselectExhausted` mapped to 503 with `Retry-After: 1`, global selection before hydration on a sharded store ( §5.8), and the reference docs the design names (`find-a-run.md`, `design-an-application-on-cleat.md`, Python SDK docstring). Done when the §6 S3 acceptance list is green: the §5.8 measurements incl. sparse multi-page traversal; guarantee tests incl. the sharded `(shard, id)` carve-out; refill race (KP: `limit−k`); one test per cursor decode rule incl. `sh` missing on sharded, `sh` present on single store and unknown `sh` (KP: today's v1-only decoder), key-binding case (valid-hash v2 token with another `k` -> `errCursorMalformed`), malformed-token-on-sealed-route (422); byte-budget cases (a)-(d) of §5.8; §2 sharded tests (a)-(f) incl. uppercase-hex id, weaker same-named constraint, two shards holding one id in both directions and numeric-collation refusal; both reselection tests (delete between selection and read; repeated -> 503, KP: drop lost row silently) and deletion+sealing interleaving (422, no rows, no cursor; KP: marker read only before reselection -> page returned); 422 precedence cases (ineligible shard vs sealed 422, marker 503, malformed cursor); hidden-only 400; redact 400 with no header; PG mixed-worker 422 (KP: marker check removed -> 200); marker read error -> 503 (KP: error read as false -> 200); MySQL and SQL Server listings with a store that does not implement the interface -> 200, a fake that implements it and errors -> 503; single-store id parity.

Files: per design §6 S3 — `engine/` store interfaces/listing/cursor, `cmd/cleat-worker/` routes/handlers, SDK docstrings, reference docs, tests, `scripts/skip-ledger.d/` fragments, `changelog.d/4647-s3-*.md`. Not: S4 sealed window, S1/S2 migrations, `docs/design/order-by-state-key.md`.

## Acceptance

- `Refs #4647` on its own line; READY PR; per-dialect tests with only that DSN and skips read; skip-ledger fragments; each new assertion red-before; unrun mutations UNMEASURED with reason; PR body with case matrix, Deviations (or none), Not done; changelog fragment.
- CONTRACT.md is binding.
