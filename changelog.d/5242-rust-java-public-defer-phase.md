---
section: added
---
- **Rust `HostCalls::defer_phase(on)` and Java `HostCalls.deferPhase(on)` dispatch only `cleat_defer_phase` (cleat#5242).** Go's `DeferPhase` and Python's `defer_phase` already did; Rust bound the call only as the drain's module
  function `set_defer_phase` and Java only as the static `HostCalls.setDeferPhase`. It is the low-level bracket the drain makes around each deferred function, for a program that makes it itself. It tells the host only:
  the SDK's own guard flag (`defer::in_defer_phase`, `Defer.inDeferPhase()`) is not touched, and off WASM it does nothing. The drain is unchanged.
