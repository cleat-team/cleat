# 06: deploy-time admission (capabilities and plugin names)

**Entry.** A worker refuses a deploy it could never run, at deploy time, with a 422 that names what is missing.
Two checks fire this way: a plugin the module calls by name that no worker has registered, and a host call the
module imports that the worker has switched off. Either can be overridden on purpose, and the override is logged
and recorded.

## What it shows

- `testdata/go/needs_plugin` calls `h.PluginCall("no-such-plugin", ...)`. No worker has a plugin by that name.
- `testdata/go/needs_capability` imports `cleat_fetch`, the guest's direct outbound HTTP call. A worker started
  without `--enable-workflow-fetch` records `call.cleat_fetch` as disabled (READ: `cmd/cleat-worker/config.go:577`).

## The command

```sh
./run.sh 06
```

The runner starts a scratch PostgreSQL container, migrates it, starts a local worker with no extra flags, builds
both modules and deploys each:

```sh
env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --name needs_plugin "$OUT/needs_plugin/needs_plugin.wasm"
env -u CLEAT_DATABASE_URL CLEAT_API_KEY="$API_KEY" "$CLEAT" deploy --worker-url "http://$API" --name needs_capability "$OUT/needs_capability/needs_capability.wasm"
```

`$API_KEY` is a random value the runner makes; see entry 01 for why the client needs one. `env -u
CLEAT_DATABASE_URL` matters: with that variable set, `deploy` talks to the database directly and ignores
`--worker-url`.

## Measured (2026-12-28, `./run.sh 06`)

```
Error uploading workflow definition: HTTP 422: plugin dependencies are not met; no worker has ever registered a plugin named: "no-such-plugin" (*), declared by the WASM binary and the definition; deploy the plugin to a worker first, or send "allow_missing_plugins": true to deploy anyway (logged and recorded)
missing plugins: no-such-plugin
Deploy the plugins to a worker or explicitly pass --allow-missing-plugins.
exit=1
```

```
Error uploading workflow definition: HTTP 422: capability requirements are not met; "call.cleat_fetch" (disabled-by-deployment); start a worker that serves these calls, or send "allow_missing_capabilities": true to deploy anyway (logged and recorded)
missing capabilities: call.cleat_fetch
Start a worker that serves these capabilities or explicitly pass --allow-missing-capabilities.
exit=1
```

Two control rows deploy the same modules with `--allow-missing-plugins` and `--allow-missing-capabilities`. Both
are accepted (`Deployed workflow ... version 1`, exit 0), so each gate is what refused.

## Notes

- The plugin refusal is the worker's (READ: `cmd/cleat-worker/plugin_deps_gate.go:57-61`), not the build's: the
  build of `needs_plugin` succeeded (MEASURED, the setup step passed). The capability refusal is
  `cmd/cleat-worker/capability_admission_gate.go:103-109`.
- **The capability example is not how a Go author normally gets there.** The Go SDK has no wrapper for
  `cleat_fetch` (READ: `grep cleat_fetch cleat/*.go` finds nothing outside tests), so the module declares the import
  itself with `//go:wasmimport`. The Rust and Python SDKs bind it.
- A Python component is admitted with a warning instead: `Warning: worker capability check is unmeasured:
  component import listing not implemented; required set unknown` (MEASURED by hand, on the deploy in entry 07).
  The capability check judges core modules only.
- `ABI.md`, section 2.48, describes the flag and the egress rules for `cleat_fetch` (READ).
