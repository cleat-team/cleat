package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
)

// batchEntry holds a pre-computed event to be persisted.
type batchEntry struct {
	workflowID string
	step       int
	done       chan error
	params     []interface{} // matches insertEventSQL parameter order

	// payloadEncoding is what request/response were encoded as, recorded at
	// write time rather than inferred when they are read back (cleat#1319).
	// nil for an event carrying neither payload, so the column never makes a
	// claim about bytes that do not exist.
	payloadEncoding any

	// createdAt is the EVENT's timestamp, not the moment of the write. The
	// column is what LoadEventHistory reconstructs TimestampMs from, and
	// execSession.Now() reads that back, so storing the flush time here made
	// h.Now() non-deterministic across replay. See insertEventSQL's doc.
	createdAt time.Time

	// workerID and generation are the claiming worker's identity, for
	// fencing (B4). workerID == "" means the caller did not ask for fencing
	// (Engine.fencingEnabled() was false), and this entry is never held back
	// by partitionFencedBatch regardless of generation.
	workerID   string
	generation int64
}

// AdaptiveFlusher tracks the recent step rate and automatically switches
// between direct (low-rate) and batched (high-rate) event persistence.
//
// In batch mode, events accumulate in a mutex-protected slice. When the
// batch reaches maxBatch or maxWait elapses, the goroutine that triggers
// the flush does the DB work directly — no channels, no worker pool.
type AdaptiveFlusher struct {
	mu        sync.Mutex
	batchMode bool

	rateAlpha  float64
	rateEWMA   float64
	lastCount  int64
	lastSample time.Time

	enterThreshold float64
	exitThreshold  float64

	// Accumulator state (batch mode only)
	events   []batchEntry
	timer    *time.Timer
	db       *sql.DB
	tenantID string
	maxWait  time.Duration
	maxBatch int

	encryptSensitivePayloads bool
	encryption               *PayloadEncryption

	// retryWindow bounds how long a failed batch INSERT is retried. Zero means
	// DefaultFlushRetryWindow. Set through setRetryWindow rather than the
	// constructor, which already carries seven parameters and has callers.
	retryWindow time.Duration

	// Stats
	directFlushes  atomic.Int64
	batchFlushes   atomic.Int64
	batchedEvents  atomic.Int64
	totalPrepareUs atomic.Int64
	totalFlushUs   atomic.Int64
	totalMarshalUs atomic.Int64
	totalDBUs      atomic.Int64
	batchSizeTotal atomic.Int64
	batchCount     atomic.Int64
	timerFlushes   atomic.Int64
	fullFlushes    atomic.Int64
	lastReportTime time.Time
}

// The adaptive flusher's defaults. They live HERE, once: NewAdaptiveFlusher, NewTenantFlusherRegistry and the worker's --batch-flush-* flags
// each carried their own copy of these four numbers, so a change to one left the others describing a different engine (cleat#4172).
const (
	DefaultBatchFlushMaxWait   = 8 * time.Millisecond
	DefaultBatchFlushMaxSize   = 200
	DefaultBatchFlushEnterRate = 500.0
	DefaultBatchFlushExitRate  = 250.0
)

func NewAdaptiveFlusher(db *sql.DB, tenantID string, maxWait time.Duration, maxBatch int, enterThreshold, exitThreshold float64, _ int) *AdaptiveFlusher {
	if maxWait <= 0 {
		maxWait = DefaultBatchFlushMaxWait
	}
	if maxBatch <= 0 {
		maxBatch = DefaultBatchFlushMaxSize
	}
	if enterThreshold <= 0 {
		enterThreshold = DefaultBatchFlushEnterRate
	}
	if exitThreshold <= 0 {
		exitThreshold = DefaultBatchFlushExitRate
	}

	return &AdaptiveFlusher{
		db:             db,
		tenantID:       tenantID,
		rateAlpha:      0.2,
		maxWait:        maxWait,
		maxBatch:       maxBatch,
		enterThreshold: enterThreshold,
		exitThreshold:  exitThreshold,
		lastSample:     time.Now(),
	}
}

func (af *AdaptiveFlusher) SetEncryption(encrypt bool, enc *PayloadEncryption) {
	af.mu.Lock()
	defer af.mu.Unlock()
	af.encryptSensitivePayloads = encrypt
	af.encryption = enc
}

// setRetryWindow bounds how long a failed batch INSERT is retried. Zero
// restores DefaultFlushRetryWindow.
func (af *AdaptiveFlusher) setRetryWindow(d time.Duration) {
	af.mu.Lock()
	defer af.mu.Unlock()
	af.retryWindow = d
}

// retryWindowOf is how long a failed batch INSERT is retried. Zero means
// DefaultFlushRetryWindow.
//
// Read under the lock rather than touching the field directly, because
// setRetryWindow writes it under the lock and retryBatchFlush runs on the
// flushing goroutine. In practice it is set once at construction, which is
// exactly the argument that would leave a race here until somebody made it a
// per-tenant setting. flushAndNotify never calls this while holding af.mu, so
// it cannot deadlock -- see its body, which reads af.db and af.tenantID the
// same way, and takes the lock only for the scalar capture in its closing
// stats block, after every call to this.
//
// (That was written as "flushAndNotify does not hold af.mu" until cleat#2382,
// which is the same claim about the callers but no longer describes the
// callee: the stats report now takes the lock. The deadlock argument depends
// on where the call is made, not on whether the function locks at all.)
func (af *AdaptiveFlusher) retryWindowOf() time.Duration {
	af.mu.Lock()
	defer af.mu.Unlock()
	return af.retryWindow
}

