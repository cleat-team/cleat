# Contract: cleat#4647 S3 — listing by published state key

The base is current `develop` (includes S1a, S1b, S1c). The PR targets `develop`. Slice S3 of `docs/design/order-by-state-key.md` §2, §5.8 and §6 is the specification; re-read the current tree.

## Scope

Deliver S3 only per the design's S3 row: parse, 400s, routing, resolver, two arms with refill, `ListSortValue`, cursor v2 decode rules, key binding and route-first precedence, final-page hydration under `MaxStateBytes`, sharded comparator and per-shard limit, marker rule, sharded eligibility check (`ErrStateOrderShardNotEligible` 422, operator DDL + docs), `(sort value, id, shard name)` order with cursor `sh`, reselection rule (`ErrListReselectExhausted` -> 503 `Retry-After: 1`), global selection before hydration on sharded stores, docs named in the row. Done when the S3 acceptance tests/KPs in §6 are green (including refill race, decode rules, byte-budget cases (a)-(d), sharded tests (a)-(f), reselection/deletion+sealing interleavings, 422 precedence, hidden-only and redact 400s, PG mixed-worker 422, marker-error 503, non-interface stores, single-store id parity). `order_by=state.<key>` remains refused only where §2 says.

## Files

- Per design §6 S3: `engine/` interfaces/store queries/listing/cursor code and tests, `cmd/cleat-worker/` routes/handlers/tests, SDK docstring, `docs/reference/find-a-run.md`, `docs/design/design-an-application-on-cleat.md` (or exact paths the design names), `scripts/skip-ledger.d/` fragments, `changelog.d/4647-s3-*.md`.
- **Not:** S4 sealed single-store window, S1/S2 migrations or declaration changes, `docs/design/order-by-state-key.md`.

## Tests and safety

- Run dialect-gated tests per dialect with only that DSN; read skips; add skip-ledger fragments; each assertion has its red-before and mutations listed; report unrun mutations UNMEASURED with reason.
- Shared machine: no cache clean/prune, never delete files not created here, ephemeral loopback DBs on unused ports removed on exit, never print/copy credentials.
- Reviewers read: cursor v2 decode/key binding, route-first precedence and 422 precedence, two arms/refill/byte budgets, sharded comparator/eligibility/order and `sh`, reselection rule and marker rule, and that S4/sealed window is absent.

## Other

- `Refs #4647` on its own line; READY PR; body with case/KP matrix, Deviations (or none), Not done; changelog fragment. Commits end with trailers contiguous and last; merge is by the agent.
