# Quick start: from zero to running workflow in 5 minutes

This guide walks you through deploying and running your first cleat workflow
end-to-end. Every command is a copy-paste snippet.

**No checkout is required.** The CLI comes from the tap, the database from plain
Docker, and the schema from migrations **embedded in the `cleat-worker` binary**
-- so nothing below reads `migrations/` or any other repo-relative path. A
checkout is still needed if you would rather build the CLI from this tree than
install the latest release, and step 1 gives both.

---

## 1. Prerequisites

- **Go 1.27+** -- [Download](https://go.dev/dl/). Needed in step 5, which
  compiles your workflow to WebAssembly. Any Go 1.27 release does that. (Installing
  cleat with `go install` by version needs Go 1.27.5 or newer -- see the next item;
  building it from a checkout does not.)
- **Docker** -- for running Postgres locally
- **The `cleat` CLI and `cleat-worker`** -- on Linux, take the prebuilt release
  assets: no Go and no compiler needed, and it took ten seconds on a machine with
  nothing else installed. The commands are in
  [Installation](../../README.md#prebuilt-release-assets-linux-amd64-and-arm64);
  check the worker with `cleat-worker --verify-backend`. On macOS, or to build
  from source, install both with Homebrew:

```bash
brew install cleat-team/tap/cleat
```

Installs `cleat`, `cleat-worker` and `cleat-gen` from source, and the tap is
bumped on every release (cleat#2068), so there is no version to track by hand.
macOS needs a from-source `cleat-worker` because no CGO worker is published for
it; see [Installation](../../README.md#installation).

> **Building cleat from source has two requirements the install does not check.**
> It needs a **C compiler** (Debian/Ubuntu: `build-essential`, not just `gcc`;
> macOS: `xcode-select --install`): without one Go turns cgo off silently, the
> install exits 0, and you get a worker that refuses to start, with a message saying
> what to install (it stops at step 3, `--migrate-only`, before touching the
> database). And `go install` by version needs **Go 1.27.5 or newer**: Go 1.27.4's cgo
> rejected the wasmtime library that install fetches (`disallowed LTO section`) and 1.27.5
> accepts it (measured, cleat#4954), so `export GOTOOLCHAIN=go1.27.5` first on a machine
> with an older Go. A checkout has no such limit.
>
> **Testing your own project.** On Go 1.27.5 or newer, a project that imports cleat's
> test packages (the `workflow` and `fullstack` templates do) links wasmtime with no
> setup: run `go test ./...`. `cleat setup-wasmtime` used to write a library into a
> per-user cache for Go 1.27.4, whose linker rejected the library the wasmtime-go
> module ships (`disallowed LTO section`); 1.27.4 and earlier are out of support
> (Go ships fixes only in the newest patch release of each supported version), so the
> command no longer writes anything. `cleat setup-wasmtime --check` verifies that a
> project links the library a release `cleat` carries. A project's `go.mod` carries no
> `toolchain` line, so its tests use the Go you have installed: `go env GOVERSION` in
> the project says which. The `go install` by version item just above names
> Go 1.27.5 or newer (cleat#4954).
> Details are in the README's
> [From source](../../README.md#from-source-go-and-a-c-toolchain) section
> (cleat#3787, cleat#4928).

> **Alternatively, install from a checkout of this repository.** The tree
> tracks ahead of the last release, so this is the
> right choice if you are working on cleat itself, or building against the SDK
> in the tree:
>
> ```bash
> git clone https://github.com/cleat-team/cleat && cd cleat
> make wasmtime-archive
> go install ./cmd/cleat ./cmd/cleat-worker
> ```
>
> `make wasmtime-archive` downloads the pinned wasmtime library and checks its digest; a checkout links it
> through `go.work`, so run it once before any `go build` or `go install` of the engine (every `make`
> target that builds or tests does it for you). `go install ...@version` needs none of this.
>
> Both land in `$(go env GOPATH)/bin` (usually `~/go/bin`), which is already on
> your `PATH`. Installing rather than building into the tree matters here: step
> 7 asks you to open a **second terminal**, and neither an exported `PATH` nor
> a relative `./bin/...` would survive that -- and step 4 moves you into the
> project directory, where `./bin/...` does not resolve anyway.

Verify the installation:

```bash
cleat build --help
# Expected output: usage for the `build` subcommand (flags: -o, -target, ...)
```

In a checkout, use `go install` as above: `go build -o cleat ./cmd/cleat` writes the binary
*inside* the `cleat/` SDK directory instead of creating a file.

## 2. Start Postgres

Cleat uses Postgres as its durable store. Start one with Docker -- no checkout
needed:

```bash
docker run -d --name cleat-postgres \
    -e POSTGRES_USER=postgres \
    -e POSTGRES_PASSWORD=postgres \
    -e POSTGRES_DB=cleat \
    -p 5432:5432 \
    postgres:16
```

Wait a moment for it to be ready, then verify:

```bash
docker exec cleat-postgres pg_isready -U postgres
# Expected output: /var/run/postgresql:5432 - accepting connections
```

In a checkout, `docker compose -f docker-compose.partner.yml up -d postgres` starts the same
container (`postgres:16`, user and password `postgres`, database `cleat`); the rest of this
guide is unchanged.

## 3. Apply the database schema

A worker does not migrate the database when it starts: `--migrate-only` applies the
migrations and exits, and a normal start only checks them and refuses. Skipping this step
shows up as `relation "workflow_defs" does not exist` from `cleat deploy`, or as a worker that
refuses to start because the database "has no schema_migrations table". The migrations travel
inside the `cleat-worker` binary, so nothing here reads a file from a checkout.

Run it through the migration runner:

```bash
export CLEAT_OWNER_DSN="postgres://postgres:postgres@localhost:5432/cleat?sslmode=disable"
cleat-worker --migrate-only --db "$CLEAT_OWNER_DSN"
```

`--migrate-only` runs as the owner. That matters in step 7: the worker refuses a superuser
connection, and the app role it wants instead has no DDL rights, so it cannot migrate.

See [postgresql-schema.md](../explanation/postgresql-schema.md) for what
each migration file does and why applying only `001_schema.sql` is not
enough.

## 4. Scaffold a project

The `cleat init` command creates a workflow project:

```bash
cleat init my-workflow
cd my-workflow
```

This generates:
- `main.go` -- a simple "Hello, World" workflow
- `cleat.yaml` -- project configuration
- `go.mod` and `go.sum` -- module files; `cleat init` runs `go mod tidy`, which
  resolves the latest released SDK from the Go module proxy

Preview the generated workflow:

```bash
cat main.go
```

It contains:

```go
package main

import "github.com/cleat-team/cleat/cleat"

func Hello(h cleat.HostCalls, input string) (string, error) {
	h.DurableLog("hello: greeting")
	return `{"greeting":"hello, world"}`, nil
}
```

A Go entry point's `string` result *is* the result document: return the JSON text once. Passing it through
`json.Marshal` again stores a JSON string, which decodes to text, not an object.

`cleat build` makes an entry point of each exported function whose first parameter is
`cleat.HostCalls`, and names it after the function: every upper-case letter starts a new
lower-case word (`wasm.ToSnakeCase`), so `Hello` is `hello` and `FetchURL` is `fetch_u_r_l`.
No comment or annotation is read.

A scaffolded project builds against the latest *released* SDK, not the tree the CLI was built
from. There is nothing to run here: `cleat init` produces a buildable project. To build against
a cleat checkout or a release branch instead, see
[Building against a checkout or a release branch](../reference/sdk-api.md#building-against-a-checkout-or-a-release-branch).

## 5. Build the workflow

Compile your workflow to WebAssembly:

```bash
cleat build -o workflow.wasm .
```

Expected output (exact wording varies by version):

```
Analyzing package ...
Found 1 functions, 1 entry point(s), ... in cleat closure.
Generating WASM exports (1 entry point(s))... OK
Compiling WASM module (go/wasip1)...
Wrote workflow.wasm/my-workflow.wasm ...
```

`cleat build` also prints a `W003` warning on stderr for the scaffold's `Hello` function, whose only
parameter is a single `string`. That is expected here: the warning says such an entry point receives the
whole input JSON as that string, which is what the scaffold wants, and it stays visible rather than being
silenced. It goes away when the entry point takes a second parameter or a struct instead (see
[W003 in the troubleshooting guide](../troubleshooting.md#61-determinism-violation-codes-e001--e021)).

The `-o` flag names an output *directory*. The file inside it is named after the `name:` in
`cleat.yaml`, which `cleat init` sets to the project name, so here it is `my-workflow.wasm`.

You should now see a `workflow.wasm` directory containing a `my-workflow.wasm`
file:

```bash
ls -lh workflow.wasm/
# Expected output (size will vary):
# -rwxr-xr-x ... my-workflow.wasm
```

## 6. Deploy the workflow

Register the compiled WASM binary with the cleat runtime:

```bash
cleat deploy \
    --db "postgres://postgres:postgres@localhost:5432/cleat?sslmode=disable" \
    --name my-workflow \
    workflow.wasm/my-workflow.wasm
```

Expected output includes a line like:

```
  Workflow: my-workflow v1 (ABI v1, min compatible: 1)
```

If you see `connection refused`, make sure Postgres is running (step 2). If
you see `relation "workflow_defs" does not exist`, go back to step 3. If you see
`Error reading WASM file ...: no such file or directory`, the artifact is named
something other than `my-workflow.wasm` (a CLI older than 0.4.0 names it after the
entry point, `hello.wasm`): `ls workflow.wasm/` shows the name, and the deploy
command takes that one.

## 7. Start the worker

The worker runs deployed workflows and exposes an HTTP API. It needs a
connection it will accept, so give the app role a password first:

```bash
docker exec cleat-postgres psql -U postgres -d cleat \
    -c "ALTER ROLE cleat_app LOGIN PASSWORD 'cleat_app'"
export CLEAT_APP_DSN="postgres://cleat_app:cleat_app@localhost:5432/cleat?sslmode=disable"
cleat-worker --db "$CLEAT_APP_DSN" --api-addr :8080
```

Use the app DSN here, not the owner DSN: the worker refuses a superuser connection
("this connection is not subject to row-level security"), because PostgreSQL never applies
row-level security to a superuser. `cleat_app` is created without `LOGIN`, which is what the
`ALTER ROLE` above fixes; and it has no DDL rights, so migrations stay on the owner DSN (step 3).

Leave this terminal running and open a new one for the next steps.

## 8. Run the workflow

Every `/api/workflows/*` route requires an API key. Mint one for the default
tenant -- the command prints it to **stdout** and shows it only once:

```bash
cleat-worker --db "$CLEAT_APP_DSN" \
    --generate-api-key 00000000-0000-0000-0000-000000000000
export CLEAT_API_KEY='cleat_sk_...'   # paste the key it printed
```

Running under Docker Compose, you do not mint a key at all: give the worker
[`--api-key-file`](../reference/worker-config.md#--api-key-file) and it creates a 0600 file on first
start and never prints the value — see
[Running under Docker Compose](../how-to/deploy-workflows.md#running-under-docker-compose-migrate-then-the-worker-then-the-key).

Then trigger a workflow execution via the REST API:

```bash
curl -X POST http://localhost:8080/api/workflows/my-workflow/start \
    -H "Content-Type: application/json" \
    -H "Authorization: Bearer $CLEAT_API_KEY" \
    -d '{"input": "World"}'
```

Expected response (formatted for readability):

```json
{
    "id": "e39ede1b-2a7b-9f3e-1c8d-000000000000",
    "idempotent_replay": false,
    "status": "ready",
    "created_at": "2026-11-30T12:34:56.123456Z"
}
```

Copy the `id` value -- you will need it in the next step. `created_at` is the run's own
creation time, and `status` is its status when the worker answered (usually `ready`).

## 9. See the result

Query the workflow's state using the ID from the previous step (replace `<id>`):

```bash
curl -H "Authorization: Bearer $CLEAT_API_KEY" \
    http://localhost:8080/api/workflows/<id>
```

Expected response includes:

```json
{
    "id": "e39ede1b-2a7b-9f3e-1c8d-000000000000",
    "status": "done",
    "result": "{\"greeting\":\"hello, world\"}"
}
```

`status` is `workflow_instances.status` copied verbatim, so it is one of `ready`, `running`,
`done`, `failed`, `dead_lettered`, `terminated`, `cancelled` or `terminating` -- **not**
`completed`, and **not** the `running` the start call answered with. Branch on terminal-versus-not
rather than on `running`: anything that sleeps, awaits a child or waits on a signal is `ready` for
nearly all of its life. See
[Workflow lifecycle](../reference/workflow-lifecycle.md#outcomes).

## 10. What just happened?

In a few minutes you:

1. Started Postgres as the durable backend
2. Applied the database schema
3. Scaffolded a cleat workflow project
4. Built the workflow to WebAssembly
5. Deployed the WASM binary to the runtime
6. Ran a worker that listens for execution requests
7. Triggered a workflow and read its output

The worker recorded every step in Postgres. If the worker had crashed and
restarted, it would have resumed the workflow exactly where it left off --
that is the durability guarantee.

## 11. Clean up

Stop the worker (Ctrl+C in its terminal), then stop and remove the database:

```bash
docker rm -f cleat-postgres
```

The container has no named volume, so its data lives in the container's writable
layer and `docker rm` takes it with it. **If you used the compose file instead**
(step 2), use `docker compose -f docker-compose.partner.yml down -v` -- `-v` is
what removes that file's `pgdata` volume, which a plain `docker rm` would leave
behind.

## Next steps

- [Your first workflow: order processing](your-first-workflow.md) -- build a
  realistic workflow with multiple steps and compensation
- [Signals and the human loop](signals-and-human-loop.md) -- add human
  approval steps to your workflows
- [Python quick start](python-quick-start.md) -- the same, for a workflow
  written in Python
- [Common patterns](../how-to/common-patterns.md) -- Saga, fan-out, child
  workflows, retry policies
- [Deploying to production](../operations/deploying-to-production.md) --
  configuration, monitoring, scaling