// Flush is called from recordEvent. In direct mode it returns (nil, false)
// and the caller falls through to flushEvent. In batch mode it returns a
// done channel; the caller blocks on <-done until the batch is persisted.
//
// workerID and generation are the claiming worker's identity, for fencing
// (B4) -- the same values Engine.flushEvent passes to Heartbeat, threaded
// through here because a single AdaptiveFlusher batches events from every
// workflow this worker process is running, each under its own generation.
// Pass workerID == "" to opt out, matching Engine.fencingEnabled() == false.
func (af *AdaptiveFlusher) Flush(ctx context.Context, workflowID string, rec EventRecord, checksum string, workerID string, generation int64) (chan error, bool) {
	af.updateRate()

	af.mu.Lock()
	batchMode := af.batchMode
	af.mu.Unlock()

	if !batchMode {
		af.directFlushes.Add(1)
		return nil, false
	}

	t0 := time.Now()
	entry, err := af.prepareEntry(workflowID, rec, checksum)
	entry.workerID = workerID
	entry.generation = generation
	af.totalPrepareUs.Add(time.Since(t0).Microseconds())
	if err != nil {
		done := make(chan error, 1)
		done <- err
		return done, true
	}

	done := make(chan error, 1)
	entry.done = done

	af.mu.Lock()
	af.events = append(af.events, entry)
	n := len(af.events)

	if n == 1 {
		// First event in a new batch — start the timer.
		if af.timer == nil {
			af.timer = time.AfterFunc(af.maxWait, af.onTimer)
		} else {
			af.timer.Reset(af.maxWait)
		}
	}

	if n >= af.maxBatch {
		// Batch full — flush in a new goroutine so the next batch
		// can start accumulating while this one commits.
		batch := af.events
		af.events = nil
		if af.timer != nil {
			af.timer.Stop()
		}
		af.fullFlushes.Add(1)
		af.mu.Unlock()
		go af.flushAndNotify(ctx, batch)
		return done, true
	}

	af.mu.Unlock()
	return done, true
}

// onTimer is called when maxWait elapses without the batch filling up.
func (af *AdaptiveFlusher) onTimer() {
	af.mu.Lock()
	batch := af.events
	af.events = nil
	af.mu.Unlock()

	if len(batch) > 0 {
		af.timerFlushes.Add(1)
		go af.flushAndNotify(context.Background(), batch)
	}
}

