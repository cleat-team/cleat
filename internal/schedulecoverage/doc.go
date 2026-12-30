// Package schedulecoverage is the REFERENCE admission controller for the
// non-co-located schedule coverage guard (cleat#5142, docs/design/schedule-coverage-guard.md,
// "Task 3 as built"). It is not a production managed profile: a platform deployment
// plugs its own admission service in behind the same wire protocol (protocol.go).
//
// What it does. A registry-aware worker (--coverage-controller-url) submits its resolved
// shard set, and for a split topology its plugin target, to the controller before it
// registers, starts its scheduler or opens a listener. The controller appends a ledger
// event, then calls admin.record_schedule_coverage_mark on EVERY named engine database
// through that database's narrow mark-writer login (cleat_coverage_mark_writer, EXECUTE
// on that routine only), and answers "committed" only when every mark is in. A partial
// commit is kept; a retry under the same enrollment replays the recorded evidence and
// commits the rest. Nothing here deletes or rewrites a mark: there is no clearing path.
//
// The ledger. It is an append-only JSON-lines file, <ledger-dir>/coverage-ledger.jsonl,
// fsynced before the first mark of its enrollment is attempted. It lives on the
// controller host, so a backup, restore or point-in-time recovery of an engine database
// cannot roll it back. Keep the directory off any storage that is snapshotted together
// with the engine databases. Controllers sharing one ledger directory are unsupported.
//
// Repairing a torn tail. If the controller crashed during an append, the file can end in
// an incomplete line, and the controller then refuses to open it, naming the line.
// Deleting that final line is safe: no mark is attempted until its enrolled event is
// fsynced, so an unsynced event has no mark behind it, and mark_committed events are
// audit only (a retry re-attempts every mark). A corrupt line anywhere else, a duplicate
// enrollment, or a mark_committed event for an unknown event refuses to open and is not
// repaired automatically.
//
// The generation lifecycle and the recovery barrier (task 4, "Task 4 as built"). The same
// ledger also journals generations: a fresh, never-reused incarnation and generation are
// journaled, then published as the lineage's permit through the publisher login, and a
// revocation closes admission, drains or aborts what was admitted, withdraws the row and
// fences the binding. A recovery (rollback, restore, failover, in-place, or the controller's
// own) is PrepareRecovery before the platform operation and Recover after it: fence, replay
// the marks the ledger holds and the database lacks, and reopen only inactive. Every lineage
// starts unreconciled, because a restarted controller looks like a rolled-back one. A journal
// rolled back together with every database it describes leaves nothing to detect.
//
// Lifecycle events are fsynced before the action they authorize, so the torn-tail repair
// above holds for them too: a deleted torn line has no action behind it. generation_issued
// has no INSERT after it; generation_activated leaves a row that a revoke deletes;
// generation_revoked leaves the generation revoking, and a retry repeats the withdraw and
// the fence; recovery_prepared leaves no recovery pending, so prepare again.
//
// If a recovery refuses with ErrLostHistory over a permit row, the row is left in place (it
// is the only trace of a rolled-back ledger) and its incarnation is fenced: delete it as the
// database owner, then retry the recovery.
//
// Admission (task 5, "Task 5 as built"). A co-located worker obtains an admission over
// POST /v1/admissions, /redeem and /release, answered by Controller.Admit, Redeem and
// Release. Each route authenticates a PER-LINEAGE admission token (the registry's
// admission_token_env) before it reads a body; the shared worker token and the operator
// token open none of them, so a legacy process holding a retained worker token is not an
// admitted worker. The handle on the wire is 128 random bits, never the controller's
// sequential id. A handle has a 30 s lease renewed by each successful Redeem, so a worker
// that dies costs one lease before its admission leaves the drain set, and a restart of the
// controller drops every handle (fail closed). The gate (gate.go) pairs the controller's
// Redeem with a read of the engine database's own permit, through a callback.
//
// Transport. The controller has no TLS listener and the worker client refuses a
// plaintext non-loopback URL, so as shipped it is loopback-only unless a TLS terminator
// fronts it. A terminator that answers 502 or 504 while the controller restarts is
// handled: the worker retries those statuses like 503.
package schedulecoverage
