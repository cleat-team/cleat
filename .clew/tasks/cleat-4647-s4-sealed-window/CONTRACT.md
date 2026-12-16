# Contract: cleat#4647 S4 — sealed PostgreSQL single-store window

The base is current `develop` (includes S1a/S1b/S1c/S3). The PR targets `develop`. Slice S4 of `docs/design/order-by-state-key.md` §5.9 and §6 (plus §2's reselection rule where §5.9 cites it) is the specification; re-read the current tree.

## Scope

Deliver S4 only:
- Route/window condition: `filter.HasQueryStateCondition() || filter.OrderState != ""` after the route's pagination check; never for `marked && !localSeals`; disabled window keeps today's 422; sharded store answers 422 naming encryption.
- `SearchQueryStateWindow`: accepts no state condition when `OrderState` is set and accepts `OrderAsc`; still refuses a cursor and asc for `created_at`.
- Candidates: newest `window` runs by `workflowListOrder(desc)` under non-state filters, whatever the requested direction; select `def_name`, `def_version`, `id_rank` via `row_number() OVER (ORDER BY c.id)`.
- Declaration set from `(def_name, def_version)` whose `sortable_state_keys` contains the key (`? = ANY(…)`).
- Extraction: `decryptPayloadJSON` -> new `openQueryStateRaw` -> `map[string]json.RawMessage` -> `extractStateSortValue`: JSON string -> UTF-8 cut to 512 bytes with trailing 0x00 stripped; null/other/missing absent; non-declaring version absent; a run id over 1,024 bytes absent. Unreadable state counts in `Unreadable` and is excluded.
- Optional state filter `holdsEveryCondition` (only with state conditions).
- Sort absent-last by `bytes.Compare`, then `id_rank` in direction; then `pageBounds(offset, limit)`; no Go comparison of id strings.
- Hydration keeps page order (`id -> position` map), sets `ListSortValue`, `MaxStateBytes` on the paged ids only.
- Headers as today; `X-Total-Count` = matched including absent; no cursor.
- Reselection rule of §2 on the window; a marked, locally sealing worker returns 200 for a window page (also after a hydration reselection) — KPs as listed in §5.9.
- Done when the §5.9 S4 test list is green: order-only both directions; order+filter; mixed versions; string/10/null/object/missing; >512-byte value and two sharing a 600-byte prefix; `"a\u0000"` vs `"a"` tie; hydration order; §5.8 byte-budget cases; disabled window 422; asc created_at refused; sharded 422; offset 2/2 == positions 3-4 of 0/4; cursor 400; id parity on a non-C collation database (fails, not skips, if it cannot create one) with ids `a-1`, `B-1`, `b-2` and a present 1,025-byte id inserted with SQL: window order equals S3 traversal both directions and the long id is in the absent tail (KPs: Go tie by a.ID < b.ID; id rule dropped); marked locally sealing worker 200 (KP: true-marker 422 applied to window -> 422).

## Files

- Per design §6 S4: `engine/` window/listing/sort code + tests, `cmd/cleat-worker/` server route/window condition + tests, `scripts/skip-ledger.d/*.tsv` fragments, `changelog.d/4647-s4-*.md`, docs the design names.
- **Not:** S3 listing changes beyond S4's needs, sharded window, MySQL/SQL Server sealed window, S1/S2 migrations, `docs/design/order-by-state-key.md`.

## Tests and safety

- Run PostgreSQL-gated tests per dialect with only that DSN (plus SQL Server/MySQL listings where S4's absence matters); read skips; add skip-ledger fragments for every skipping test. Record each new assertion's red-before and the §5.9 KPs; report unrun mutations UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback PostgreSQL containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: route/validity conditions, candidate/id_rank and declaration set, extraction rules (types, cuts, NUL, long id), sort/tie/id parity, hydration order/budget, reselection/marker rule, and that sharded/other dialects stay refused.

## Other

- `Refs #4647` on its own line; READY PR; body with case/KP matrix, Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
