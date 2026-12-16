# Find a run by a value it published

"Which run is for order 123?" has a one-line answer once the workflow has published
`order_id`:

```bash
curl "http://localhost:8080/api/workflows?state.order_id=123"
```

The response is the usual workflow listing (a bare array, with the total in the
`X-Total-Count` header), narrowed to the runs whose published state contains that pair.

## Publish the value

A workflow publishes with `SetQueryState`, as described under *Query state* in
[Common patterns](common-patterns.md#query-state):

```go
h.SetQueryState("order_id", orderID)
```

**The search sees what the run had published when its last segment ended.** State is
written to the database when a run suspends (a sleep, a signal wait, a retry) or
finishes or fails, not at the instant `SetQueryState` runs. A run in the middle of a
long segment is found by what it published at the segment before.

## What the filter does

| | |
|---|---|
| **Match** | Exact. Key and value are both compared as written, so `ORDER_ID` is not `order_id` and `Open` is not `open`, on every database. |
| **Several pairs** | `?state.order_id=123&state.status=open` selects runs that published **both**. At most **4** conditions in all, counting the operators below; a fifth is a `400`. |
| **A repeated key** | `?state.a=1&state.a=2` is a `400`, because no run can satisfy both. |
| **An empty value** | `?state.status=` selects runs that published an empty status. A run that published no `status` at all is not selected. |
| **A bare `state=`** | A `400`: the parameter needs a key, `state.<key>=<value>`. |
| **Other filters** | They compose: `?state.order_id=123&status=ready&def_name=process-order`. |
| **Scope** | Your tenant only. On PostgreSQL the statement names the tenant itself, so this holds even on a connection that bypasses row-level security; SQL Server applies its policy to every connection, and MySQL keeps each tenant in its own database. |
| **Paging** | `limit` and `offset` work as on the plain listing, and `X-Total-Count` counts the filtered set. To walk a listing that is changing, [page by cursor](#order-oldest-first-and-page-by-cursor) instead. |

The dashboard's **Workflows** page has a box for the same thing: type `order_id=123`,
press Enter or **Search**, and **Clear** to go back. A value may contain `=`; spaces
around the key and value are trimmed (use the API for a value with leading or trailing
spaces).

### Not equal, one of, none of

Three more forms select by what a run published, and they combine with `state.<key>` and
with each other:

| parameter | selects |
|---|---|
| `state_ne.<key>=<value>` | runs that did **not** publish that value for the key |
| `state_in.<key>=a&state_in.<key>=b` | runs that published the key with **any** of the values |
| `state_not_in.<key>=a&state_not_in.<key>=b` | runs whose value for the key is **none** of them |

```bash
# every open order that is not assigned to alice or bob
curl "http://localhost:8080/api/workflows?def_name=order&state.status=open&state_not_in.assignee=alice&state_not_in.assignee=bob"
```

**`state_ne` and `state_not_in` include a run that never published the key.** They are the
complement of `state.<key>` and `state_in.<key>`: a run is on one side or the other, so the
`X-Total-Count` of `state.status=open` and of `state_ne.status=open` add up to every run the
other filters select. That is the property to rely on, and it is why a run with no `status` at
all is in the `state_ne.status=open` answer. (On a deployment that seals payloads, a run whose
state would not open is on neither side: it is counted in `X-Query-State-Unreadable` and never
matched.)

**"Published, and different"** (the key is there, with some other value) is not one parameter.
Ask for the state and drop the runs without the key:

```bash
curl "http://localhost:8080/api/workflows?state_ne.status=open&include=state&state_keys=status"
# keep the items whose "state" has a "status"
```

or use `state_in.status=` over the values the key can hold.

- **A set has at least one value.** The Python client refuses an empty one (`ValueError`), and so
  does the store: an empty set read as "no condition" would be every run.
- **A set is a repeated parameter.** A comma in a value is part of the value: `state_in.note=a,b`
  is one value, `a,b`. A set holds at most **20** values; a 21st is a `400`.
- **`state_ne.<key>` takes one value.** Giving it twice is a `400` that says to use
  `state_not_in.<key>`.
- **A parameter that starts `state_` and is not one of these is a `400`**, not ignored
  (`state_nee.status=open` would otherwise be a wider answer read as a narrow one).
- **Exact, as `=` is.** Key and value are compared as written, case-sensitively, on every
  database. `state_in.status=Open` does not select `open`.
- **On PostgreSQL the index still helps `state_in`.** It is an OR of the containment test the
  index serves. `state_ne` and `state_not_in` are negations and read the rows, as an unindexed
  `state.<key>` does.
- **On a deployment that seals payloads** the operators are answered in the worker, over the
  same window and with the same headers as `state.<key>` (next sections). With the window off
  they are a `422`, as `state.<key>` is.

### Get each run's state in the same request

`include=state` puts what each run published in its `state` field, so a page of a list is one
request instead of one more per run:

```bash
curl "http://localhost:8080/api/workflows?def_name=order&include=state&limit=50"
curl "http://localhost:8080/api/workflows?def_name=order&state_keys=status,assignee"   # only these keys
```

```json
[{"id": "…", "status": "ready", "state": {"status": "open", "assignee": "alice"}, …}]
```

- It is the state the filters see: **what the run had published when its last segment ended**,
  the same as `GET /api/workflows/{id}/query` answers for that run. A page of 50 is one request,
  not 51.
- `state_keys` takes a comma-separated list (a published key is only ever
  `[a-zA-Z0-9._-]`, so a comma cannot be part of one) and can be given more than once; at most
  50 keys. It implies `include=state`. A key the run did not publish is absent from its `state`,
  not present and empty.
- A run that published nothing has **no `state` field**. A run whose stored state could not be
  read (a sealed value whose key is gone) has `"state_unreadable": true` instead, so "published
  nothing" and "could not read" are told apart.
- Without `include` or `state_keys` the response is exactly what it was: no `state` field.
- `redact=true` redacts each value as `GET …/query?redact=true` does, and leaves the key alone.
- **The count does not change.** `X-Total-Count` is over the same filter.

**A page of state has a size limit: 16 MiB in all, keys and values.** Nothing bounds one run's
state to less than a single value (2 MiB by default), so a page of 1,000 runs could be gigabytes.
Over the limit the answer is a **`422`** that says how many runs it had read and to ask for fewer
runs with `limit`, or fewer keys with `state_keys`. It is never a short page. The worker stops
reading at the run that passes the limit, so the rest of the page is not loaded first. The limit is
fixed; it is not a flag.

### Read state at least as new as one you have seen

A run's published state moves as its workflow runs, and a reader that has seen one answer sometimes needs the
next one to be no older. Every run carries a **`state_version`**: a number that goes up by one each time a write
changes what the run published, starting at `0` for a run that has published nothing (but see the note on sealed deployments below, where that is not so). It is on:

- `GET /api/workflows/{id}` (the run), as `state_version`;
- `GET /api/workflows/{id}/query`, in the body and in the `X-State-Version` header, for the single-key and the
  all-keys forms;
- each item of `GET /api/workflows?include=state` (or `state_keys`), beside its `state`. A list that asked for no
  state carries no version, so an existing response is unchanged.

To read a state at least as new as one you have already seen, pass the version back:

```bash
curl "http://localhost:8080/api/workflows/$ID/query?min_state_version=3"             # waits up to 5 s
curl "http://localhost:8080/api/workflows/$ID/query?min_state_version=3&wait_ms=500" # waits up to 0.5 s
curl "http://localhost:8080/api/workflows/$ID?min_state_version=3&wait_ms=0"         # reads once, never waits
```

- **`wait_ms`** is how long the worker waits: default 5000, at most 30000 (more is a `400`), and `0` reads once.
- **It answers as soon as the version is reached**, not when the wait ends. The worker checks the run's row every 10 ms
  at first, backing off to every 100 ms.
- **`409` with `detail: state_version_not_reached`** means the wait ended with the run still below the version and
  still able to publish: ask again. The body carries the `state_version` the run is at.
- **`409` with `detail: state_version_unreachable`** means the run has finished (done, failed, dead-lettered,
  terminated or cancelled) below that version, so no write can follow and asking again will never help. This answer
  is immediate; it does not wait out the bound. A run that is still running its defers (`terminating`) can still write,
  and is waited on.
- **`429` with `detail: state_version_waiters_exceeded` and `Retry-After: 1`** means this worker is already holding as
  many waits as it allows (256). It says nothing about the run. The limit is a constant, not a flag.
- **`404`** is a run that does not exist; a malformed number is a `400`.

**What the number promises, and what it does not.** It never goes down. A version at or above `n` means the state you read
is at least as new as the state that had version `n`. The worker reads the version *before* the state it reports beside it,
so the state can be newer than the version, never older. It says nothing about gaps, and two equal versions are not a claim
that two reads saw equal state (a write that stores the same value does not move it). It is per run: a run continued as new
is a new run with its own version, starting at `0`. It is not a cursor across runs, and a list cannot wait on one.

**On a PostgreSQL deployment that seals payloads (`--encrypt-sensitive-payloads`), the version moves on every write that stores
state, whether or not the state changed.** Each write seals the state afresh with a random nonce, so the database cannot tell a
repeated state from a new one, and the version then counts writes and not changes. Three sentences above read differently there:
a write of the same state moves the version (every end of a segment writes the state, so the version rises at each one even if
nothing was published); a run that published `{}` reads `1`, not `0`; and the upgrade that added the column set `1` on every run
holding sealed state, whatever it held. What stays true is the part a wait needs: the version never goes down, and
`min_state_version=n` still means "at least as new as version `n`", in the safe direction, because the version can only run ahead
of the content. **Do not read "the version changed" as "the state changed" on such a deployment.** MySQL and SQL Server do not
seal query state and compare the stored values, so on them the rules above hold as written.

The Go client reads it with `GetWorkflowStateVersioned` (the refusals are `ErrStateVersionNotReached` and
`ErrStateVersionUnreachable`) and the Python client with `query_with_version(run_id, min_state_version=…, wait_ms=…)`
(branch on `CleatAPIError.detail`).

PostgreSQL, MySQL and SQL Server answer the same questions the same way. Only
PostgreSQL has a documented index for it, below, and only PostgreSQL can seal the state
(next section).

### Order oldest first, and page by cursor

A listing is newest first. Two parameters change that, and a third pages without the shift an
`offset` has:

| parameter | |
|---|---|
| `order_by=created_at` | The default order. Naming it asks for a cursor in the response (below). |
| `direction=asc` or `desc` | `desc` (newest first) is the default; `asc` is oldest first. Runs created at the same instant are ordered by id in the same direction, so the order is total and the second half of a tie is never skipped. Anything else is a `400`. |
| `cursor=<X-Next-Cursor>` | The page after the one that sent it. |

```bash
# the oldest 100 runs of a definition, then the next 100, until there is no cursor
curl -si "http://localhost:8080/api/workflows?def_name=order&order_by=created_at&direction=asc&limit=100"
#   X-Next-Cursor: eyJ2IjoxLCJ0IjoiMjAyNi0xMS0z…
curl -s  "http://localhost:8080/api/workflows?def_name=order&order_by=created_at&direction=asc&limit=100&cursor=eyJ2IjoxLCJ0Ijoi…"
```

- **A cursor is a position, not a count.** It is the creation time and id of the last run on the
  page. A run that arrives at the front of the listing while you are paging does not move the page
  after it, where an `offset` page would repeat a run or skip one. `X-Total-Count` is still the total
  of the filter, not what is left.
- **`X-Next-Cursor` is sent on a page as long as `limit`**, when the request named an order,
  a direction or a cursor. A shorter page is the last one and carries none. A last page of exactly
  `limit` runs carries a cursor whose page is empty; that is how it says there are no more.
- **A cursor belongs to one listing.** Use it with the same filters and the same `direction`, as the
  same caller. `limit`, `include`, `state_keys` and `redact` may change between pages. A cursor
  with another filter or direction, or another tenant's, is a `400` that says so; so is a cursor
  with an `offset`, and so is one the worker did not issue. Treat it as opaque: it is not a format to
  build by hand or to keep across versions.
- **A state filter on a deployment that seals payloads**, with the default `created_at` order,
  searches a window of recent runs, newest first, paged by `offset`.
  `direction=asc` and `cursor` are a `422` there, because "oldest first" and "after this run" would
  only be true of the window. [State filter window](#a-deployment-that-seals-payloads-is-searched-in-the-worker-over-a-window).

### Order by a published state key

Use `order_by=state.<key>` to order the filtered listing by a published string. Declare
the key on a workflow version at deploy time with `--sortable-state-key`. Keys are 1–64
ASCII letters, digits, periods, underscores, or hyphens. At least one
visible version in the listing's definition scope must declare the key. A missing
declaration, including one found only on an internal definition, returns HTTP 400.

Values compare by their first 512 UTF-8 bytes, with trailing zero bytes removed after
truncation. Numeric-looking strings sort lexicographically. Use zero padding for numeric
order. Missing and non-string values, runs of versions that did not declare the key,
and runs with IDs over 1,024 bytes sort in the absent tail in both directions. An empty string is a present value. Run ID breaks ties in the requested direction. Sharded
listings then break ties by shard name in that direction.

On unsealed deployments, follow `X-Next-Cursor` with the same order, filters, and direction.
The cursor route refuses positive offsets. State ordering also refuses `redact=true`.
Treat the cursor as opaque and handle it as published data, since it contains sort bytes. A completed cursor traversal returns each continuously matching
run with a stable sort value or stable absence exactly once. On shards the identity is
`(shard, id)`. Changes to the value, absence, or filter membership can cause a run to repeat
or be missed. A run created during a traversal may appear. Each SQL statement reads at its
own time. Counts cover the filters before paging.

The page's state budget applies after selecting the winners, across all shards. A 422
for the budget carries no next cursor. If selected runs keep disappearing during the final
read, the worker returns 503 with `Retry-After: 1`.

A worker sealing locally on a single PostgreSQL store can order by state over the newest
`--query-state-search-window` runs matching the non-state filters. It applies any state
filters and sorts those candidates before applying `offset` and `limit`. Both sort
directions use the same newest window. Use offsets here and omit the cursor. The response
includes the usual window headers, and `X-Total-Count` counts readable matches in the
window, including runs whose sort value is absent. The window returns no next cursor.
A disabled window, a sharded sealing deployment, or a worker serving a marked database
without local sealing returns 422. The worker remembers a positive encryption marker.
Restart it after an operator resets the marker as part of a supported recovery.

In Python, `list_page` takes `order_by`, `direction` and `cursor` and returns `.runs`, `.total` and
`.next_cursor`; `list` is unchanged.

#### Enable state ordering across PostgreSQL shards

On every active shard, the two ordering columns must explicitly use the built-in `C`
or `POSIX` collation. The instance table also needs the validated, enforced check below.
If a prerequisite is missing, the worker reports the shard and returns 422.

Plan a maintenance window and inventory the dependent indexes and foreign keys. Stop writes
and validate the DDL on a copy with the same schema and dependencies. On the shipped
schema, PostgreSQL rebuilds collation-dependent indexes and reparses the dependent
foreign keys during the type changes. Allow for exclusive locks, rebuild time and space.
For custom dependencies that block these changes, capture their definitions, remove them
within the maintenance transaction, and recreate and validate them before resuming writes.

```sql
BEGIN;
ALTER TABLE workflow_instances ALTER COLUMN id TYPE text COLLATE pg_catalog."C";
ALTER TABLE workflow_state_sort ALTER COLUMN run_id TYPE text COLLATE pg_catalog."C";
COMMIT;

ALTER TABLE workflow_instances
  ADD CONSTRAINT workflow_instances_id_shape_v1
  CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(\.c[0-9]+\.[0-9a-f]{12})?$')
  NOT VALID;
ALTER TABLE workflow_instances VALIDATE CONSTRAINT workflow_instances_id_shape_v1;
```

Adding the check takes an exclusive lock and constrains new writes. Validation scans the
existing rows under a SHARE UPDATE EXCLUSIVE lock. If legacy IDs fail validation, identify
them with the same predicate and arrange supported retention or a migration of the affected
runs and references before retrying validation. Created-at ties still use the lease column's
collation. State-order ties use the two explicitly collated columns.

### A deployment that seals payloads is searched in the worker, over a window

With `--encrypt-sensitive-payloads` the database holds `query_state` as ciphertext, and
a database cannot compare ciphertext to a value, so it cannot answer this filter. The
worker answers it instead: it decrypts the tenant's **most recent N runs** and matches
the pairs itself. N is `--query-state-search-window` (default **5,000**, at most
50,000; **0** turns the search off). The default and the ceiling are **extrapolated** from
measurements at 1,000 and 2,000 runs, not measured at those sizes; see below.

**This exposes nothing the API does not already.** `GET /api/workflows/{id}/query`
decrypts a run's published state in the worker for any caller who names the run; this
does the same for one tenant's recent runs at once, for the caller's own tenant, and
returns what the listing returns (the runs, redacted when `redact=true` is asked).

**It is a window, and the response says what it covered**, in headers, so the body stays
the array every caller already reads:

| header | meaning |
|---|---|
| `X-Total-Count` | matches **inside the window**, not in the tenant's history |
| `X-Query-State-Window` | the window the worker is configured with |
| `X-Query-State-Scanned` | runs it actually examined |
| `X-Query-State-Window-Exhausted` | `true` when the window was used up and **older runs were not examined** |
| `X-Query-State-Unreadable` | runs in the window whose published state would not open |

The one reading that matters: **no match with `Exhausted: false` means there is no such
run; no match with `Exhausted: true` means only that it is not among the most recent
runs.** The dashboard says which in words. To search further back, raise the flag; there
is no per-request override, so the cost of a request stays something the operator chose.

Runs the worker could not open (a key that is gone, a damaged value) are counted in
`X-Query-State-Unreadable` and never matched. Runs written before sealing was turned on
are plaintext and are searched like any other.

Measured 2026-11-13, PostgreSQL 16.14 over loopback, sealed runs: **5.9 ms for a window
of 1,000 and 8.7 ms for 2,000**, about 4 microseconds for each run more. The defaults
follow from that (roughly 20 ms at 5,000; roughly 200 ms at the 50,000 ceiling), but
those two are extrapolated, not measured, and a remote database adds a round trip, not
a per-run cost. A search does not use the index described below; it reads the window.

With the window switched off (`0`) the request fails with **`422`** naming both flags,
not an empty list that would read as "no such run". A **sharded** deployment that seals is
still refused with the `422` that names `--encrypt-sensitive-payloads`: a window of "the
most recent N runs" across shards is a merge this does not do. This is PostgreSQL only,
as the flag is.

### If you want exactly one run per key

When the question is "at most one run for this order, and give me that one",
a search is the wrong tool. Start the run with a **`concurrency_key`** and look it up
directly:

```bash
curl "http://localhost:8080/api/workflows?concurrency_key=order-123"
```

That needs no published state. **It also changes behaviour:** runs that share a
concurrency key are serialised, so it is the right choice only when you want one run at
a time per key, and the wrong one if you only wanted to be able to find several.

## What it costs, and the index you can add

By default the search is **unindexed**: the database reads your tenant's rows and tests
each one. That is deliberately the default, because the alternative taxes every
deployment, including those that never search.

Measured 2026-11-13, PostgreSQL 16.14 in a container on a laptop that other work was
also loading. These are the shape of the cost, not a promise about your hardware:

| | rows | time |
|---|---|---|
| unindexed, tenant-scoped `query_state @>` | 1,000,000 (250,000 for the tenant) | 75–95 ms warm; 415 ms the first time |
| with the index below | 200,000 | 0.02 ms for one key |

So at 250,000 runs for one tenant an unindexed search took under a tenth of a second
warm. Add the index only when you have **a very large table and search often**.

### Add it

```sql
-- DIRECT DATABASE CHANGE: this optional index changes the schema outside the migration chain.
-- There is no supported API or CLI to create this index.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_payloads_query_state
    ON workflow_payloads USING gin (query_state jsonb_path_ops);
```

- Run it as the **owner of the table** (the migration role), not the application
  role. `CONCURRENTLY` cannot run inside a transaction block.
- If cleat's tables live in a schema other than the default one, qualify the table:
  `ON <schema>.workflow_payloads`.
- If a `CONCURRENTLY` build is interrupted it leaves an `INVALID` index behind. Drop it
  and run the statement again.
- **Use that name.** If a later release ships this index in a migration, it will use the same name with `CREATE INDEX IF NOT EXISTS`, so an index you created is adopted, not duplicated or refused.
- The filter needs no change to use it: it is written as `query_state @> '{...}'::jsonb`,
  the containment form a GIN index serves, and not `query_state ->> 'key' = 'value'`,
  which none can.
  `TestAStateFilterUsesAnIndexAnOperatorAddsAndNeedsNoneToWork`
  (`engine/a_run_is_found_by_what_it_published_on_postgres_test.go`) runs `EXPLAIN` on the
  statement the store builds, with the index absent and then present, and fails if the
  index is not in the plan.

### What the index costs on writes

The same laptop, `pgbench`, 16 clients, 60 s per variant, two repetitions in opposite
orders, on a table shaped like `workflow_payloads` with its real indexes. One "lifecycle" is
one insert and five updates, three of which rewrite `query_state`. **That mix is a reading
of the write paths, not a production trace.**

| | no index | with the index |
|---|---|---|
| lifecycles per second | 1087 / 1158 | 963 / 852 (about 19% lower on average) |
| p99 latency per lifecycle | 59 / 66 ms | 74 / 113 ms |
| share of updates that are heap-only (HOT) | 98.4 / 98.6 % | **19.8 / 19.8 %** |
| dead tuples at the end | 4,266 / 88 | 194,654 / 205,236 |

The structural cost is the HOT share: with the index, four updates in five stop being
heap-only, which are exactly the ones that rewrite `query_state`. Expect more
autovacuum work. The p99.9 and maximum latencies were dominated by noise and are not quoted. Anything
beyond 16 clients, a long soak, tuned autovacuum, and encrypted runs were not measured.
**Measure on your own workload before relying on any of these numbers.**

### It does not interfere with cleat's own checks

Checked 2026-11-13, by reading what each check inspects:

- **Startup and `--migrate-only`** verify each migration's name and checksum against
  `schema_migrations`, and the checksum is of the migration *file*. They do not read the
  live indexes.
- **The schema comparison** (`migration/catalogdiff`) is run by tests, against databases
  they build themselves. It is not run against yours.
- **No later migration alters `workflow_payloads`.** Only `001_schema.sql` declares or
  alters it:

  ```bash
  grep -lE 'ALTER TABLE( ONLY)?[[:space:]]+workflow_payloads' migrations/postgres/*.sql
  ```

  A migration that changed the column's type would have to rebuild this index, and to a
  type with no `jsonb_path_ops` operator class it would fail. None does today; dropping
  the column drops the index with it.
