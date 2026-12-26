# Worker HTTP contract suite

The suite builds workflows with the Go SDK and drives a running worker through
its published HTTP API. The harness provisions scratch databases and bearer keys
through database administration and worker standalone commands. Scenario
assertions use HTTP responses and externally observable effects.

## Run locally

Prepare the Wasmtime archive with `make wasmtime-archive`. Set the DSN for the
dialect to exercise, then run `go test -count=1 -p 1 -v ./tests/contractsuite`.

| Dialect | Environment variable | Example DSN |
| --- | --- | --- |
| PostgreSQL | `CLEAT_TEST_POSTGRES`, falling back to `CLEAT_TEST_DB` | `postgres://postgres:postgres@127.0.0.1:5432/cleat?sslmode=disable` |
| MySQL | `CLEAT_TEST_MYSQL` | `root:cleat@tcp(127.0.0.1:3306)/cleat?tls=false&parseTime=true` |
| SQL Server | `CLEAT_TEST_MSSQL` | `sqlserver://sa:CleatTest123!@127.0.0.1:1433?database=cleat` |

The accounts need to create scratch databases. PostgreSQL also needs to create a
login inheriting `cleat_app`. Use disposable MySQL servers for concurrent suite
runs. MySQL is single-tenant and the default tenant's database name is derived
from its UUID, so it is shared by runs on the same server. The harness drops its
base scratch database and leaves the default tenant database in place.

Scenarios share one scratch database per dialect per process. Use unique
definition names per run and keep the suite sequential. Do not use `t.Parallel`.
Use `skipDialect` for dialect skips. Prefix new package-level scenario identifiers
with `lifecycle`, `protocol`, or `hard` as applicable. The scenario test names are
exempt. `TestNoEngineImport` checks the suite's test dependency graph.

## Scenarios

| # | Scenario | HTTP or effect assertion | Status |
| --- | --- | --- | --- |
| 1 | Start and read a result | The run settles and its result contains the supplied value. | In suite |
| 2 | Signal a suspended run | The signal wakes the run and its payload is returned. | Follow-up: #5016 |
| 3 | Durable timer | A run waiting on a durable timer reaches its expected result. | Follow-up: #5016 |
| 4 | Child completion | The parent reads back its child's result. | Follow-up: #5016 |
| 5 | Kill a worker with a run in flight | Two cases per dialect. *Released*: residency off; the sleep releases the run (`ready` before the kill) and worker B completes it by a due claim (`reclaim_count` 0). *Held*: residency on, held fast path off on both workers; worker A logs that the hold was admitted for this run and the run is `running` when A is killed, and worker B reclaims it at the ordinary window (`reclaim_count` 1). In both cases the recorder sees each of the two calls exactly once. | In suite |
| 6 | Redeploy during a run | A signaled in-flight run returns version 1, and a new start of the same name returns version 2. Both GETs report the matching definition version. | In suite |
| 7 | Isolate tenants | Each tenant can read and list its own run. The other tenant's run is absent from its list and returns 404 on GET. Starting the other tenant's definition also returns 404. | In suite |
| 8 | Restart with the same idempotency key | Repeating the start returns the original run ID and reports a replay. | Follow-up: #5014 |
| 9 | Surface a step error | The run settles with the expected error visible in its response. | Follow-up: #5014 |
| 10 | Cancel a run | Cooperative cancellation is published and observed by the guest. Preemptive cancellation settles the run as cancelled. This covers the two cancellation modes exposed by the API. | Follow-up: #5014 |

Status as of 2026-12-14T02:40Z; scenarios not marked "In suite" land in their own PRs (Refs #4883).
The lifecycle follow-up (#5016) owns 2–4. The protocol follow-up (#5014) owns 8–10.

| Dialect | Runs in this change | Planned additions | Ledgered skip |
| --- | --- | --- | --- |
| PostgreSQL | 1, 5–7 | 2–4, 8–10 | None |
| MySQL | 1, 5–6 | 2–4, 8–10 | 7, single-tenant by design |
| SQL Server | 1, 5–7 | 2–4, 8–10 | None |

The expected all-dialect skip is
[`TestAReadOfAnotherTenantsRunIsRefused/mysql`](../../scripts/skip-ledger.d/test-a-read-of-another-tenants-run-is-refused.tsv).
To check the ledger locally, configure all three DSNs, run
`go test -count=1 -p 1 -timeout=900s -json -v ./tests/contractsuite > contract-report.json`,
then run `scripts/check-skip-budget.sh multi-db/contract contract-report.json`.

## OpenAPI coverage

The redeploy scenario checks the static route operations in the worker's published
OpenAPI document. Starting a run uses `POST /api/workflows/<name>/start`, the
documented dynamic exception. The document renders literal start paths for
definitions with stored entry point schemas. Deploying through
`POST /api/definitions` stores no entry point schemas, so the check asserts the
absence of both the templated start path and the deployed fixture's literal path.
The suite uses a small HTTP client and does not exercise the generated TypeScript
client. A generated-client run of the same scenarios would measure that path.

## Coverage limits

- Not covered: the held-reclaim **fast path** (`--held-reclaim-after`), which is
  off on both workers in the held case, and the ordinary window's **duration**.
  Worker B's reaper start-up grace is about as long as the window, so the test
  establishes *which* path reclaimed the run, not how fast. A test that starts B
  well before the kill and times the reclaim would cover both.
- The held case reads two things outside the HTTP contract: `reclaim_count`
  (database tier) and worker A's debug log record for hold admission. A second
  implementation fails the held case unless it provides equivalents; the
  failure messages say so.
- An interrupted in-flight call (killed mid-step) is covered by
  [tests/crash](../crash), on PostgreSQL only.
- Time: scenario 5 takes about 40s (released) and 52s (held) per dialect on
  PostgreSQL and SQL Server, and 13s (released) and 52s (held) on MySQL,
  measured 2026-12-13; the whole package takes about 4m40s with all three
  dialects.
- Non-Go and component guests are unmeasured here. Equivalent fixtures built
  with those SDKs would measure them.
- Timing and pacing guarantees, resource limits, the change feed, SSE and
  streaming, updates, promises, pagination, and operator/admin routes remain
  unmeasured here. Each needs an HTTP scenario with an assertion for its
  observable behavior.
- Capability tags are in `capabilitytags/tags.yaml`, and `cleat conformance-report`
  reads a `go test -json` run of this package against a capability form (see
  [tier capability design](../../docs/design/tier-capabilities.md) §10.1). Most ids are
  `unmeasured` until a scenario carries them.
- The GitHub CI result for these scenarios is unmeasured until the three-dialect
  **Contract Suite** job reports on this change.

See the [implementation boundary](../../docs/design/implementation-boundary.md)
for the role of the suite in the wider contract.
