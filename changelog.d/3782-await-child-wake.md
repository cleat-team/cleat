---
section: fixed
---
- **A parent awaiting a child that had already finished slept the 30 s fallback wake instead of resuming at once (cleat#3782).** A child that completed while its parent was still
  `running` (after the parent read the child as unfinished, before the parent's segment ended) woke nothing, because the completion wakes only a parent that is `ready` or
  `suspended`, and the parent then suspended with a wake 30 s out. The parent's finalize now checks, inside its own transaction, whether an awaited child (`await_child`,
  `await_any_child`, `await_all_children`) has already settled, and brings its wake forward to now when it has; the worker polls for it at once. A child that is still running keeps
  the 30 s fallback, which is unchanged. A child that fails, is terminated or cancelled after the parent suspended still wakes the parent only at the fallback.
