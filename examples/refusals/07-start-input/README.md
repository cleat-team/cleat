# 07: start input is checked against the entry point's schema

**Entry.** The build records each entry point's input schema. A worker checks the input of every start against it
and answers 400 before any run exists, naming the field and the rule. This is MEASURED for Go and Python. A
TypeScript build writes the same kind of schema since cleat#5320 shipped, but no TypeScript start has been run here:
that is READ (below). Rust, Java and C# build no schema (READ: `grep -l 'schema.json' cmd/cleat/build_rust.go
cmd/cleat/build_java.go cmd/cleat/build_csharp.go` prints nothing, while the same grep over `cmd/cleat/build_python.go`
and `cmd/cleat/build_ts.go` matches both), so a start with bad input is accepted there.

## What it shows

- `testdata/go/typed_input`: `Place(h, order Order)` with `Order{ID string; Quantity int}`.
- `python/typed_input.py`: `place(h, order_id: str, quantity: int)`.
- TypeScript: **READ, not run** (see "TypeScript" below). The runner prints its row as `DECLARED UNMEASURED` with
  that reason, and it does not change the exit status.

## The command

```sh
./run.sh 07
```

The runner builds the Go module, deploys it with the CLI (which sends the entry point schema along with the
bytes), then starts it with bad and good input:

```sh
curl -sS --max-time 15 -w "\nHTTP %{http_code}\n" -H "Content-Type: application/json" -d "{\"input\":{\"order\":{\"id\":\"A1\",\"quantity\":\"three\"}}}" "http://$API/api/workflows/typed_input/start"
```

The Python rows do the same with a component built by
`"$CLEAT" build --target python --entry python/typed_input.py:place --output "$OUT/typed_input_py.wasm"`.
That needs `componentize-py` 0.25.1 on `PATH` next to the interpreter (`bash scripts/install-componentize-py.sh`
in a 3.12 virtual environment, then `REFUSALS_PYTHON=<venv>/bin/python ./run.sh 07`). Without it those two rows are
`UNMEASURED` with that reason, and the run exits 2, never 0.

## Measured (2026-12-28, `./run.sh 07`)

```
{"error":"order.quantity (type): want integer, got string","field":"order.quantity","rule":"type"}
HTTP 400
{"error":"order (type): want object, got string","field":"order","rule":"type"}
HTTP 400
{"created_at":"...","id":"...","idempotent_replay":false,"status":"ready"}
HTTP 201
```

Python, same shape (`quantity` is `["integer","null"]` in the Python schema, so the message says so):

```
{"error":"quantity (type): want integer or null, got string","field":"quantity","rule":"type"}
HTTP 400
```

and the valid input is accepted with `HTTP 201`.

## TypeScript (READ, not run; 2026-12-29, `develop` at `0e0f4fe9f`)

The TypeScript run was not done: the machine was below its free-disk threshold, and the wasmtime archive, the
TypeScript toolchain and the worker build were all cold. Nothing below was printed by `run.sh`.
What the code says a TypeScript start with bad input does:

- The build writes the schema. `cleat build --target ts` prints `Wrote <wasm>.schema.json` when `build.sh` wrote the
  sidecar (`cmd/cleat/build_ts.go:186-190`, `packages/cleat-ts/build.sh:189-208`), keyed by ABI entry. An entry whose
  input type the emitter cannot read exactly is left out and starts untyped.
- The deploy sends it. The CLI reads `<wasm>.schema.json` (`cmd/cleat/deploy_target.go:655-660`) and sends it as
  `entry_point_schemas` (`cmd/cleat/deploy_target_http.go:188`), the same path Go and Python use.
- The worker checks it. `cmd/cleat-worker/server.go:1391-1412` answers 400 with `{"error","field","rule"}`, as above.
- The checked value is the whole `input` object, not keyed by a parameter name as Go's `order` is: the repo's own
  end-to-end test refuses `{"tags":[]}` with field `id`, rule `required`
  (`tests/typescript/typescript_entry_point_schema_test.go:523`).
- A TypeScript `number` is `{"type":"number"}`, never `integer` (`packages/cleat-ts/schema-emitter.mjs:106`), and
  non-optional properties are `required` (`:183-205`). The message has the form `<field> (<rule>): <message>`
  (`internal/jsonschema/validate.go:30-35`), with `want <type>, got <type>` for a type mismatch (`:305`).

So for `workflow<Order, ...>` with `interface Order { id: string; quantity: number }` (the same
`workflow<Order, ...>` form as `tests/typescript/testdata/schema/order.ts`, whose `Order` has different fields:
`{ id: string; tags: string[]; qty?: number }`, so no test instance covers `quantity`), the code predicts: `{"input":{"id":"A1","quantity":"three"}}` is
refused with HTTP 400, field `quantity`, rule `type`, error `quantity (type): want number, got string`; and
`{"input":{"quantity":3}}` with field `id`, rule `required`. The error text is a prediction, not a quote. The repo's
test checks the field and the rule, not the text, and it also checks the control that matters here: the same module
deployed with no sidecar accepts the input (`:544-548`).

## Notes

- Code site: `cmd/cleat-worker/server.go:1391-1412` (READ); the schema reaches the worker in the deploy body's
  `entry_point_schemas` (READ: `cmd/cleat/deploy_target_http.go:188`).
- **A raw upload would not show this.** A definition uploaded without a schema starts untyped and accepts any
  input (READ, the comment above that block in `server.go`). That is why the runner deploys with the CLI.
- The Python deploy prints `Warning: worker capability check is unmeasured: component import listing not
  implemented` (MEASURED by hand); see entry 06.