// partitionFencedBatch splits batch into entries whose claim still holds
// (held) and entries whose claim was lost (lost), renewing the lease for
// every distinct (workflow_id, worker_id, generation) triple in the batch in
// one STATEMENT -- the batch-mode counterpart to Engine.flushEvent's single
// Heartbeat call (B4). A single Heartbeat call cannot fence a whole batch
// because one AdaptiveFlusher accumulates events from every workflow this
// worker process is running, each claimed under its own generation, so this
// does the same (assigned_to, generation) check for all of them at once
// instead of one at a time.
//
// One statement, not one round trip: since cleat#1677 the statement runs
// inside a transaction that sets the tenant first, because the RLS policy on
// workflow_instances raises rather than filters when it is unset. The point
// the sentence above is making survives that -- it is one query for every
// claim in the batch, not one Heartbeat per workflow.
//
// Entries with workerID == "" (fencing not requested for that entry) always
// come back in held, regardless of generation.
//
// A DISTINCT (workflow_id, worker_id, generation) triple, not just distinct
// workflow_id, in case a workflow was reaped and reclaimed within one
// worker's own batch window: an older entry for the same workflow_id under a
// stale generation must not be waved through just because a newer entry for
// the same ID, under the current generation, is also in this batch. That
// case is not expected in practice -- events for one workflow are produced by
// one goroutine, which does not keep producing them after losing its claim --
// but the query is no more expensive keyed this way, so it does not rely on
// that expectation holding.
func (af *AdaptiveFlusher) partitionFencedBatch(ctx context.Context, batch []batchEntry) (held, lost []batchEntry, err error) {
	type claim struct {
		workflowID string
		workerID   string
		generation int64
	}
	seen := make(map[claim]bool)
	var claims []claim
	for _, e := range batch {
		if e.workerID == "" {
			continue
		}
		c := claim{e.workflowID, e.workerID, e.generation}
		if !seen[c] {
			seen[c] = true
			claims = append(claims, c)
		}
	}
	if len(claims) == 0 {
		// Nothing in this batch asked to be fenced.
		return batch, nil, nil
	}

	// THE FENCE CHECK RUNS IN A TENANT-SCOPED TRANSACTION. cleat#1677.
	//
	// workflow_instances is ENABLE + FORCE ROW LEVEL SECURITY, and the policy
	// is USING (tenant_id = cleat.assert_tenant_set()) -- a function that
	// RAISES when the tenant is unset rather than filtering to nothing. On the
	// pool this statement did not return the wrong rows; it could not run at
	// all, failing with "cleat.tenant_id is not set (P0001)".
	//
	// A `WITH cfg AS (SELECT set_config(...))` CTE WAS TRIED FIRST AND DOES NOT
	// WORK HERE, which is worth recording because the two other writes in this
	// file used exactly that at the time and appeared to work. cleat#4919 later
	// measured the batch INSERT refused the same way once its plan rescanned
	// event_history, and both now set the tenant with setRLSOnFlushTx (#4923).
	// Measured against the
	// NOSUPERUSER app role, both ways:
	//
	//	cfg declared, never referenced   -> P0001, the CTE is not evaluated
	//	cfg referenced via FROM ..., cfg -> P0001 ANYWAY
	//
	// The CTE did not establish the tenant for this UPDATE's target. It
	// carried an INSERT only while the INSERT's plan did not rescan its target
	// table, and it stopped carrying the batch INSERT once that INSERT's NOT
	// EXISTS subquery was in the plan (cleat#4919). Whether the plan scans the
	// target table is the likely deciding variable here (derived, not measured
	// for the UPDATE). Preferring consistency with the neighbours over the mechanism
	// the guard actually recommends was the wrong call and the test is what
	// said so.
	valuesSQL := make([]string, len(claims))
	args := make([]interface{}, 0, len(claims)*3)
	for i, c := range claims {
		base := i * 3
		valuesSQL[i] = fmt.Sprintf("($%d::text, $%d::text, $%d::bigint)", base+1, base+2, base+3)
		args = append(args, c.workflowID, c.workerID, c.generation)
	}

	tx, terr := af.db.BeginTx(ctx, nil)
	if terr != nil {
		return nil, nil, fmt.Errorf("adaptive flusher: batch fence check: begin: %w", terr)
	}
	defer tx.Rollback()
	// setRLSOnFlushTx rather than an inline set_config, and the difference is
	// not style. The two are the same statement, but
	// postgres_rls_reachability_test.go recognises tenant establishment by
	// CALL -- beginTxWithRLS, setRLSOnTx, setRLSOnFlushTx -- so a hand-written
	// equivalent leaves the guard reporting this statement as unscoped. It
	// did, on the first version of this fix: a correct statement that the
	// guard could not see was correct is the same cost to the next reader as
	// an incorrect one.
	if serr := setRLSOnFlushTx(ctx, tx, af.tenantID); serr != nil {
		return nil, nil, fmt.Errorf("adaptive flusher: batch fence check: set tenant: %w", serr)
	}

	rows, qerr := tx.QueryContext(ctx, fmt.Sprintf(`
		WITH claims(workflow_id, worker_id, generation) AS (VALUES %s)
		SELECT wl.id
		FROM workflow_leases wl
		JOIN claims c ON wl.id = c.workflow_id AND wl.assigned_to = c.worker_id AND wl.generation = c.generation
		FOR NO KEY UPDATE OF wl
	`, strings.Join(valuesSQL, ", ")), args...)
	if qerr != nil {
		return nil, nil, fmt.Errorf("adaptive flusher: batch fence check: %w", qerr)
	}
	defer rows.Close()

	fencedOK := make(map[string]bool, len(claims))
	for rows.Next() {
		var id string
		if serr := rows.Scan(&id); serr != nil {
			return nil, nil, fmt.Errorf("adaptive flusher: batch fence check scan: %w", serr)
		}
		fencedOK[id] = true
	}
	if rerr := rows.Err(); rerr != nil {
		return nil, nil, fmt.Errorf("adaptive flusher: batch fence check rows: %w", rerr)
	}
	// cleat#3245 B2: the statement above only fences and locks; the renewal is
	// the workflow_leases write below, and it must commit or the lease is not
	// actually refreshed. rows must be drained first, which the loop above has
	// done. The FOR NO KEY UPDATE locks hold until that commit, so a reclaim
	// cannot land between the fence and the renewal. They are on
	// workflow_leases since cleat#3245 B3b: a reclaim mirrors its generation
	// bump onto that row in its own transaction, so it serializes on it, and
	// the workflow_instances row is no longer locked by a flush at all.
	if cerr := rows.Close(); cerr != nil {
		return nil, nil, fmt.Errorf("adaptive flusher: batch fence check close: %w", cerr)
	}

	// The renewal: workflow_leases.heartbeat_at for exactly the ids the fence
	// above matched (fencedOK's keys). Since cleat#3245 B2 this is the only
	// copy of heartbeat_at; it was added as a mirror when step 3 piece A found
	// this batch path had never been given one.
	if len(fencedOK) > 0 {
		ids := make([]string, 0, len(fencedOK))
		for id := range fencedOK {
			ids = append(ids, id)
		}
		if _, merr := tx.ExecContext(ctx, `
			UPDATE workflow_leases SET heartbeat_at = now() WHERE id = ANY($1)
		`, pq.Array(ids)); merr != nil {
			return nil, nil, fmt.Errorf("adaptive flusher: batch fence check: mirror lease: %w", merr)
		}
	}

	if cerr := tx.Commit(); cerr != nil {
		return nil, nil, fmt.Errorf("adaptive flusher: batch fence check commit: %w", cerr)
	}

	for _, e := range batch {
		if e.workerID == "" || fencedOK[e.workflowID] {
			held = append(held, e)
		} else {
			lost = append(lost, e)
		}
	}
	return held, lost, nil
}

