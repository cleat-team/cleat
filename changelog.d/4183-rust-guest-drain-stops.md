---
section: fixed
---
- **A Rust workflow's own defer drain now stops at a defer body that suspends, and finishes on the wake (cleat#4183).**
  Before this change the drain the `#[cleat_entry]` wrapper runs carried on past a body that suspended (a durable
  sleep, say): the defers registered before it ran in the segment that suspended, ahead of the suspending body's own
  remaining work, and on the wake that body's post-sleep call never reached the host (measured 2026-12-14 with
  `TestRustDeferSuspensionRule`'s fixture). The drain the host runs (a defer segment, or after a kill) still continues
  past a suspending body. One consequence, read from the
  code and not measured: if a workflow is terminated while a defer body is mid-sleep in its own drain, the defer
  segment's replay stops at that body, drops the older defers, and the host drain then finds an empty table, so
  the older defers are not run at all (before, they had already run early). This is a gap in the rule itself, and
  Go's drain has the same shape. The rule every SDK follows is ABI.md §2.10c.
