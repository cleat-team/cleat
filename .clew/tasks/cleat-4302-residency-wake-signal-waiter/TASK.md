cleat#4302 Residency: wake a held signal waiter at once (same-worker Nudge, Postgres NOTIFY)

Issue cleat#4302 (read in full): the store poll (2b-i) is the correctness path; this is the strictly additive latency optimisation on top:
1. ResidentSet.Nudge, the same-worker fast path: when handleSignal (cmd/cleat-worker/server.go) delivers a signal for a workflow held in THIS process, wake that run's recheck immediately. A nudge for a run not waiting must be a no-op.
2. Postgres NOTIFY: DeliverSignal already issues pgNotify and the worker has a cleat_dispatch listener (cmd/cleat-worker/notify.go). Read how the listener fans out and what it is keyed on; a notification should trigger an immediate recheck of the held signal waiters.
Constraints: never the only path - with the listener down, or on MySQL and SQL Server, the poll bounds the wake as today.

Done when: a signal delivered on the same worker, and on another worker over Postgres, resumes a held run measurably sooner than the interval (compare measured latencies, not an absolute time), and with the listener killed the run still resumes within one interval. Show a mutant (disable Nudge / the notification trigger) where the latency improvement disappears and the poll-only path still passes.

## Acceptance
- `Refs #4302` on its own line; READY PR; body with summary, verification (measured comparison + mutant), Deviations (or none), Not done; changelog fragment; skip-ledger fragments for any skipping test; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