func (af *AdaptiveFlusher) flushAndNotify(ctx context.Context, batch []batchEntry) {
	tStart := time.Now()

	needsFencing := false
	for _, e := range batch {
		if e.workerID != "" {
			needsFencing = true
			break
		}
	}
	if needsFencing {
		held, lostEntries, perr := af.partitionFencedBatch(ctx, batch)
		if perr != nil {
			// The fence check itself failed (a DB error, not a fence loss).
			// Fail the whole batch rather than guess which entries would
			// have been safe to write -- the same "loud rather than silently
			// downgraded" choice engine/callintent.go's intentStore makes.
			for _, entry := range batch {
				if entry.done != nil {
					entry.done <- perr
				}
			}
			return
		}
		for _, entry := range lostEntries {
			if entry.done != nil {
				entry.done <- ErrFenceLost
			}
		}
		batch = held
		if len(batch) == 0 {
			return
		}
	}

	events := make([]map[string]interface{}, len(batch))
	for i, entry := range batch {
		events[i] = batchEntryJSONRow(entry)
	}

	t0 := time.Now()
	eventsJSON, err := json.Marshal(events)
	marshalUs := time.Since(t0).Microseconds()
	af.totalMarshalUs.Add(marshalUs)
	if err != nil {
		for _, entry := range batch {
			if entry.done != nil {
				entry.done <- err
			}
		}
		return
	}

	t1 := time.Now()
	// THE TENANT IS SET BY A STATEMENT OF ITS OWN, IN THE SAME TRANSACTION. This
	// statement used to carry it in a `WITH cfg AS (SELECT set_config(...))` CTE.
	// Measured on cleat#4919 against the NOSUPERUSER app role, clause by clause, it
	// failed with `P0001 cleat.tenant_id is not set` once the
	// `NOT EXISTS (... update_received)` subquery below was part of it, and not
	// without that subquery; the identical statement succeeded once a prior
	// set_config in the same transaction had set the tenant. That is the same
	// observable ordering cleat#1677 recorded for the fence check. Why the CTE's
	// set_config arrives too late for that scan was not measured.
	//
	// It stayed latent because batch mode starts above the 500 steps/s enter rate
	// (DefaultBatchFlushEnterRate), and because no test ran these statements on
	// a non-superuser connection: the owner connection could not see the refusal
	// either, since a superuser connection bypasses RLS even under FORCE.
	//
	// It calls setRLSOnFlushTx rather than an inline set_config because
	// postgres_rls_reachability_test.go recognises tenant establishment by call.
	// Errors are returned unwrapped, because errPoolClosed compares their text.
	err = func() error {
		tx, berr := af.db.BeginTx(ctx, nil)
		if berr != nil {
			return berr
		}
		defer tx.Rollback()
		if serr := setRLSOnFlushTx(ctx, tx, af.tenantID); serr != nil {
			return serr
		}
		if _, xerr := tx.ExecContext(ctx, `
		INSERT INTO event_history (
			workflow_id, step, event_type, service, operation,
			request, response, error, duration_ms, signal_names,
			timeout_ms, signal_name, signal_payload, defer_description,
			defer_id, child_name, child_input, run_id, new_input,
			plugin_name, plugin_func, plugin_input, plugin_output, plugin_error,
			promise_name, promise_id, promise_result, promise_error,
			payload, created_at, checksum, tenant_id, payload_encoding
		)
		SELECT
			workflow_id, step, event_type, service, operation,
			request, response, error, duration_ms, signal_names,
			timeout_ms, signal_name, signal_payload, defer_description,
			defer_id, child_name, child_input, run_id, new_input,
			plugin_name, plugin_func, plugin_input, plugin_output, plugin_error,
			promise_name, promise_id, promise_result, promise_error,
			payload, created_at, checksum, tenant_id, payload_encoding
		FROM jsonb_populate_recordset(NULL::event_history, $1::jsonb)
		ON CONFLICT (tenant_id, workflow_id, step) DO UPDATE
			SET response = EXCLUDED.response, error = EXCLUDED.error,
				promise_result = EXCLUDED.promise_result, promise_error = EXCLUDED.promise_error,
				checksum = EXCLUDED.checksum, payload = EXCLUDED.payload, payload_encoding = EXCLUDED.payload_encoding,
				event_type = EXCLUDED.event_type, created_at = EXCLUDED.created_at
			WHERE event_history.event_type IN ('await_child', 'await_promise', 'await_all_children')
			  AND event_history.response IS NULL AND event_history.error IS NULL
			  AND event_history.promise_result IS NULL AND event_history.promise_error IS NULL
			  AND NOT EXISTS (SELECT 1 FROM event_history nx WHERE nx.tenant_id = event_history.tenant_id AND nx.workflow_id = event_history.workflow_id AND nx.step = event_history.step + 1 AND nx.event_type = 'update_received')
	`, string(eventsJSON)); xerr != nil {
			return xerr
		}
		return tx.Commit()
	}()
	dbUs := time.Since(t1).Microseconds()
	af.totalDBUs.Add(dbUs)
	if err != nil {
		err = retryBatchFlush(ctx, af, eventsJSON, len(batch))
		dbUs2 := time.Since(t1).Microseconds()
		af.totalDBUs.Add(dbUs2 - dbUs)
		if err != nil {
			for _, entry := range batch {
				if entry.done != nil {
					entry.done <- err
				}
			}
			return
		}
	}

	af.batchFlushes.Add(1)
	af.batchedEvents.Add(int64(len(batch)))
	af.batchSizeTotal.Add(int64(len(batch)))
	af.batchCount.Add(1)
	af.totalFlushUs.Add(time.Since(tStart).Microseconds())

	for _, entry := range batch {
		if entry.done != nil {
			close(entry.done)
		}
	}

	// Periodic report every ~5 seconds.
	//
	// lastReportTime, batchMode and rateEWMA live under af.mu: updateRate and
	// Flush take it to read or write them. flushAndNotify runs on its own
	// goroutine with the lock RELEASED -- every dispatch of it (onTimer at
	// af.onTimer, Flush's full-batch branch, Run and Shutdown) unlocks first --
	// so this report has to take it, or it reads state a concurrent updateRate
	// is rewriting.
	//
	// That read was the one the detector reported, not the write beside it: an
	// unlocked read here against updateRate's locked write of batchMode is a
	// race in production, and it only looked like a test-harness problem
	// because the counterpart that tripped the detector was the test's own
	// write of batchMode under the lock (cleat#2382). Capture the two guarded
	// scalars under the lock and log after dropping it -- every counter below
	// is an atomic and needs no lock.
	//
	// The lock also makes the due test a real check-and-set, and that is a
	// behaviour change worth naming rather than a tidy-up: `if due { ... }` used
	// to be an unlocked read-then-write, so two flushers that arrived inside the
	// same 5s window could both see it expire and both emit ADAPTIVE-STATS. Now
	// exactly one wins per window and the other skips the whole block. Found in
	// review, not by the detector -- it is a second production pair (two
	// flushAndNotify goroutines against each other) that the reported race
	// happened to hide behind.
	now := time.Now()
	af.mu.Lock()
	due := now.Sub(af.lastReportTime) >= 5*time.Second
	if due {
		af.lastReportTime = now
	}
	reportBatchMode := af.batchMode
	reportRate := af.rateEWMA
	af.mu.Unlock()

	if due {
		bc := af.batchCount.Load()
		bs := af.batchSizeTotal.Load()
		bf := af.batchFlushes.Load()
		be := af.batchedEvents.Load()
		df := af.directFlushes.Load()
		avgBatch := float64(0)
		if bc > 0 {
			avgBatch = float64(bs) / float64(bc)
		}
		avgFlush := float64(0)
		if bf > 0 {
			avgFlush = float64(af.totalFlushUs.Load()) / float64(bf)
		}
		avgMarshal := float64(0)
		if bf > 0 {
			avgMarshal = float64(af.totalMarshalUs.Load()) / float64(bf)
		}
		avgDB := float64(0)
		if bf > 0 {
			avgDB = float64(af.totalDBUs.Load()) / float64(bf)
		}
		avgPrepare := float64(0)
		if be > 0 {
			avgPrepare = float64(af.totalPrepareUs.Load()) / float64(be)
		}
		slog.Debug("ADAPTIVE-STATS",
			"batchMode", reportBatchMode,
			"rate", reportRate,
			"directFlushes", df,
			"batchFlushes", bf,
			"batchedEvents", be,
			"avgBatchSize", fmt.Sprintf("%.1f", avgBatch),
			"avgFlushUs", fmt.Sprintf("%.0f", avgFlush),
			"avgMarshalUs", fmt.Sprintf("%.0f", avgMarshal),
			"avgDBUs", fmt.Sprintf("%.0f", avgDB),
			"avgPrepareUs", fmt.Sprintf("%.0f", avgPrepare),
			"timerFlushes", af.timerFlushes.Load(),
			"fullFlushes", af.fullFlushes.Load(),
		)
	}
}

