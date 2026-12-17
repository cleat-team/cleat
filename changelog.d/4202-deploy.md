---
section: added
---
- **`cleat deploy --max-memory-mb N` lowers guest linear memory for a workflow version (cleat#4202).** Omit the flag or pass zero to restore the worker default on redeploy. Worker HTTP validates against the worker's configured default. Direct database deployments use the built-in 256 MiB cap, and execution still clamps to the worker's configured default. Deploy rejects C# requests below the measured 52 MiB .NET startup minimum. PostgreSQL deploy roles using column-level grants need INSERT and UPDATE on `workflow_defs.max_memory_mb`.
