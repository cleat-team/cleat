---
section: added
---
- **C# `HostCalls.DeferPhase(bool on)` dispatches only `durable-defer-phase` (cleat#5206).** Go's `DeferPhase`, Python's `defer_phase`, Rust's `defer_phase` and Java's `deferPhase` already did; C# bound the call only as the internal `HostCalls.SetDeferPhase`. It is the low-level bracket the drain makes around each deferred body, for a program that makes it itself. It tells the host only: the SDK's own guard flag (`DeferTable.InDeferPhase`, which `ContinueAsNew` consults) is not touched. The drain is unchanged.