// Run is a no-op in this design — no background goroutines needed.
func (af *AdaptiveFlusher) Run(ctx context.Context) {
	<-ctx.Done()
	// Flush any remaining events on shutdown.
	af.mu.Lock()
	batch := af.events
	af.events = nil
	if af.timer != nil {
		af.timer.Stop()
	}
	af.mu.Unlock()
	if len(batch) > 0 {
		go af.flushAndNotify(context.Background(), batch)
	}
}

func (af *AdaptiveFlusher) updateRate() {
	af.mu.Lock()
	defer af.mu.Unlock()

	now := time.Now()
	if now.Sub(af.lastSample) < 100*time.Millisecond {
		return
	}

	current := atomic.LoadInt64(&freshStepCount)
	elapsed := now.Sub(af.lastSample).Seconds()

	var rate float64
	if elapsed > 0 && current >= af.lastCount {
		rate = float64(current-af.lastCount) / elapsed
	}
	af.lastCount = current
	af.lastSample = now

	if af.rateEWMA == 0 {
		af.rateEWMA = rate
	} else {
		af.rateEWMA = af.rateAlpha*rate + (1-af.rateAlpha)*af.rateEWMA
	}

	if !af.batchMode && af.rateEWMA >= af.enterThreshold {
		af.batchMode = true
		slog.Info("adaptive flusher entered batch mode", "rate", af.rateEWMA)
	} else if af.batchMode && af.rateEWMA < af.exitThreshold {
		af.batchMode = false
		slog.Info("adaptive flusher exited batch mode", "rate", af.rateEWMA)
	}
}

