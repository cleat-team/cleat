---
section: fixed
---
- **`make wasmtime-archive` for one platform no longer deletes another platform's prepared library (cleat#4674).** `scripts/wasmtime-archive.sh
  prepare` rebuilt its directory with only the platforms it was asked for, so a checkout prepared on macOS and then prepared for Linux (in a container
  sharing it) lost the macOS library without a message, and the next macOS build failed with `ld: library 'wasmtime' not found`. It now keeps a library
  whose manifest names the same wasmtime release and whose sha256 still matches, and names on stderr and in the manifest any it removes.
