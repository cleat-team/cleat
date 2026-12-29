# Refusals: the ten things cleat refuses before a run can hit them

One small runnable example for each early refusal. Every example is refused (or, where the entry says so,
accepted) by the real binary, and every message quoted in these READMEs was printed by `run.sh` on 2026-12-28,
against `develop` at `be1d2c3d8`, except entry 07's TypeScript row, which was READ from the code at `0e0f4fe9f` on
2026-12-29 and not run. A claim read from the code and not run is labelled READ. A claim that was not
established is labelled UNMEASURED, with the reason.

Go, Python and TypeScript only. Rust, Java and C# examples are not here.

## Running them

```sh
./run.sh               # entries 02-05: no database, no worker (also what the Go test runs)
./run.sh --all         # every entry; 01 and 06-10 start a scratch PostgreSQL container and a local worker
./run.sh 03 07         # named entries
./run.sh --list        # print the rows without running them
```

From this directory. The runner prints each command, its output and `exit=N`, then one verdict line per row, then
`RESULT: <a> as documented, <b> not as documented, <u> unmeasured, <d> declared unmeasured, of <n> rows`. Its exit status
is 0 (every row did what its README says), 1 (a row did not) or 2 (a row could not be measured: it prints
`UNMEASURED` and why). A row that cannot exist yet, or has no fixture yet, is `DECLARED UNMEASURED`, says why, and does not
change the exit status.

It needs:

- Go, and `make wasmtime-archive` run once in the checkout. It builds `cleat`, `cleat-ts-check` and, for the
  database entries, `cleat-worker`, into a fresh scratch directory that it removes on exit.
- Python 3.10 or later for the Python rows. It prints which interpreter it chose. `REFUSALS_PYTHON` overrides.
  Entry 07's Python rows also need `componentize-py` 0.25.1 next to that interpreter
  (`bash scripts/install-componentize-py.sh` in a 3.12 virtual environment).
- Docker with a local `postgres:16-alpine` image for entries 01 and 06-10. It never pulls. It starts one
  container on an ephemeral loopback port, a fresh database per entry, and removes the container (and its volumes)
  on every exit path, saying so.

No network is used, no model is called, and no credential is stored or printed. The database password is random per
run and held in a mode-0600 file inside the scratch directory. The deploy client insists on an API key even
against a worker that has authentication switched off, so the runner makes a random one per run and shows it as
`$API_KEY`.

The Go sources are under `testdata/` directories on purpose: the examples module's `go build ./...` and `go vet ./...`
skip `testdata`, and entry 05 must not compile. `refusals_test.go` runs `./run.sh --static` under `go test`, so
the static entries are checked on every pull request. Run it with `-count=1`: the examples are opened by the
runner's child processes, which go's test cache cannot see.

## The table

