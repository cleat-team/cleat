---
section: added
---
- Workers now report `cleat_workflow_guest_linear_memory_bytes`, a Prometheus histogram of peak core Wasmtime guest linear memory by workflow definition name and language (cleat#4202). Each invocation with a readable `memory` export contributes one sample at exit.
