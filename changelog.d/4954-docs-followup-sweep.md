---
section: changed
---
- **`cleat-worker`'s "built without cgo" message names Go 1.27.5 for an install by version (cleat#4954).** The message told a reader to use `GOTOOLCHAIN=go1.27.3` because Go 1.27.4 and newer "cannot link" the wasmtime library an install by version fetches. Only Go 1.27.4 could not: `go install .../cmd/cleat-worker@latest` on Go 1.27.5 installed and passed `cleat-worker --verify-backend` on macOS arm64 and Linux arm64 (2026-12-27), and Go 1.27.4 failed with `disallowed LTO section` on both. The message, the README, the quick start, CONTRIBUTING and the release checklist now say Go 1.27.5 or newer.
