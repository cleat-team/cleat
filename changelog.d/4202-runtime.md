---
section: added
---
- **Workers enforce workflow definitions' guest memory limits on fresh Wasmtime executions (cleat#4202).** Unset limits and requests above the worker's configured limit use the worker's limit.
