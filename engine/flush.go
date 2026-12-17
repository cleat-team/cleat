package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/tetratelabs/wazero/api"
)

// writeResult writes a string to WASM linear memory. In the normal (wazero)
// path, it writes through the api.Memory obtained from m. In the wasmtime
// path, it uses a raw byte buffer stored in the context via
// contextWithRawMemBuf, in which case m can be nil.
func (s *execSession) writeResult(ctx context.Context, m api.Module, ptr uint32, val string, maxLen uint32) (uint32, error) {
	if rawBuf, ok := ctx.Value(wasmMemBufKey{}).([]byte); ok && rawBuf != nil {
		data := []byte(val)
		truncated := false
		if uint32(len(data)) > maxLen {
			data = data[:maxLen]
			truncated = true
		}
		// A component dispatcher's buffer is sized by this write rather than before the call (see responseBuf): grow it to exactly what is
		// about to be written, so the bounds check below is against the buffer this response needs and no more.
		if rb, ok := responseBufFrom(ctx); ok {
			rawBuf = rb.ensure(uint64(ptr) + uint64(len(data)))
		}
		// ptr comes from the guest. Unchecked, `rawBuf[ptr:]` panics for any
		// ptr past the end of linear memory -- reachable from guest code by
		// calling e.g. cleat_workflow_id with a bad output pointer, and
		// demonstrated by TestWriteResult_GuestPointerOutOfRange.
		//
		// It did not crash the worker: the recover around fn.Call in
		// backend_wasmtime.go catches it. But it surfaced as `wasmtime panic
		// in "run": runtime error: slice bounds out of range`, which reads as
		// an engine defect rather than a guest passing a bad pointer, and it
		// leaned on a recover to handle ordinary malformed guest input. The
		// wazero path returns a clean error for the same input (mem.Write
		// reports out-of-bounds), and wasmtimeWriteString in wasmtime_memory.go
		// already does exactly this check -- writeResult was the one raw-buffer
		// writer that skipped it.
		//
		// uint64 arithmetic so ptr+len cannot itself wrap.
		if uint64(ptr)+uint64(len(data)) > uint64(len(rawBuf)) {
			return 0, fmt.Errorf("writeResult: write %d bytes at ptr %d exceeds the %d-byte guest memory",
				len(data), ptr, len(rawBuf))
		}
		n := copy(rawBuf[ptr:], data)
		if tr := s.hostCallTrace; tr != nil && tr.current != nil {
			d := tr.current
			d.answerTruncated = truncated
			if strings.HasPrefix(d.Identity, "core:") {
				d.setAnswer(val[:n])
			}
		}
		if truncated {
			// The prefix is still written; see writeWasmString for why. The
			// signal is additive, so a caller that does not yet propagate it
			// behaves exactly as it did before cleat#1312.
			return uint32(n), &OutputTruncatedError{Needed: len(val), Capacity: int(maxLen)}
		}
		return uint32(n), nil
	}
	if m != nil {
		if mem := m.Memory(); mem != nil {
			return writeWasmString(mem, ptr, val, maxLen)
		}
	}
	return 0, nil
}

// writeOut is writeResult with the truncation signal turned into an errCode
// the caller can pack.
//
// EVERY host call whose success path would otherwise return errCode 0 goes
// through this, because that is the population where truncation was invisible:
// writeResult cut the value to the guest's buffer and returned only the bytes
// it wrote, so the guest got a short value and a success code and had nothing
// to compare against (cleat#1312).
//
// Sites whose errCode is ALREADY non-zero deliberately do not use it. Those
// write a human-readable error message into the output buffer alongside a real
// failure code; a truncated message is cosmetic, and overwriting the actual
// error with "output truncated" would replace a diagnosis with a symptom.
//
// A helper rather than errors.As at each of forty-odd call sites: the point of
// one expression is that the next site added cannot get it subtly different.
func (s *execSession) writeOut(ctx context.Context, m api.Module, ptr uint32, val string, maxLen uint32) (uint32, byte) {
	n, err := s.writeResult(ctx, m, ptr, val, maxLen)
	if err == nil {
		return n, 0
	}
	// The nil check on s.engine below is not defensive dressing. writeResult
	// never touched s.engine, so a great many sessions in this package are
	// constructed without one -- TestAwaitSignals_ReportsBytesWrittenNotPayloadLength
	// builds an execSession directly and segfaulted here the moment writeOut
	// started logging. Reaching through the session for a logger is a new
	// dependency and it has to tolerate what the old code never needed.
	if code, ok := asTruncation(err); ok {
		if s.engine != nil {
			s.engine.log().WarnContext(ctx, "host call output truncated",
				"workflow_id", s.workflowID, "needed", len(val), "capacity", maxLen)
		}
		return n, code
	}
	// ANY other write error means nothing usable was written (cleat#3207).
	// Before this branch existed, every non-truncation error here fell through
	// to `return n, 0` -- reporting errCode 0, SUCCESS, with whatever n
	// writeResult happened to return (always 0 on every path that produces
	// this kind of error, but forced here regardless rather than trusted).
	// errCode 0 is indistinguishable from a legitimate empty result, so a call
	// that genuinely ran on the host -- and, for a call like
	// cleat_child_workflow, recorded a real side effect -- reported a
	// successful empty response with no error anywhere. Found building the
	// Java agent client (cleat#2978): a child workflow's run ID was correctly
	// created and recorded, and the guest decoded an empty string with
	// errCode 0 because its own linear memory had not yet grown far enough to
	// cover the destination.
	if s.engine != nil {
		s.engine.log().ErrorContext(ctx, "host call output write failed",
			"workflow_id", s.workflowID, "error", err)
	}
	return 0, errCodeOutputWriteFailed
}