| entry | what is refused | example | command | measured message | status | label |
|---|---|---|---|---|---|---|
| [01](01-same-version-redeploy/) | different bytes, same name and version, while a run is open | `testdata/go/v1a`, `v1b` | `./run.sh 01` | `refusing to replace the WASM of workflow "greeter" version 1: the bytes differ from the deployed ones and 1 run(s) are still open on that version` | HTTP 409, CLI exit 1 | MEASURED |
| [02](02-clock-and-random/) | the wall clock and random numbers | Go `time_now`, `math_rand`; Python `sleep_and_time.py`; TypeScript `timers.ts`, `weakref.ts`, `performance.ts`, `intl.ts` | `./run.sh 02` | `E003: time.Now() returns wall-clock time which differs across replays`; `E007`; `PY004: time.sleep() is not allowed in durable functions`; `PY005`; `TS001 setTimeout: timers are not part of this runtime`; `TS002`; `TS003`; `TS006` | exit 1 | MEASURED |
| 02 | `Date.now()` and `Math.random()` in TypeScript: **accepted**, shimmed onto the recorded clock and random | `ts/date_and_random.ts` | `./run.sh 02` | `clean (scanned 14 identifier tokens)` | exit 0 | MEASURED (not a refusal) |
| [03](03-order/) | goroutines, map iteration, shared memory | Go `goroutine`, `map_iteration`; TypeScript `shared_memory.ts` | `./run.sh 03` | `E001: goroutines introduce non-deterministic scheduling across replays`; `E021: non-deterministic map iteration`; `TS004 SharedArrayBuffer: shared memory and threads have no deterministic replay` | exit 1 | MEASURED |
| [04](04-io/) | direct network and file I/O | Go `net_http`, `os_file`; TypeScript `fetch.ts`; Python `read_file.py` | `./run.sh 04` | `E005: direct net/http calls are non-deterministic`; `E010: os package operations (files, env, processes) differ across replays`; `TS005 fetch: ambient network I/O is not recorded`; `PY002: File I/O is not allowed in workflow code` | exit 1 | MEASURED |
| [05](05-no-replay-flag/) | asking whether the run is a replay: there is no such flag | Go `is_replaying` | `./run.sh 05` | `IsReplaying undefined (type cleat.HostCalls has no field or method IsReplaying)`, quoted without the receiver name the compiler prints before it | exit 1 | MEASURED; reading of the entry stated in its README |
| [06](06-admission/) | a deploy naming a plugin no worker has; a deploy needing a switched-off host call | Go `needs_plugin`, `needs_capability` | `./run.sh 06` | `plugin dependencies are not met; no worker has ever registered a plugin named: "no-such-plugin"`; `capability requirements are not met; "call.cleat_fetch" (disabled-by-deployment)` | HTTP 422, CLI exit 1 | MEASURED |
| [07](07-start-input/) | a start whose input does not match the entry point's schema | Go `typed_input`; Python `typed_input.py` | `./run.sh 07` | `order.quantity (type): want integer, got string` (Go); `quantity (type): want integer or null, got string` (Python) | HTTP 400 | MEASURED for Go and Python; TypeScript READ (cleat#5320 shipped; no TypeScript fixture in the runner, not run: [07](07-start-input/README.md)) |
| [08](08-schema-behind/) | a worker started on a database that has not been migrated | none (a database) | `./run.sh 08` | `refusing to start: the database schema is behind this worker: the database has no schema_migrations table` | worker exit 1 | MEASURED |
| [09](09-rls-bypass/) | two or more tenants on a connection that bypasses row-level security | none (a database and a role) | `./run.sh 09` | `refusing to start: this worker connects as "postgres", which is not subject to row-level security, and the database holds 2 tenants` | worker exit 1 | MEASURED; the "refusing to create a tenant" variant UNMEASURED |
| [10](10-schedule/) | a schedule with a bad cron, timezone or policy | `bodies/*.json` | `./run.sh 10` | `cron: "not a cron" has 3 field(s), want 5`; `cron: timezone "Mars/Olympus": unknown time zone Mars/Olympus`; `cron: misfire policy "sometimes": want "catch_up" or "skip"` | HTTP 400 | MEASURED |

Each entry has a control row where one exists: the valid body is accepted (07, 10), a higher version is accepted
(01), the override flag is accepted (06), one tenant starts (09), and `Date.now()` is accepted (02).

## Which entry shows which mechanism

The numbering above groups the refusals by kind of bug. The list of mechanisms in cleat#5316 groups them by where
the check lives. Both are covered:

| mechanism in cleat#5316 | entry |
|---|---|
| same-version redeploy under open runs | 01 |
| the Go build rules E001-E021 | 02 (`E003`, `E007`), 03 (`E001`, `E021`), 04 (`E005`, `E010`), 05 (a compile error, not an `E` rule) |
| TypeScript scan TS001-TS006 and the `Date` and `Math.random` shims | 02 (`TS001`, `TS002`, `TS003`, `TS006`, the shims), 03 (`TS004`), 04 (`TS005`) |
| Python PY004 and PY005 | 02; `PY002` in 04 |
| capability admission 422 | 06 |
| plugin-name admission 422 | 06 |
| start-input 400 (Go, Python; TypeScript READ) | 07 |
| schema behind at worker start | 08 |
| RLS bypass with two or more tenants | 09 |
| schedule creation 400 | 10 |

## Not here

- Rust, Java and C# examples.
- A measured TypeScript start-input refusal: cleat#5320 shipped the schema, but entry 07's runner has no TypeScript fixture, so it prints that row as `DECLARED UNMEASURED` and the README gives it as READ.
- Start-input validation for Rust, Java and C#: those builds write no input schema (READ), so there is no refusal to show.
- The database entries are not run by CI. A worker process and a container lifecycle inside a test are out of
  proportion for a directory of examples; run `./run.sh --all` locally.
- Entries 01 and 06-10 show PostgreSQL only.
