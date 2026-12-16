# Contract: cleat#4549 — Python build ergonomics (build-path slice)

The base is current `develop`. The PR targets `develop`. Read issue cleat#4549 in full, `python-sdk/scripts/build_wasm.py`, `cmd/cleat/build_python.go` and its tests, `docs/how-to/use-secrets.md`, and the SDK package layout before planning.

## Scope

- Package-root entry: `cleat build --target python` (and `build_wasm.py`) accepts a package root/module path so an entry inside a package builds without manual staging; keep existing file-entry callers working.
- Output naming: after `@cleat_entry` (or `-o`), with the schema sidecar agreeing; update the script/CLI and tests.
- Python-native metadata + schema step: an SDK entry point (`python -m cleat_sdk.build` or equivalent) stamps metadata and writes `<wasm>.schema.json` without Go; `cleat build --target python` still works (may call it or keep its Go path).
- `docs/how-to/use-secrets.md`: document `CLEAT_SECRET_MASTER_KEY_FILE` (the `_FILE` pattern) beside the env var.
- **Not:** item 4's worker key-order compose recipe / `--api-key-file` (list under Not done); #4545 reproducibility; #4516 editable installs; unrelated build changes.

## Files

`python-sdk/scripts/build_wasm.py`, `python-sdk/cleat_sdk/` (new build module + tests), `cmd/cleat/build_python.go` + tests, `docs/how-to/use-secrets.md`, other docs the change touches, `changelog.d/4549-*.md`.

## Tests and safety

- Tests for each new path; record red-before (the package-entry failure and the old output name on the base). No `$RANDOM`, no live network/DB; if any test skips, add the `scripts/skip-ledger.d/` fragment and follow the per-dialect rule (none expected).
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.

## Other

- `Refs #4549` on its own line; READY PR; body with summary, verification (red-before), Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