// insertEventSQL is the shared INSERT statement for both fast and quota paths.
//
// # Fencing is folded into this statement, not a separate round trip (B4)
//
// An earlier version of this fix called WorkflowStore.Heartbeat as a
// separate statement before this INSERT: renew the lease, then write if it
// held. That was correct -- see engine/db.go's Heartbeat doc for why the
// renew-then-write gap is safe against the reaper -- but it cost a second
// round trip on every single event, on the specific path
// docs/architecture identifies as the throughput bottleneck (~312-1,562
// claims/sec, per-step DB work as the binding constraint). It was also an
// argument for safety rather than a guarantee of it: two statements are
// never atomic with each other, even when the argument for why that is fine
// holds up.
//
// Measured, not assumed: a counting driver.Conn wrapper around the real
// Postgres test database, intercepting BeginTx/Exec/Query/Commit (each one
// real network round trip), put the tenanted flushEvent path at 4 round
// trips per event with this single-statement fence -- identical to 4 with
// fencing supplied but not required (same SQL, so this is the expected
// result, not a second data point) -- versus 8 for the discarded
// Heartbeat-then-write version reconstructed against the same database:
// Heartbeat's own beginTxWithRLS/UPDATE/Commit (4, RLS setup included) plus
// this INSERT's own BeginTx/RLS/INSERT/Commit (4). Folding the fence into
// the statement is not just cheaper reasoning, it measures out to exactly
// half the round trips on the tenanted path, and the fencing itself now
// costs nothing marginal over not fencing at all.
//
// $32/$33 (workerID/generation) fold the same (assigned_to, generation)
// check into the INSERT's own SELECT list via a WHERE clause, so a fenced
// write costs nothing beyond the write it was already making, and the fence
// and the write are the same statement -- there is no gap to argue about.
// An empty $32 is the escape hatch for every caller that does not have a
// claim to fence to (engine.fencingEnabled() false): the OR makes the WHERE
// unconditionally true, so this is exactly the unfenced INSERT it always
// was. See flushEvent's doc for how a caller that does supply $32/$33
// distinguishes "fenced out" from "this row was already terminal" when the
// statement reports zero rows affected -- the two are not the same thing,
// and this WHERE composes with, rather than replaces, the ON CONFLICT ...
// WHERE clause below that already encodes the second one.
//
// This shape -- SELECT $1, $2, ... WHERE EXISTS (...), no FROM, no CTE --
// was checked against a real PostgreSQL instance before relying on it:
// PREPARE with this exact form (placeholders repeated between the SELECT
// list and the WHERE EXISTS subquery, no explicit ::type casts) resolves
// every parameter's type from the INSERT target column list alone. That is
// not true of every INSERT ... SELECT shape -- the tenanted path below still
// cannot use a `WITH cfg AS (SELECT set_config(...))` CTE the way
// adaptive_flush.go's batch insert once did (it no longer does: cleat#4919,
// #4923), because joining a CTE into the FROM
// clause is what actually loses that inference, forcing an explicit cast per
// parameter. A bare WHERE EXISTS, with no FROM clause at all, does not have
// that problem.
// # FOR SHARE, because the fence is a read racing an open write (cleat#2244)
//
// A plain (non-locking) SELECT under PostgreSQL's default READ COMMITTED
// does not wait for an in-flight, uncommitted UPDATE on the row it reads --
// it simply returns the last COMMITTED version. ReapStaleInstances reclaims
// a stale workflow with exactly such an UPDATE, inside its own
// transaction (assigned_to = NULL, generation = generation + 1). So without
// a locking read here, a zombie worker's flush, racing a reclaim that is
// open but not yet committed, could see the PRE-reclaim (assigned_to,
// generation), pass this fence, and durably write a step -- and because a
// plain "call" event does not match the ON CONFLICT ... WHERE clause below
// (that clause only reopens await_child/await_promise/await_all_children
// rows with every outcome column still NULL), whichever writer's row for a
// step lands FIRST wins PERMANENTLY: the legitimate new owner's later write
// to the SAME step is then silently declined, replaying the zombie's stale
// result forever.
//
// Measured, not assumed, the same way as cleat#2239's DeliverSignal/purge
// race and cleat#2242's ingest/delete race: hold ReapStaleInstances' own
// UPDATE open in an uncommitted transaction and race a zombie's flushEvent
// against it. Before FOR SHARE, on PostgreSQL, the zombie's write landed in
// ~7ms with the reclaim still open, and the new owner's follow-up write to
// the same step was confirmed silently declined --
// TestFlushEvent_RacingAnOpenReclaimTransaction/postgres. FOR SHARE turns
// the EXISTS subquery into a locking read: against a row an open UPDATE
// already holds, it BLOCKS until that transaction ends, then re-reads under
// READ COMMITTED's per-statement snapshot rule and sees the now-committed
// assigned_to/generation -- so the fence correctly reports ErrFenceLost
// instead of racing past it.
//
// The row it locks is the workflow_leases row since cleat#3245 B3b, not the
// workflow_instances one. The argument carries over because every reclaim
// mirrors its (assigned_to, generation) change onto workflow_leases in its own
// transaction. A reclaim that has already written the lease row holds it, so
// this read blocks and then sees the committed change, exactly as above. One
// that has not written it yet must wait for this transaction to commit before
// it can, so the write lands strictly BEFORE the reclaim -- a worker writing
// just before it is reclaimed, which was always legitimate history. Neither
// ordering lets a write land after a committed reclaim. event_history has no
// foreign key to workflow_instances, so the insert takes no lock on that row
// either.
//
// MySQL and SQL Server do not need the same fix here, and it was measured
// rather than assumed why: PostgresStore is the only WorkflowStore that
// does NOT implement perStepEventFlusher (flush_dialect.go), so it is the
// only one whose flushEvent ever executes this statement at all --
// MySQLStore and MSSQLStore take flushEvent's earlier
// perStepEventFlusher branch, which checks the fence with a Heartbeat
// call first. Heartbeat's own UPDATE (WHERE id = ? AND assigned_to = ? AND
// generation = ?) targets the SAME ROW the reclaim's UPDATE holds, so it
// contends for that row's lock the ordinary way any two writers do,
// regardless of isolation level or RCSI -- confirmed by the same race
// harness: both dialects BLOCK until the reclaim resolves, at every
// isolation/RCSI configuration measured (mysql, mysql_read_committed,
// mssql_rcsi_on, mssql_rcsi_off), and correctly report ErrFenceLost
// afterward. A locking read is what a dialect using a non-locking read
// needs; a dialect that already fences with a write never had the gap.
//
// $34 is created_at, bound rather than NOW().
//
// LoadEventHistory reconstructs EventRecord.TimestampMs FROM created_at -- it is
// the only carrier, since the checksum payload does not include a timestamp --
// and execSession.Now() returns the previous event's TimestampMs so that time is
// deterministic across replay. With NOW() the column held the moment of the
// INSERT rather than the moment of the event, so the value read back on replay
// was later than the one the first execution saw, by however long the flush
// took. Measured at 78ms on an idle laptop; the adaptive flusher batches for up
// to 8ms plus queueing, so it is not bounded by anything useful.
//
// The consequence was that h.Now() returned a different value on replay for
// every workflow, which is what cleat vet E003 promises it does not
// ("Use h.Now() for deterministic time"), and it made SideEffect -- which
// validates the recomputed value against history -- fail any workflow that
// wrapped a clock read. store_children.go already bound the event's own
// timestamp here; this brings the two write paths into agreement.
//
// The DO UPDATE below writes created_at too, and that is the same rule applied to the other way a row gets its timestamp (cleat#4465). An await
// recorded EMPTY and answered later at the same step is an upsert OVER its pending row, and until then the update left created_at alone, so the row
// kept the time the await STARTED while the live run had read the time of the ANSWER: a replay's Now() came out earlier than the run's, and a call
// whose request carried it diverged on replay. Every writer that answers over a pending row names created_at; so does CompleteCallIntent, for the
// same reason. The checksum does not cover the timestamp, so rewriting it changes no chain.
//
// # The completion guard covers promise_result/promise_error too, not just response/error
//
// AwaitPromise (engine/promises.go) is the same suspend-then-complete
// same-step pattern as AwaitChild: a pending write with everything empty,
// then -- on the replay that finds the promise resolved -- a second write to
// the SAME step carrying the real outcome. But its outcome lives in
// PromiseResult/PromiseError, not Response/Err -- both of the latter stay
// empty on BOTH writes.
//
// LoadEventHistory does not actually need the raw response/promise_result
// COLUMNS to be current for replay correctness: it scans them, but then
// unconditionally overlays from the payload blob via populateFromPayload
// (store_events.go) for every event type that function's switch names,
// "await_child" and "promise_resolved"/"promise_rejected"/"await_promise"
// included. payload = EXCLUDED.payload alone -- already necessary for
// AwaitChild's fix -- is therefore already sufficient to make a completed
// AwaitPromise replay correctly too, and this section originally reasoned
// from the raw-column read before checking that this overlay exists.
//
// What promise_result/promise_error being absent from this guard actually
// breaks is IMMUTABILITY, and it breaks it for every completed
// AwaitPromise, not a narrow edge case: with the guard reading only
// response/error, a resolved promise's row stays "pending" by this WHERE's
// own test forever, because response and error never carry its content on
// EITHER write. Any later stray reflush of that step -- a retried batch, a
// duplicate segment append -- would then pass the guard and overwrite its
// checksum and payload, reopening cleat#1379's corruption case for this
// event type on every completion, confirmed by falsifying just this half of
// the guard: TestAPromiseStyleEventCompletesOnEveryDialect's immutability
// check fails with the stray value's checksum in place of the original's.
// The SET list also syncs the raw promise_result/promise_error columns
// themselves, for any reader that queries them directly rather than through
// LoadEventHistory's overlay.
//
// The disjunct this WHERE used to carry, comparing response to the SQL
// empty-string literal, is gone, not widened: nullStr (store_events.go)
// stores every empty string as SQL NULL on every write path in this file,
// so that comparison can never be true -- see the "That clause declines for
// EVERY existing row" comment history on this constant. Checking IS NULL
// alone says the same thing without the dead half.
//
// # event_type = EXCLUDED.event_type closes the empty-outcome residual, using a column this guard already reads
//
// This section used to say the guard "cannot tell genuinely pending from
// genuinely completed with an empty outcome" for a hand-called
// `resolve_promise(id, "")`, and called that documented-not-fixed --
// PromiseResult has no equivalent of AwaitChild's out.Result
// COALESCE(...,'{}') guarantee of non-emptiness, so response/error/
// promise_result/promise_error IS NULL genuinely cannot discriminate a
// promise resolved with "" from one never resolved at all. cleat-review
// caught that this was left open rather than closed (cleat#2333 review,
// point 4) and asked for it to be settled before the PR, not documented
// again.
//
// Checking for it surfaced a second, more basic gap the empty-value question
// was standing on: event_type ITSELF never transitioned. AwaitPromise's
// pending write records EventTypeAwaitPromise; its completing write records
// EventTypePromiseResolved or EventTypePromiseRejected (promises.go) -- a
// DIFFERENT event_type, unlike AwaitChild and AwaitAllChildren, whose pending
// and completed writes share one event_type throughout. Nothing in this SET
// list touched event_type, so the stored column stayed "await_promise"
// forever after every completing flush -- confirmed against a real database,
// not inferred: LoadEventHistory returned EventType "await_promise" on a
// workflow whose promise had genuinely resolved. That is not cosmetic:
// AwaitPromise's OWN replay logic branches on it (`if rec.EventType ==
// EventTypePromiseResolved` vs `== EventTypeAwaitPromise`, promises.go), so a
// replay of a completed await was re-entering the "still pending, re-check
// the promise store" branch and re-querying promiseStore.GetPromise on every
// single replay instead of trusting the durable outcome -- silently correct
// only for as long as the promise store's answer never changed or expired
// after the workflow first observed it.
//
// Fixing that (event_type = EXCLUDED.event_type here) also closes the
// empty-outcome residual for free, because event_type IN (...) two lines
// down never lists "promise_resolved" or "promise_rejected" -- only the
// three PENDING spellings. Once a promise's row transitions, its event_type
// no longer matches the IN(...) half of this WHERE, so the whole guard
// evaluates false and the row is immutable regardless of what
// response/error/promise_result/promise_error hold -- NULL, empty string, or
// real content, resolved or rejected, all alike. The four NULL checks stay
// necessary for AwaitChild and AwaitAllChildren, whose event_type never
// leaves the IN(...) list and whose immutability genuinely depends on
// response being guaranteed non-empty on completion -- this paragraph only
// removes AwaitPromise's dependence on that guarantee, which it never had.
//
// TestAPromiseStyleEventCompletesOnEveryDialect now asserts the stored
// EventType after completion, and a stray reflush case that resolves with ""
// then reflushes with different content, on all three dialects -- both
// regressions this paragraph would otherwise only assert in prose.
//
// # AwaitChild's ERRORED completion needed the SAME guarantee, on the other column
//
// Extending cleat-review's question to AwaitChild's own error path (not
// asked directly, but the same shape) surfaced a live gap: an AwaitChild
// completing write can set Err instead of Response (children.go, when the
// child failed), and error_msg -- unlike result -- was read with no
// COALESCE-style guarantee. admin_ops.go's ForceFail validates workflowID,
// generation, operator and errorCode, but never errorMsg, so an operator can
// force-fail a child with an empty message; childOutcomeForSettledStatus
// then returned Error == "" for it, which nullStr stores as SQL NULL --
// column-identical to AwaitChild's own pending row, on both response AND
// error. AwaitChild has no event_type escape hatch the way a resolved
// promise now does (its event_type never leaves the IN(...) list at all,
// pending or complete), so this was reachable corruption via cleat#1379's
// exact mechanism, on a path this PR's own review process exists to catch.
// Fixed at the source, matching how `result` is already COALESCEd:
// status_vocabulary.go's childOutcomeForSettledStatus now runs errMsg through
// nonEmptyChildError before returning it, so every GetChildResult
// implementation (all three dialects share this one function) is covered at
// once rather than patched per reader of ChildOutcome.Error.
//
// # event_type IN (...) is not an optimization, it is the other half of the guard
//
// TestACompletedIntentIsNotOverwrittenByALaterAppend (cleat#1379) failed
// once the response-IS-NULL widening above landed, and it is the same
// ambiguity from the opposite direction: WriteCallIntent/CompleteCallIntent
// (store_intent.go) is a SEPARATE two-phase mechanism for "call" events, and
// a call that completes with a genuinely empty response and no error is
// exactly as reachable as an AwaitPromise resolved with "" -- CompleteCallIntent
// stores it as NULL, on purpose, per that file's own WHY comment. Once
// completed that way, its row is bit-for-bit identical, in every column this
// guard could otherwise inspect, to an AwaitChild/AwaitPromise/
// AwaitAllChildren row that has never been completed at all: response,
// error, promise_result and promise_error all NULL, checksum SET (computed
// by whichever writer wrote it last). checksum cannot discriminate them
// either -- AwaitChild's PENDING flush already computes and stores a real
// checksum over the pending record itself, so checksum is never NULL on
// that path even before completion.
//
// event_type is the one column that does discriminate: only await_child,
// await_promise and await_all_children ever suspend and complete by
// re-inserting the SAME step (see each's own "no cached result, exitReplay
// to fresh" comment, which is where this list was enumerated from -- every
// other suspend-shaped call, AwaitAnyChild and AwaitSignals among them,
// records its outcome at a NEW, later step instead, so a stray reflush of
// their pending row is not a concern this WHERE needs to cover). A "call"
// row's event_type never changes, in either the ordinary write path or the
// call-intent path, so restricting the pending test to these three names is
// sufficient to leave a call-intent-completed row immutable regardless of
// how empty its outcome was, without reopening the completion this WHERE
// exists to allow for the three event types that actually need it.
const insertEventSQL = `
	INSERT INTO event_history (workflow_id, step, event_type, service, operation, request, response, error,
		duration_ms, signal_names, timeout_ms, signal_name, signal_payload,
		defer_description, defer_id, child_name, child_input, run_id, new_input,
		plugin_name, plugin_func, plugin_input, plugin_output, plugin_error,
		promise_name, promise_id, promise_result, promise_error, payload,
		checksum, created_at, tenant_id, payload_encoding)
	SELECT $1, $2, $3, $4, $5, $6, $7, $8,
		$9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19,
		$20, $21, $22, $23, $24, $25, $26, $27, $28, $29,
		$30, $34, $31, $35
	WHERE ($32 = '' OR EXISTS (
		SELECT 1 FROM workflow_leases WHERE id = $1 AND assigned_to = $32 AND generation = $33 FOR SHARE
	))
	ON CONFLICT (tenant_id, workflow_id, step) DO UPDATE SET response = EXCLUDED.response, error = EXCLUDED.error,
		promise_result = EXCLUDED.promise_result, promise_error = EXCLUDED.promise_error,
		checksum = EXCLUDED.checksum, payload = EXCLUDED.payload, payload_encoding = EXCLUDED.payload_encoding,
		event_type = EXCLUDED.event_type, created_at = EXCLUDED.created_at
		WHERE event_history.event_type IN ('await_child', 'await_promise', 'await_all_children')
		  AND event_history.response IS NULL AND event_history.error IS NULL
		  AND event_history.promise_result IS NULL AND event_history.promise_error IS NULL
		  AND NOT EXISTS (SELECT 1 FROM event_history nx WHERE nx.tenant_id = event_history.tenant_id AND nx.workflow_id = event_history.workflow_id AND nx.step = event_history.step + 1 AND nx.event_type = 'update_received')`

