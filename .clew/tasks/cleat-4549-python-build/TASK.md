cleat#4549 Python build: package-root entry, output named by @cleat_entry, Python-native metadata and _FILE docs

## Why this task exists

Building and running a Python workflow from a normal project layout needs several workarounds (issue cleat#4549, measured on release/v0.6.0 at 70e51029): the Go CLI is required for metadata+schema; an entry inside a package fails with `ModuleNotFoundError`; the output is named after the entry function instead of the file or `@cleat_entry`; the worker key ordering needs a workaround; and `CLEAT_SECRET_MASTER_KEY_FILE` is undocumented.

## For this task (issue cleat#4549)

Deliver the build-path slice of cleat#4549:
1. `cleat build --target python` accepts a package root (`--path src`, module `cleat_first.wf.hello`) and adds it to componentize-py's path instead of only the entry file's directory; an entry inside a package builds without the manual staging workaround. (`python-sdk/scripts/build_wasm.py`, `cmd/cleat/build_python.go`.)
2. Output naming: name the output after the `@cleat_entry` name, or honor `-o`; the generated `<name>.wasm` and `<name>.wasm.schema.json` agree.
3. Let the metadata + schema step run from the Python SDK (`python -m cleat_sdk.build` or the SDK's equivalent), so a Python-only project needs no Go toolchain for that step; `cleat build --target python` continues to work.
4. Docs: add the `_FILE` form (`CLEAT_SECRET_MASTER_KEY_FILE`) to `docs/how-to/use-secrets.md` alongside the env var.
Record decisions (names, CLI compatibility) in the PR. Item 4's worker compose/key-order recipe (`--api-key-file` or documented migrate → `--generate-api-key` → worker ordering) is NOT in this slice: list it under Not done with the issue reference. Do not break existing `build_wasm.py`/`cleat build` callers (update them in tree).

## Acceptance

- `Refs #4549` on its own line; READY PR; focused tests for package-root build resolution, output naming, and the Python-native metadata/schema path (red-before shown); docs updated; `go build`/`go vet`, relevant python tests, `scripts/lint.sh all`, `scripts/check-changelog.sh`, `git diff --check` pass where possible (environment limits recorded UNMEASURED); changelog fragment `changelog.d/4549-*.md`; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
