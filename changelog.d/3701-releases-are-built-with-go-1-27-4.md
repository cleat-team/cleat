---
section: changed
---
- **Releases are built with Go 1.27.4 (cleat#3701).** Go 1.27.4 carries the fix for GO-2026-6859 (`net/http`). A checkout builds with any Go 1.27 release: it links the official wasmtime library that `make wasmtime-archive` prepares. `go install` by version still needs `GOTOOLCHAIN=go1.27.3`, because it links the library the wasmtime-go module ships, which Go 1.27.4 and newer refuse.