// setRLSOnFlushTx sets the transaction-local tenant context that the row-level
// security policies require.
//
// event_history's policy is `tenant_id = assert_tenant_set()`, and
// assert_tenant_set() raises if cleat.tenant_id is unset. Until this existed,
// no flush path set it: flushEvent wrote through e.db directly and the quota
// path opened a transaction without ever scoping it. On a superuser
// connection that is invisible, because a superuser bypasses RLS even under
// FORCE -- and a test that connects through testutil.TestDB gets one. The
// flush paths had no test on the non-superuser cleat_app role the worker
// actually serves traffic on, where every insert was rejected, and
// engine/lifecycle.go logged the rejection and carried on. See
// TestEventFlushPersistsUnderRLS.
//
// Transaction-local (set_config's third argument is true) rather than session
// level: e.db is a pool, and a session-scoped setting would outlive the
// statement and leak one workflow's tenant onto the next connection borrower.
//
// The adaptive flusher at the time set the tenant in-statement, with a `WITH
// cfg AS (SELECT set_config(...))` CTE joined into its FROM clause. That is why
// the defect was intermittent rather than total: once a workflow's event rate
// pushed the flusher into batch mode its events persisted, and below that
// threshold -- which is where most workflows live -- they did not. Only the two
// paths that bypassed the adaptive flusher were affected. The CTE carried those
// batch INSERTs only until cleat#4511 (2026-11-28) added a NOT EXISTS subquery
// that rescans event_history. After that, cleat#4919 measured the batch INSERT
// refused with P0001, and since #4923 the adaptive flusher calls this function
// too.
func setRLSOnFlushTx(ctx context.Context, tx *sql.Tx, tenantID string) error {
	_, err := tx.ExecContext(ctx, "SELECT set_config('cleat.tenant_id', $1, true)", tenantID)
	return err
}

