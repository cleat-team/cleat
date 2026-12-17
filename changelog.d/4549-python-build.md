---
section: changed
---
- **Python workflow builds accept a package import root (cleat#4549).** For an entry in `src/cleat_first/wf/hello.py`, use `cleat build --target python --path src cleat_first.wf.hello`. The default artifact and sidecar now use the `@cleat_entry` registry name. For example, `@cleat_entry("ok")` on `wf` produces `ok.wasm` and `ok.wasm.schema.json`. Use `-o DIR` for an output directory or `--output FILE` for an exact WASM path. The SDK build script can compile, stamp metadata and emit the schema without Go. For an already compiled WASM, `python -m cleat_sdk.build` accepts the same package root and entry and also stamps the source digest.
