# 01: the same name and version, different bytes, while a run is open

**Entry.** A worker refuses to replace the WASM of a workflow version that still has open runs. Replacing the bytes
would make those runs replay their recorded history under different code.

## What it shows

Two Go modules, `testdata/go/v1a` and `testdata/go/v1b`, that differ in one returned constant (`"hello"` and
`"goodbye"`). Both are deployed under the name `greeter` at version 1. The workflow parks on a one-hour durable
sleep, so a run started from build `a` stays open while build `b` is uploaded.

## The command

```sh
./run.sh 01
```

The runner starts a scratch PostgreSQL container and a local worker, builds both modules, deploys build `a`,
starts a run, then deploys build `b` under the same name and version with the CLI's HTTP target:

```sh
env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --name greeter "$OUT/v1b/v1b.wasm"
```

`$CLEAT` is the built `cleat` binary. `$API_KEY` is a random value the runner makes for the run. The deploy client
refuses to start without a key, and a worker started with `--require-auth=false` ignores it, so it grants nothing.
It is never printed.

## Measured (2026-12-28, `./run.sh 01`)

```
Error uploading workflow definition: HTTP 409: refusing to replace the WASM of workflow "greeter" version 1: the bytes differ from the deployed ones and 1 run(s) are still open on that version, so they would replay their history under different code; build the new bytes with a higher --version and upload them with that same "version", so the open runs keep the code they started on
Build with a higher --version to deploy new bytes.
exit=1
```

The control row builds the same source with `-version 2` and deploys it under the same name. It is accepted:
`Deployed workflow "greeter" version 2 ...`, exit 0. So it is the open run on version 1 that the refusal protects,
not the name.

## Notes

- The message is built at `engine/workflow_def_replacement.go:71-72` (READ). The 409 comes back through the
  worker's REST deploy route (MEASURED here).
- `cleat deploy --force` replaces the bytes anyway (READ, from `cleat deploy --help`; its help text says the open
  runs then replay under the new code). It is not run here.
- The CLI classifies the same engine error for every deploy target (READ: `cmd/cleat/deploy_target.go:233`).
  UNMEASURED here: what a direct database deploy (`--db`) prints.