// flushEvent persists a single event to event_history. Each step is one INSERT
// that auto-commits; no explicit transaction is needed. The checksum chain is
// tracked in-memory (execSession.lastChecksum) to avoid a DB round-trip.
//
// # Fencing (B4)
//
// This is the per-step write B4 found unfenced: a worker that stalled, was
// reaped (generation bumped, assigned_to cleared, workflow reclaimed), and
// then resumed could flush an event here and have it persist permanently,
// interleaved with its successor's writes -- even though the same worker's
// eventual FinalizeWorkflowSegment would correctly fail its own fence check
// and roll back. The event row does not roll back with it, because it was
// never in that transaction.
//
// The fence is folded into insertEventSQL itself -- see that constant's doc
// for why, and for the round-trip cost this avoids relative to an earlier,
// discarded version of this fix that called Heartbeat as a separate
// statement before every write. fenceParams returns ("", 0) when the engine
// was not constructed with both WithWorkerID and WithGeneration (see
// fencingEnabled), which the SQL's empty-$32 disjunct treats as "no fence
// requested" -- exactly the unfenced INSERT this was before B4.
//
// A fenced write can report zero rows affected for two different reasons,
// and they are not the same thing: the fence was lost, or a row already
// exists for this step and the pre-existing
//
//	ON CONFLICT ... WHERE event_history.response = '' AND error IS NULL
//
// clause declined to overwrite it (an idempotent re-flush, not a bug).
// afterFencedInsert disambiguates the rare zero-rows case with one extra
// Heartbeat call -- paid only there, not on every write, since the common
// case (a row was actually written) never reaches it.
//
// # That clause declines for EVERY existing row, not only a terminal one
//
// This paragraph used to say the clause declined because the row "already
// carries a terminal response/error", which reads as though a row with no
// outcome yet would be filled in. For a row written by any of the INSERT
// paths it would not: every one of them binds `response` through nullStr,
// which maps the empty string to NULL, so the comparison the clause makes is
// NULL against the empty string -- which is NULL, which is not true.
//
// **The paragraph then said "no write path in this repo stores the empty
// string in `response`", that was false for a day, and it is true again.**
// CompleteCallIntent and ResolveCallIntent bound `rec.Response` directly into
// `SET response = $3` with no nullStr, so a call that completed with an empty
// response stored the empty string. Measured 2026-09-12 on PostgreSQL 16:
// WriteCallIntent then CompleteCallIntent with Response="" left `response` at
// Valid=true, String="".
//
// That was not a cosmetic difference, and it is why cleat#1379 part 1 changed
// it rather than documenting it. The clause could never fire for the rows it
// was written for -- a row written without a result has response NULL, and
// `NULL = ”` is not true -- so the ONLY rows it could fire on were finished
// call-intent rows that completed with an empty response, which are exactly
// the rows it exists to leave alone. Inverted relative to this comment.
// Measured before the fix, completing an intent with an empty response and
// then appending the same step with a different one:
//
//	after re-append   response="eyJs…"  checksum UNCHANGED  payload UNCHANGED
//	VerifyWorkflowEvents -> checksum mismatch
//
// The firing was never self-healing; it could only corrupt, and `response` is
// not in shadowFields, so nothing but the checksum could see it. All six
// call-intent binds now go through nullStr.
//
// The predicate, which does not rot as writers are added: *every write path
// binds response through nullStr.* Re-derive with
//
//	grep -rn "rec.Response\|stored.Response" --include="*.go" engine/ \
//	  | grep -v _test.go | grep -E "INSERT|nullStr|SET response"
//
// Measured 2026-09-03: appending step 0 with an empty response and then
// appending step 0 again with `{"ok":true}` leaves the stored `response`
// column NULL and the stored checksum unchanged. The DO UPDATE never runs,
// for a row that an INSERT path wrote.
//
// So this is `DO NOTHING` wearing a WHERE clause -- for every row now, not
// only for the ones an INSERT path wrote -- and that is
// the *correct* behaviour -- it is what MySQL's `INSERT IGNORE` (mysql_events.go) and SQL
// Server's `WHERE NOT EXISTS` (mssql_events.go) do, so all three dialects
// agree. Left as it is rather than simplified: rewriting the hottest write
// path in the engine to change nothing is not worth the risk, and the shape
// is load-bearing documentation of what the other two do.
//
// It matters that it cannot fire, because when it did it left a stale
// checksum: the row's stored checksum was computed over the record as first
// written, and the DO UPDATE changes `response` without recomputing it. That
// is IMPROVEMENT-PLAN 3.88's defect class exactly, and cleat#1379 measured it
// happening rather than reasoning about it. A legacy row written by an older
// version holding the empty string rather than NULL is now the only way to
// reach it.
//
// On fence loss this returns ErrFenceLost rather than silently dropping the
// write. It does not abort the workflow's execution session itself -- that
// would require recordEvent (lifecycle.go) and its callers to change control
// flow on a specific error, which is a session-lifetime decision belonging to
// that code, not to the write path. What this function guarantees on its own
// is narrower and sufficient for B4: a write made under a lost fence does not
// become a permanent row. A zombie that keeps running after this returns
// ErrFenceLost keeps failing every subsequent flush and call-intent write the
// same way, and its FinalizeWorkflowSegment fails its own fence at the end
// exactly as it did before this change -- so it burns CPU until then, but it
// can no longer leave anything durable behind for its successor to collide
// with. That residual (a reaped worker is not stopped early, only prevented
// from writing) is the same trade-off CLAUDE.md's wazero section describes
// for compute-bound guests: detecting a lost lease is not the same problem as
// halting execution, and this change solves the first, not the second.
func (e *Engine) flushEvent(ctx context.Context, workflowID string, rec EventRecord, prevChecksum string) error {
	if e.db == nil || e.noPerStepFlush {
		return nil
	}
	return e.flushEventUngated(ctx, workflowID, rec, prevChecksum)
}

