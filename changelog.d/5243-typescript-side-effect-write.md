---
section: added
---
- **TypeScript `ctx.sideEffectWrite(text)` dispatches only the side-effect write (cleat#5243).** Go's `SideEffectWrite` and Python's `host_side_effect` already did; `ctx.sideEffect`
  asks the host for the recorded value first and has no member that writes alone. The text is recorded as given (it is not JSON-encoded) and the promise resolves with the
  text the host recorded, which on a replay is the recorded one. `ctx.sideEffect` is unchanged and is still the member to use.
