---
section: fixed
---
- **A Rust workflow's own defer drain now stops at a defer body that suspends, and finishes on the wake (cleat#4183).**
  Before this change the drain the `#[cleat_entry]` wrapper runs carried on past a body that suspended (a durable
  sleep, say): the defers registered before it ran in the segment that suspended, ahead of the suspending body's own
  remaining work, and on the wake that body's post-sleep call never reached the host (measured 2026-12-14 with
  `TestRustDeferSuspensionRule`'s fixture). The drain the host runs (a defer segment, or after a
  kill) still continues past a suspending body. When the stopped drain is in a defer segment (a terminated workflow),
  the bodies it had not started stay in the table and the host drain that follows runs them once; in an ordinary
  segment the replay on the wake re-registers them. The rule every SDK follows is ABI.md §2.10c.