// flushEventUngated is flushEvent without the two early returns: it writes whether or not per-step flush is on. The gate is
// the caller's decision. flushEvent keeps it for the per-step path, and the failure-path tail (flushUnflushedEvents) calls
// this directly, because that is the one place a run with per-step flush OFF must write what it has. Everything below the gate
// is unchanged: the same fence, the same checksum chain, the same idempotent insert.
func (e *Engine) flushEventUngated(ctx context.Context, workflowID string, rec EventRecord, prevChecksum string) error {

	// Everything below this point is PostgreSQL-dialect SQL. When the store
	// says otherwise, hand the event to it instead -- see perStepEventFlusher.
	// PostgresStore does not implement the interface, so the primary dialect
	// still takes the path it always has.
	//
	// MySQLStore's and MSSQLStore's per-step insert goes through
	// appendEventsInTxOpts, a function FinalizeWorkflowSegment and
	// AppendEventHistoryBatch also call for genuinely unfenced, multi-event
	// batch writes. Folding a fence predicate into it the way insertEventSQL
	// does below would fence those other callers too, or require forking a
	// second, single-purpose insert implementation to insulate them -- see
	// flush_dialect.go's perStepEventFlusher doc for why that trade was not
	// taken. Those two dialects keep a Heartbeat-before-write check instead,
	// right here rather than inside flushEventForStep, so it reads as what it
	// is: a narrower fallback for the two dialects that cannot use the
	// single-statement form, not a parallel fencing mechanism.
	if f, ok := e.workflowStore.(perStepEventFlusher); ok {
		if e.fencingEnabled() {
			held, err := e.workflowStore.Heartbeat(ctx, workflowID, e.workerID, e.generation)
			if err != nil {
				return fmt.Errorf("flush event: fence check: %w", err)
			}
			if !held {
				return ErrFenceLost
			}
		}
		return f.flushEventForStep(ctx, workflowID, rec)
	}

	flushStart := time.Now()
	defer func() {
		if DebugTiming {
			e.log().InfoContext(ctx, "TIMING: flushEvent db tx", "workflow_id", workflowID, "step", rec.Step, "total_ms", time.Since(flushStart).Milliseconds())
		}
	}()

	// Both of these are over the PLAINTEXT record. The checksum has to be,
	// because VerifyWorkflowEvents recomputes it from the record it loads,
	// which is decrypted; and the payload has to be, because
	// populateFromPayload writes the payload's values back over the columns on
	// read, so a payload built from an encrypted record would put ciphertext
	// there. encodeEventForStorage preserves both orderings -- see its doc.
	checksum := computeEventChecksum(rec, prevChecksum)
	stored, encodeErr := encodeEventForStorage(rec, e.encryption, e.encryptSensitivePayloads, tenantForAAD(e.tenantID))
	if encodeErr != nil {
		return fmt.Errorf("flush event: %w", encodeErr)
	}
	payloadArg := stored.Payload

	fenceWorkerID, fenceGeneration := e.fenceParams()

	// Quota check path: needs explicit transaction for atomic read-then-insert.
	if e.maxQuotaEvents > 0 && e.workflowStore != nil {
		tx, err := e.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("flush event (quota): begin tx: %w", err)
		}
		defer tx.Rollback()
		if e.tenantID != "" {
			if err := setRLSOnFlushTx(ctx, tx, e.tenantID); err != nil {
				return fmt.Errorf("flush event (quota): set tenant context: %w", err)
			}
		}
		var currentCount int
		if err := tx.QueryRowContext(ctx, `SELECT event_count FROM workflow_instances WHERE id = $1`, workflowID).Scan(&currentCount); err != nil {
			return fmt.Errorf("flush event (quota): %w", err)
		}
		if currentCount-int(e.quotaExemptRows.Load()) >= e.maxQuotaEvents { // cleat#5050: the seed row is the engine's, not the guest's
			return fmt.Errorf("flush event: %w (max %d)", ErrEventQuotaExceeded, e.maxQuotaEvents)
		}
		res, err := tx.ExecContext(ctx, insertEventSQL, workflowID, rec.Step, rec.EventType,
			nullStr(rec.Service), nullStr(rec.Op), nullStr(stored.Request), nullStr(stored.Response), nullStr(stored.Err),
			nullInt64(rec.DurationMs), nullStr(rec.SignalNames), nullInt64(rec.TimeoutMs),
			nullStr(rec.SignalName), nullStr(stored.SignalPayload),
			nullStr(rec.DeferDescription), nullStr(rec.DeferID),
			nullStr(rec.ChildName), nullStr(stored.ChildInput), nullStr(rec.RunID), nullStr(stored.NewInput),
			nullStr(rec.PluginName), nullStr(rec.PluginFunc), nullStr(stored.PluginInput), nullStr(stored.PluginOutput), nullStr(rec.PluginError),
			nullStr(rec.PromiseName), nullStr(rec.PromiseID), nullStr(stored.PromiseResult), nullStr(stored.PromiseError),
			payloadArg, checksum, e.tenantID, fenceWorkerID, fenceGeneration, eventCreatedAt(rec),
			stored.Encoding)
		if err != nil {
			return fmt.Errorf("flush event (quota): %w", err)
		}
		// Commit BEFORE afterFencedInsert, not after (cleat#2244): on a
		// zero-rows result, afterFencedInsert calls Heartbeat, which UPDATEs
		// this same row on a DIFFERENT connection (s.db, not tx). insertEventSQL's
		// EXISTS subquery takes a FOR SHARE lock on that row for the
		// lifetime of tx -- committing first releases it before Heartbeat
		// asks for a conflicting lock on it, so the two can never deadlock
		// against each other. Committing an INSERT that affected zero rows
		// has no effect to lose; only the disambiguation after it needs the
		// row free.
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("flush event (quota): commit: %w", err)
		}
		return e.afterFencedInsert(ctx, res, workflowID, fenceWorkerID, fenceGeneration)
	}

	args := []any{workflowID, rec.Step, rec.EventType,
		nullStr(rec.Service), nullStr(rec.Op), nullStr(stored.Request), nullStr(stored.Response), nullStr(stored.Err),
		nullInt64(rec.DurationMs), nullStr(rec.SignalNames), nullInt64(rec.TimeoutMs),
		nullStr(rec.SignalName), nullStr(stored.SignalPayload),
		nullStr(rec.DeferDescription), nullStr(rec.DeferID),
		nullStr(rec.ChildName), nullStr(stored.ChildInput), nullStr(rec.RunID), nullStr(stored.NewInput),
		nullStr(rec.PluginName), nullStr(rec.PluginFunc), nullStr(stored.PluginInput), nullStr(stored.PluginOutput), nullStr(rec.PluginError),
		nullStr(rec.PromiseName), nullStr(rec.PromiseID), nullStr(stored.PromiseResult), nullStr(stored.PromiseError),
		payloadArg, checksum, e.tenantID, fenceWorkerID, fenceGeneration, eventCreatedAt(rec),
		stored.Encoding}

	// Tenanted path: the insert must carry the RLS context, which is
	// transaction-scoped, so it needs an explicit transaction. That costs two
	// extra round trips per event versus the auto-commit insert below. It buys
	// the insert actually happening: without it every flush on an RLS-enforced
	// connection is rejected and silently dropped.
	//
	// Fencing does not add a further round trip here, or to the untenanted
	// path below -- see insertEventSQL's doc for why the WHERE EXISTS form
	// (not a CTE) keeps this to one statement with no extra parameter casts.
	if e.tenantID != "" {
		tx, err := e.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("flush event: begin tx: %w", err)
		}
		defer tx.Rollback()
		if err := setRLSOnFlushTx(ctx, tx, e.tenantID); err != nil {
			return fmt.Errorf("flush event: set tenant context: %w", err)
		}
		res, err := tx.ExecContext(ctx, insertEventSQL, args...)
		if err != nil {
			return fmt.Errorf("flush event: %w", err)
		}
		// Commit BEFORE afterFencedInsert -- see the quota path above for why:
		// same self-deadlock, same fix, one FOR SHARE lock and one Heartbeat
		// UPDATE on a different connection either way.
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("flush event: commit: %w", err)
		}
		return e.afterFencedInsert(ctx, res, workflowID, fenceWorkerID, fenceGeneration)
	}

	// Untenanted path: single INSERT auto-commits. No explicit BEGIN/COMMIT.
	// rls-by-design: untenanted-flush-event-insert
	res, err := e.db.ExecContext(ctx, insertEventSQL, workflowID, rec.Step, rec.EventType,
		nullStr(rec.Service), nullStr(rec.Op), nullStr(stored.Request), nullStr(stored.Response), nullStr(stored.Err),
		nullInt64(rec.DurationMs), nullStr(rec.SignalNames), nullInt64(rec.TimeoutMs),
		nullStr(rec.SignalName), nullStr(stored.SignalPayload),
		nullStr(rec.DeferDescription), nullStr(rec.DeferID),
		nullStr(rec.ChildName), nullStr(stored.ChildInput), nullStr(rec.RunID), nullStr(stored.NewInput),
		nullStr(rec.PluginName), nullStr(rec.PluginFunc), nullStr(stored.PluginInput), nullStr(stored.PluginOutput), nullStr(rec.PluginError),
		nullStr(rec.PromiseName), nullStr(rec.PromiseID), nullStr(stored.PromiseResult), nullStr(stored.PromiseError),
		payloadArg, checksum, e.tenantID, fenceWorkerID, fenceGeneration, eventCreatedAt(rec),
		stored.Encoding)
	if err != nil {
		return fmt.Errorf("flush event: %w", err)
	}
	return e.afterFencedInsert(ctx, res, workflowID, fenceWorkerID, fenceGeneration)
}

