---
section: fixed
---
- **The wasmtime backend's per-key compile locks no longer accumulate for the life of the worker (cleat#5302).** `compileLocks` was a `sync.Map` with no delete, so it held one mutex for every distinct module or component the process had ever tried to compile, including ones whose compile failed and ones the compiled-module cache had long since evicted, across every tenant. It is now a table whose entry for a key exists only while a goroutine is compiling or waiting to compile that key, so its size is bounded by concurrent compiles. Compiling one key at a time, and compiling it once, are unchanged.
