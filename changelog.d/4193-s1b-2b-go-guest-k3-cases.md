---
section: added
---
- **Cross-SDK host-call conformance: the Go script guest and the K3 read cases (cleat#4193).** `tests/hostcalls` now builds a Go script guest, runs it through the real engine and the real Wasmtime backend with `CLEAT_HOSTCALLS_SDK=go`, and checks 17 whole case files (the K3 reads) against hand-written expected traces, in fresh, replay and defer-segment modes. The four identities Go never dispatches (`uuid`, `json_parse`, `json_stringify`, `interrupt_requested`) report `unsupported`, declared, and earn no credit.