// fenceParams returns the (workerID, generation) pair the fence clause in
// insertEventSQL expects -- its empty-$32-or-EXISTS disjunct, documented on
// that constant -- which is the real claim identity when
// fencingEnabled() is true, or ("", 0) -- the documented "no fence
// requested" sentinel -- otherwise.
func (e *Engine) fenceParams() (string, int64) {
	if !e.fencingEnabled() {
		return "", 0
	}
	return e.workerID, e.generation
}

// afterFencedInsert interprets the result of an insertEventSQL exec.
//
// Zero rows affected is not on its own evidence of a lost fence: the
// pre-existing ON CONFLICT ... WHERE clause also reports zero rows when the
// row already carries a terminal response/error (an idempotent re-flush,
// not a bug -- true before B4 and still true now). This disambiguates with
// one extra Heartbeat call, paid only on that rare path: fenceWorkerID == ""
// means no fence was requested, so a zero-row result can only be the
// idempotent case; otherwise, if the lease no longer holds, this is the
// zero-row result's real explanation and ErrFenceLost says so, and if the
// lease still holds, this falls back to the pre-existing "row already
// terminal" silence.
func (e *Engine) afterFencedInsert(ctx context.Context, res sql.Result, workflowID, fenceWorkerID string, fenceGeneration int64) error {
	if fenceWorkerID == "" {
		return nil
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("flush event: rows affected: %w", err)
	}
	if n > 0 {
		return nil
	}
	held, herr := e.workflowStore.Heartbeat(ctx, workflowID, fenceWorkerID, fenceGeneration)
	if herr != nil {
		return fmt.Errorf("flush event: fence check: %w", herr)
	}
	if !held {
		return ErrFenceLost
	}
	return nil
}