// errPoolClosed reports whether err is fatal because the database pool has been
// shut down. Transient errors (timeouts, deadlocks, broken connections) are
// retried; a closed pool cannot recover.
func errPoolClosed(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return msg == "sql: database is closed" || msg == "sql: connection is already closed"
}

// errIsRetryable reports whether a DB error is likely transient and worth
// retrying. Connection-level errors (ErrBadConn) are transient because the
// pool will provide a fresh connection on the next attempt. Deadlocks and
// serialization failures are also retryable. Permanent errors like a closed
// pool or syntax errors are not retried.
func errIsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errPoolClosed(err) {
		return false
	}
	// A refusal a later attempt would receive identically -- most often
	// ErrFenceLost, which is not a database failure at all. See
	// errFlushRetryPointless for why the closing "retry unknown errors" clause
	// below makes this check load-bearing rather than tidy.
	if errFlushRetryPointless(err) {
		return false
	}
	// driver.ErrBadConn — the pool dropped a bad connection; retry gets a fresh one.
	if errors.Is(err, sql.ErrConnDone) {
		return true
	}
	// PostgreSQL deadlock (40P01), serialization failure (40001),
	// MSSQL deadlock (1205), and MySQL deadlock (1213) are retryable.
	msg := err.Error()
	if strings.Contains(msg, "deadlock") || strings.Contains(msg, "serialization") || strings.Contains(msg, "could not serialize") || strings.Contains(msg, "1205") || strings.Contains(msg, "1213") || strings.Contains(msg, "was chosen as the deadlock victim") || strings.Contains(msg, "try restarting transaction") {
		return true
	}
	// Connection timeout / broken pipe — retryable.
	if strings.Contains(msg, "connection refused") || strings.Contains(msg, "broken pipe") || strings.Contains(msg, "timeout") || strings.Contains(msg, "connection reset") {
		return true
	}
	// Default: retry unknown errors — better to retry a few times than drop events.
	return true
}

