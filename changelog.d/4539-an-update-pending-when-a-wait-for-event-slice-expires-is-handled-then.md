---
section: fixed
---
- **An update pending when a slice of a Go `WaitForEvent` expired was handled only when the wait returned (cleat#4539, part 2).** The host now tells the SDK at that
  wake, before the next wait is recorded, so the handler runs then and the caller's promise resolves; the wait still ends at its **original deadline**. The same
  applies to an update already pending when the wait starts. On a run the worker holds in memory it is handled at the held slice's expiry too (MEASURED, cleat#4749); one that arrives mid-slice there used to wait for the slice's end, up to one slice late, and is now handled at its arrival (cleat#4750, see that entry). A history written this way replays from the history alone, with the update store emptied or holding another request. The Python SDK is unchanged by it; each other SDK's entry describes its own coverage. This is the engine's check F (cleat#4746), MEASURED with a Go guest and a cgo guest there; for the TypeScript SDK it is MEASURED for a wait that starts with an update pending and READ, not measured, for a slice that expires.