// runDefers invokes registered defer functions on a fresh module instance.
// Called on non-suspend errors to ensure cleanup runs even when the workflow fails.
//
// The pass is bounded as a whole, which is the part that was missing.
//
// Every caller passes context.Background() -- deliberately, so cleanup still
// happens when the workflow's own context has timed out or been cancelled
// (executor.go). The consequence nobody had measured is that each RunDefer then
// reaches configureStore with no deadline to reconcile against, so every defer
// gets a *fresh* copy of the backend-wide budget and the total scales with the
// number of defers. Measured 2026-09-01, backend timeout 2s, three runaway
// defers:
//
//	ctx with a 200ms deadline   150ms   ("199.778625ms wall-clock budget")
//	context.Background()        2.001s  ("2s wall-clock budget")
//	3 defers, Background        6.001s  -- 2s each, no ceiling
//
// On a worker that is 30s each (DefaultWasmtimeExecutionTimeout, settable with
// --wasm-instance-timeout), so a workflow registering twenty runaway defers
// held its slot for ten minutes. IMPROVEMENT-PLAN 3.31 recorded this as read
// off the code and explicitly not measured; the numbers above are that gap
// closed, and the multiplication is worse than the section predicted.
//
// One WithTimeout over the loop is the whole fix: configureStore already takes
// the tighter of ctx's remaining time and the backend's own timeout, so a
// single deadline shared by every iteration bounds both the pass and each
// defer within it, without touching the base context and therefore without
// re-coupling cleanup to the workflow's cancellation.
func (e *Engine) runDefers(ctx context.Context, wasmBytes []byte, deferrals map[string]string) {
	budget := e.deferPassBudget
	if budget <= 0 {
		budget = DefaultDeferPassBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	// NOT FOR A COMPONENT. This pass is the legacy per-defer convention: ask the backend to execute the entry point
	// "cleat_defer_<id>". For a component that is not a drain, it is a second, fresh instance: the defer's closure lives in
	// the instance the run was killed in, and a trapped component instance cannot be re-entered ("cannot enter component
	// instance", measured), so the fresh one holds nothing to run. What it does do is start CPython again (about 1.7 s for
	// Python on top of the kill), call `run` with an entry name no component honours, and -- for a guest that ignores the
	// entry key -- execute the workflow body from the top. The host dispatchers return early when there is no handler.
	// Two of runDefers' three callers (executor.go, the deadline and trap paths) pass context.Background(), which carries
	// none; the third, executeCompiled, passes a handler but is the wazero path, which cannot hold a component. That is a
	// property of the callers, not of this path, and a handler added to either of the first two would make it live. cleat#4079.
	//
	// The defers of a killed component run are therefore NOT run, and this says so instead of attempting something that
	// cannot work and logging nothing but a type mismatch. A core module is unaffected: its defers are drained in place
	// (runGuestDefersAfterKill) before this is reached, and this pass remains for the guest that exports per-defer functions.
	if wasmBytes != nil && isComponentWasm(wasmBytes) {
		if len(deferrals) > 0 {
			e.log().WarnContext(ctx, "the defers of a killed component workflow were not run: a component instance cannot be "+
				"re-entered after a trap, and a fresh instance does not hold the closures",
				"workflow_id", e.workflowID, "defers_registered", len(deferrals))
		}
		return
	}

	type defEntry struct {
		id     string
		desc   string
		stepNo int // parsed from defer ID "defer-N"
	}
	var entries []defEntry
	for id, desc := range deferrals {
		stepNo := parseDeferStepNo(id)
		entries = append(entries, defEntry{id: id, desc: desc, stepNo: stepNo})
	}
	// Sort defers in LIFO order (higher stepNo first) so the most recently
	// registered defer runs first. Uses sort.Slice for clarity.
	sort.Slice(entries, func(i, j int) bool {
		return parseDeferStepNo(entries[i].id) < parseDeferStepNo(entries[j].id)
	})
	for _, entry := range entries {
		// Use the same naming convention as invokeDefersOnTrap:
		// "cleat_defer_" + deferID so both paths find the same export.
		deferName := "cleat_defer_" + entry.id
		if wasmBytes != nil {
			// Not propagated -- cleanup is best-effort and the original failure
			// takes priority -- but logged, which it was not. This was an `if`
			// with an empty body and a comment, so a defer that never ran was
			// indistinguishable from one that ran and succeeded.
			//
			// That is not hypothetical. A defer export declared with the wrong
			// signature is rejected before it executes with "expected 0 params,
			// but passed 4", and an author would have seen their cleanup
			// quietly not happen with nothing anywhere saying so. The same
			// silence made a test in IMPROVEMENT-PLAN 3.32 pass while executing
			// nothing at all. cmd/cleat-worker's own runDefers has always
			// logged here; this brings the two into line.
			if _, err := e.RunDefer(ctx, wasmBytes, deferName, nil); err != nil {
				// A missing export is not a failed cleanup.
				//
				// This pass is the LEGACY per-defer convention: one export per
				// defer, named cleat_defer_<id>. No guest in any language
				// emits one -- `grep -rn "cleat_defer_"` finds consumers and no
				// producers -- so for every SDK-built guest this branch was
				// reached once per registered defer and said "defer execution
				// failed" about a convention the guest was never expected to
				// follow. Since #559 and #560 it could say it immediately
				// AFTER the real cleanup had succeeded, which is worse than
				// useless: an operator reading it concludes their cleanup did
				// not happen when it did.
				//
				// errors.Is, not a substring match on the message. Matching the
				// wording is the same mistake one layer up, and this repo has
				// already had a check that matched an error message rather than
				// the condition and reported a broken database as healthy.
				if errors.Is(err, ErrExportNotFound) {
					e.log().DebugContext(ctx, "no per-defer export for this defer; the guest drains its own table",
						"workflow_id", e.workflowID, "defer_id", entry.id,
						"description", entry.desc, "export", deferName)
					continue
				}
				e.log().WarnContext(ctx, "defer execution failed",
					"workflow_id", e.workflowID, "defer_id", entry.id,
					"description", entry.desc, "export", deferName, "error", err)
			}
		}
	}
}

// eventCreatedAt is the timestamp the event itself carries, falling back to now
// only if it has none. See insertEventSQL's doc for why the column must hold
// this rather than the moment of the write.
//
// cleat#2333: mysql_events.go, mssql_events.go and store_event_write.go used
// to call time.UnixMilli(rec.TimestampMs) directly, bypassing the fallback.
// MySQL's TIMESTAMP(6) column has a hard floor at 1970-01-01 00:00:01 UTC,
// one second above the epoch, so a genuinely zero TimestampMs -- every test
// fixture in this package that builds an EventRecord literal without
// setting it, which INSERT IGNORE was silently swallowing the resulting
// Error 1292 for -- became a hard INSERT failure once cleat#2333 replaced
// IGNORE with a real conditional completion. No production caller sends
// TimestampMs == 0 (lifecycle.go's recordEvent always stamps one), but a
// zero timestamp should not be able to fail a workflow on one dialect only
// because a column type on that dialect happens to reject the epoch --
// routing all three dialects' per-step writers through this same helper
// closes that regardless of which side (test fixture debt or a future
// caller) a zero ever comes from.
func eventCreatedAt(rec EventRecord) time.Time {
	if rec.TimestampMs > 0 {
		return time.UnixMilli(rec.TimestampMs)
	}
	return time.Now()
}

// flushUnflushedEvents writes, on a FAILED execution, the events recorded while per-step flush was off. cleat#4079.
//
// With per-step flush on, every event is durable as it is recorded, so a killed or failed run's history is already in the
// database when the worker writes the terminal failure. With it off the engine writes nothing as it goes and relies on the
// worker's finalization at segment end, which a failed run never reaches: FailWorkflow takes no events. Measured on all three
// dialects, a guest killed after two events left 0 of 2 in the database with the flag off and 2 of 2 with it on. This makes the
// flag-off failure path behave like the flag-on one: the same fenced, chained, idempotent writer (flushEventUngated), run before
// Execute returns, so the worker's terminal write always lands after it.
//
// Called from a defer on Execute's named results, so it covers EVERY terminal error return (the epoch kill, the instruction
// limit, a trap, a host error, a guest that returns an error), not one branch.
//
//   - A fence lost here means another worker owns the run now. Nothing more is written, and the error Execute returns is the
//     fence error, not the guest's, so the worker does not report a failure for a run it no longer owns. The first fenced insert
//     is what finds out, so a bumped generation writes nothing at all.
//   - Idempotent: the insert is ON CONFLICT (tenant_id, workflow_id, step) DO UPDATE ... WHERE <a pending await event>, a WHERE that
//     cannot fire for a settled step, so an event a partial earlier flush already wrote is a no-op and not a duplicate. (The
//     MySQL and SQL Server writers reach the same result through their own per-step insert.) Pinned by
//     TestAnEventTheTailWritesAgainIsNotDuplicated.
//   - Any other write error is logged and the guest's own error stands. The run has already failed, and a history that could not
//     be written is the situation before this change, not a new one.
func (s *execSession) flushUnflushedEvents(errp *error) {
	if errp == nil || *errp == nil || len(s.unflushed) == 0 || s.engine == nil || s.engine.db == nil || !s.engine.noPerStepFlush {
		return
	}
	// Not the execution's context: that is already cancelled or timed out in exactly the case this exists for.
	ctx := context.Background()
	pending := s.unflushed
	s.unflushed = nil
	for _, u := range pending {
		u := u
		ferr := retryFlushUntilDeadline(ctx, s.engine.flushRetryWindow, "failure-path flush", func() error {
			return s.engine.flushEventUngated(ctx, s.workflowID, u.rec, u.prev)
		})
		if ferr == nil {
			continue
		}
		if errors.Is(ferr, ErrFenceLost) {
			s.engine.log().DebugContext(ctx, "failure-path flush: fence lost, workflow reassigned to another worker; nothing more written",
				"workflow_id", s.workflowID, "step", u.rec.Step)
			*errp = fmt.Errorf("host: workflow %s: %w (the run had failed with: %v)", s.workflowID, ErrFenceLost, *errp)
			return
		}
		s.engine.log().ErrorContext(ctx, "failure-path flush failed; the failed run's history is incomplete",
			"workflow_id", s.workflowID, "step", u.rec.Step, "event_type", u.rec.EventType, "error", ferr)
		return
	}
}
