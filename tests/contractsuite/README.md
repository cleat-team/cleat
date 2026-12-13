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

Use `skipDialect` for all dialect skips. The initial three-dialect CI job expects
zero skips. Scenario 7 will declare its MySQL skip in a separate ledger fragment.
Scenarios share one migrated scratch database per dialect per process and run
sequentially. Use unique definition names per run. Prefix new package-level
scenario identifiers with `lifecycle`, `protocol`, or `hard` as applicable.
The mandated test names are exempt.

## Coverage

The first scenario deploys a Go workflow, starts it, waits for it to settle, and
reads back the input value from its result.

| Planned coverage | Follow-up |
| --- | --- |
| 2. Signal wake, 3. durable timer, 4. child completion | cleat-4883-scenarios-lifecycle |
| 5. Worker replacement, 6. redeploy during a run, 7. tenant isolation | cleat-4883-scenarios-hard |
| 8. Idempotent start, 9. step error, 10. cooperative and preemptive cancellation | cleat-4883-scenarios-protocol |

Most API operations remain unmeasured by this suite. Its planned scenarios also
leave parked reclaim of a residency-held run, timing and pacing guarantees, and
streaming surfaces outside coverage.
