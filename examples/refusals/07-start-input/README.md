# 07: start input is checked against the entry point's schema

**Entry.** The build records each entry point's input schema. A worker checks the input of every start against it
and answers 400 before any run exists, naming the field and the rule. This works for Go and Python. TypeScript,
Rust, Java and C# build no schema yet.

## What it shows

- `testdata/go/typed_input`: `Place(h, order Order)` with `Order{ID string; Quantity int}`.
- `python/typed_input.py`: `place(h, order_id: str, quantity: int)`.
- TypeScript: **DECLARED UNMEASURED.** cleat#5320 is open; there is no input schema to check against, so there is
  no refusal to show. The runner prints that row as `DECLARED UNMEASURED` and it does not change the exit status.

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

## Notes

- Code site: `cmd/cleat-worker/server.go:1327-1342` (READ); the schema reaches the worker in the deploy body's
  `entry_point_schemas` (READ: `cmd/cleat/deploy_target_http.go:188`).
- **A raw upload would not show this.** A definition uploaded without a schema starts untyped and accepts any
  input (READ, the comment above that block in `server.go`). That is why the runner deploys with the CLI.
- The Python deploy prints `Warning: worker capability check is unmeasured: component import listing not
  implemented` (MEASURED by hand); see entry 06.
