---
section: changed
---
- **The Homebrew formula builds the worker against the official wasmtime release (cleat#4602).** It downloads the pinned wasmtime 48.0.10 c-api archive as a formula resource and prepares the library the same way a checkout does, then builds with Homebrew's Go.