// retryBatchFlush executes the batch INSERT, retrying transient errors until
// af.retryWindow has elapsed. It returns nil on success or the last error.
//
// The window replaces a fixed `maxRetries = 5`. The count was not wrong so much
// as unstatable: what an operator needs to size is how long a flush keeps
// trying, and five attempts at 50ms doubling is 750ms only until someone edits
// the base. At the default window this performs the same five attempts it
// always did -- see DefaultFlushRetryWindow.
//
// THE BATCH IS RETRIED WHOLE, which is correct here and is not a general
// property of retry. One AdaptiveFlusher batches events from every workflow of
// a tenant on this worker, so a failure is shared-fate by construction: the
// INSERT is one statement, and there is no partial success to isolate. Per-entry
// fate is decided before this, in partitionFencedBatch. cleat#1717.
func retryBatchFlush(ctx context.Context, af *AdaptiveFlusher, eventsJSON []byte, batchSize int) error {
	return retryFlushUntilDeadline(ctx, af.retryWindowOf(), fmt.Sprintf("batch flush (%d events)", batchSize), func() error {
		// Same shape as flushAndNotify's first attempt, and for the same reason:
		// see the comment there (cleat#4919). The transaction is opened PER
		// ATTEMPT, because an attempt that fails server-side leaves its
		// transaction aborted (25P02) and a later attempt must not inherit it.
		tx, err := af.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := setRLSOnFlushTx(ctx, tx, af.tenantID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO event_history (
				workflow_id, step, event_type, service, operation,
				request, response, error, duration_ms, signal_names,
				timeout_ms, signal_name, signal_payload, defer_description,
				defer_id, child_name, child_input, run_id, new_input,
				plugin_name, plugin_func, plugin_input, plugin_output, plugin_error,
				promise_name, promise_id, promise_result, promise_error,
				payload, created_at, checksum, tenant_id, payload_encoding
			)
			SELECT
				workflow_id, step, event_type, service, operation,
				request, response, error, duration_ms, signal_names,
				timeout_ms, signal_name, signal_payload, defer_description,
				defer_id, child_name, child_input, run_id, new_input,
				plugin_name, plugin_func, plugin_input, plugin_output, plugin_error,
				promise_name, promise_id, promise_result, promise_error,
				payload, created_at, checksum, tenant_id, payload_encoding
			FROM jsonb_populate_recordset(NULL::event_history, $1::jsonb)
			ON CONFLICT (tenant_id, workflow_id, step) DO UPDATE
				SET response = EXCLUDED.response, error = EXCLUDED.error,
					promise_result = EXCLUDED.promise_result, promise_error = EXCLUDED.promise_error,
					checksum = EXCLUDED.checksum, payload = EXCLUDED.payload, payload_encoding = EXCLUDED.payload_encoding,
					event_type = EXCLUDED.event_type, created_at = EXCLUDED.created_at
				WHERE event_history.event_type IN ('await_child', 'await_promise', 'await_all_children')
				  AND event_history.response IS NULL AND event_history.error IS NULL
				  AND event_history.promise_result IS NULL AND event_history.promise_error IS NULL
				  AND NOT EXISTS (SELECT 1 FROM event_history nx WHERE nx.tenant_id = event_history.tenant_id AND nx.workflow_id = event_history.workflow_id AND nx.step = event_history.step + 1 AND nx.event_type = 'update_received')
		`, string(eventsJSON)); err != nil {
			return err
		}
		return tx.Commit()
	})
}

// jsonNull converts sql.Null* types to JSON-safe values (string, int64, or nil)
// so that json.Marshal produces null instead of {"String":"","Valid":false}.
//
// NOTE: Only sql.NullString and sql.NullInt64 are handled here. If new nullable
// types are added to event_history, they need corresponding cases added here too.
func jsonNull(v interface{}) interface{} {
	switch t := v.(type) {
	case sql.NullString:
		if t.Valid {
			return t.String
		}
		return nil
	case sql.NullInt64:
		if t.Valid {
			return t.Int64
		}
		return nil
	default:
		return v
	}
}

// payloadJSONRaw converts a sql.NullString containing JSON to a json.RawMessage,
// so that json.Marshal embeds it as raw JSON rather than escaping quotes.
// This avoids double-encoding: the payload is already JSON from eventRecordToPayload.
func payloadJSONRaw(v interface{}) interface{} {
	s, ok := v.(sql.NullString)
	if ok && s.Valid {
		return json.RawMessage(s.String)
	}
	return nil
}

func (af *AdaptiveFlusher) prepareEntry(workflowID string, rec EventRecord, checksum string) (batchEntry, error) {
	af.mu.Lock()
	encrypt := af.encryptSensitivePayloads
	enc := af.encryption
	af.mu.Unlock()

	// The checksum is computed by the caller over the plaintext record, and the
	// payload is built from it here for the same reason -- see
	// encodeEventForStorage, which is the single encoding all five writers use.
	stored, err := encodeEventForStorage(rec, enc, encrypt, tenantForAAD(af.tenantID))
	if err != nil {
		return batchEntry{}, fmt.Errorf("prepare entry: %w", err)
	}
	payloadArg := stored.Payload

	params := []interface{}{
		workflowID, rec.Step, rec.EventType,
		nullStr(rec.Service), nullStr(rec.Op), nullStr(stored.Request), nullStr(stored.Response), nullStr(stored.Err),
		nullInt64(rec.DurationMs), nullStr(rec.SignalNames), nullInt64(rec.TimeoutMs),
		nullStr(rec.SignalName), nullStr(stored.SignalPayload),
		nullStr(rec.DeferDescription), nullStr(rec.DeferID),
		nullStr(rec.ChildName), nullStr(stored.ChildInput), nullStr(rec.RunID), nullStr(stored.NewInput),
		nullStr(rec.PluginName), nullStr(rec.PluginFunc), nullStr(stored.PluginInput), nullStr(stored.PluginOutput), nullStr(rec.PluginError),
		nullStr(rec.PromiseName), nullStr(rec.PromiseID), nullStr(stored.PromiseResult), nullStr(stored.PromiseError),
		payloadArg, checksum, af.tenantID,
	}
	return batchEntry{
		workflowID:      workflowID,
		step:            rec.Step,
		params:          params,
		createdAt:       eventCreatedAt(rec),
		payloadEncoding: stored.Encoding,
	}, nil
}

// batchEntryJSONRow turns one prepared batch entry into the map shape the
// batch INSERT's jsonb_populate_recordset expects for a single row -- one
// true construction shared by flushAndNotify's primary attempt and a direct
// call to retryBatchFlush (cleat#2364's engine-level test calls the latter
// to exercise retryBatchFlush's own guard clause without needing to force a
// transient DB error), rather than a second hand-written copy of this
// column list that could silently diverge the next time one is added.
func batchEntryJSONRow(entry batchEntry) map[string]interface{} {
	p := entry.params
	return map[string]interface{}{
		"workflow_id":       p[0],
		"step":              p[1],
		"event_type":        p[2],
		"service":           jsonNull(p[3]),
		"operation":         jsonNull(p[4]),
		"request":           jsonNull(p[5]),
		"response":          jsonNull(p[6]),
		"error":             jsonNull(p[7]),
		"duration_ms":       jsonNull(p[8]),
		"signal_names":      jsonNull(p[9]),
		"timeout_ms":        jsonNull(p[10]),
		"signal_name":       jsonNull(p[11]),
		"signal_payload":    jsonNull(p[12]),
		"defer_description": jsonNull(p[13]),
		"defer_id":          jsonNull(p[14]),
		"child_name":        jsonNull(p[15]),
		"child_input":       jsonNull(p[16]),
		"run_id":            jsonNull(p[17]),
		"new_input":         jsonNull(p[18]),
		"plugin_name":       jsonNull(p[19]),
		"plugin_func":       jsonNull(p[20]),
		"plugin_input":      jsonNull(p[21]),
		"plugin_output":     jsonNull(p[22]),
		"plugin_error":      jsonNull(p[23]),
		"promise_name":      jsonNull(p[24]),
		"promise_id":        jsonNull(p[25]),
		"promise_result":    jsonNull(p[26]),
		"promise_error":     jsonNull(p[27]),
		"payload":           payloadJSONRaw(p[28]),
		"checksum":          p[29],
		"tenant_id":         p[30],
		"created_at":        entry.createdAt,
		// cleat#1319: what the request/response bytes ARE, rather than a
		// guess made when they are read back. NULL for an event that
		// carries neither, so the column never claims something about
		// bytes that do not exist.
		"payload_encoding": entry.payloadEncoding,
	}
}

func (af *AdaptiveFlusher) InBatchMode() bool {
	af.mu.Lock()
	defer af.mu.Unlock()
	return af.batchMode
}

func (af *AdaptiveFlusher) GetRate() float64 {
	af.mu.Lock()
	defer af.mu.Unlock()
	return af.rateEWMA
}

func (af *AdaptiveFlusher) Stats() (int64, int64, int64) {
	return af.directFlushes.Load(), af.batchFlushes.Load(), af.batchedEvents.Load()
}

// FlusherConfig holds the configuration for creating AdaptiveFlusher instances.
type FlusherConfig struct {
	MaxWait        time.Duration
	MaxBatch       int
	EnterThreshold float64
	ExitThreshold  float64

	// RetryWindow bounds how long a failed batch INSERT is retried. Zero means
	// DefaultFlushRetryWindow.
	RetryWindow time.Duration
}

// TenantFlusherRegistry creates and caches per-tenant AdaptiveFlusher instances.
// Each tenant gets its own rate tracking and batch accumulator, preventing
// cross-tenant interference and ensuring batch payloads carry a single tenant_id.
type TenantFlusherRegistry struct {
	mu       sync.Mutex
	flushers map[string]*AdaptiveFlusher
	db       *sql.DB
	config   FlusherConfig
	encrypt  bool
	enc      *PayloadEncryption
}

// NewTenantFlusherRegistry creates a registry that lazily provisions per-tenant
// AdaptiveFlusher instances with the given configuration.
func NewTenantFlusherRegistry(db *sql.DB, config FlusherConfig) *TenantFlusherRegistry {
	if config.MaxWait <= 0 {
		config.MaxWait = DefaultBatchFlushMaxWait
	}
	if config.MaxBatch <= 0 {
		config.MaxBatch = DefaultBatchFlushMaxSize
	}
	if config.EnterThreshold <= 0 {
		config.EnterThreshold = DefaultBatchFlushEnterRate
	}
	if config.ExitThreshold <= 0 {
		config.ExitThreshold = DefaultBatchFlushExitRate
	}
	return &TenantFlusherRegistry{
		flushers: make(map[string]*AdaptiveFlusher),
		db:       db,
		config:   config,
	}
}

// SetEncryption propagates encryption settings to the registry and all
// existing per-tenant flusher instances.
func (r *TenantFlusherRegistry) SetEncryption(encrypt bool, enc *PayloadEncryption) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.encrypt = encrypt
	r.enc = enc
	for _, af := range r.flushers {
		af.SetEncryption(encrypt, enc)
	}
}

// For returns the AdaptiveFlusher for the given tenant, creating one if it
// does not already exist. Safe for concurrent use.
//
// TODO: Add TTL-based eviction or LRU bound for transient tenants.
func (r *TenantFlusherRegistry) For(tenantID string) *AdaptiveFlusher {
	r.mu.Lock()
	defer r.mu.Unlock()
	if af, ok := r.flushers[tenantID]; ok {
		return af
	}
	af := NewAdaptiveFlusher(r.db, tenantID, r.config.MaxWait, r.config.MaxBatch,
		r.config.EnterThreshold, r.config.ExitThreshold, 0)
	af.SetEncryption(r.encrypt, r.enc)
	af.setRetryWindow(r.config.RetryWindow)
	r.flushers[tenantID] = af
	return af
}

// Remove cleans up a tenant flusher that is no longer needed.
func (r *TenantFlusherRegistry) Remove(tenantID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.flushers, tenantID)
}

// Shutdown drains all per-tenant accumulators. Call before the worker exits.
func (r *TenantFlusherRegistry) Shutdown() {
	r.mu.Lock()
	flushers := make([]*AdaptiveFlusher, 0, len(r.flushers))
	for _, af := range r.flushers {
		flushers = append(flushers, af)
	}
	r.mu.Unlock()
	for _, af := range flushers {
		af.mu.Lock()
		batch := af.events
		af.events = nil
		if af.timer != nil {
			af.timer.Stop()
		}
		af.mu.Unlock()
		if len(batch) > 0 {
			af.flushAndNotify(context.Background(), batch)
		}
	}
}
