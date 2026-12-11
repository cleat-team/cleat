package engine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/cleat-team/cleat/engine/testutil"
)

// The adaptive flusher's batch writes run under row-level security. cleat#4919.
//
// WHAT WAS WRONG. flushAndNotify and retryBatchFlush each wrote the batch with ONE
// statement that carried the tenant in a `WITH cfg AS (SELECT set_config(...))`
// CTE. Measured on cleat#4919 against the NOSUPERUSER app role, clause by clause,
// the statement failed with `P0001 cleat.tenant_id is not set` once its
// `ON CONFLICT ... DO UPDATE ... WHERE ... NOT EXISTS (SELECT 1 FROM event_history
// nx ... nx.event_type = 'update_received')` subquery was part of it, and not
// without that subquery. A prior set_config in the same transaction made the
// identical statement succeed. Why the CTE's set_config arrives too late for the
// subquery's scan was not measured; the ORDERING is what is established, and it
// is the same ordering cleat#1677 recorded for the fence check. The fix is the
// one that path took: an explicit transaction that sets the tenant first.
//
// THE ROLE IS THE WHOLE TEST. testutil.TestDB is a superuser and PostgreSQL
// exempts superusers from row-level security, so a version of this test written
// against it passes with or without the fix. Every flusher below writes through
// the NOSUPERUSER role from testutil.OpenPostgresRLSTestDB.
//
// THE STATEMENT IS THE PRODUCTION ONE. The tests call flushAndNotify and
// retryBatchFlush themselves, with a batch entry built by prepareEntry, so the
// statement carries its real `NOT EXISTS (... update_received)` clause. A trimmed
// statement without it passes either way and is not a reproduction.
//
// WHICH ATTEMPT WROTE THE ROW. flushAndNotify falls through to retryBatchFlush
// when its own statement fails, so a defect in only the first attempt's copy is
// rescued by the retry's copy and every outcome the caller can see is a success.
// batchInsertRecorder records the result of each INSERT the flusher's pool ran so
// the first attempt can be asserted on its own.

// batchInsertRecorder is shared by every connection of the recorded pool.
type batchInsertRecorder struct {
	mu sync.Mutex
	// inserts is the result (nil included) of each INSERT INTO event_history the
	// pool executed, in order. An injected failure is not appended.
	inserts []error
	// failNext, when set, makes the next INSERT INTO event_history run
	// `SELECT 1/0` on the same connection instead and return that error. Inside a
	// transaction that aborts the transaction server-side (25P02 for everything
	// after it), which is what a transient server error does.
	failNext atomic.Bool
}

func (r *batchInsertRecorder) reset() {
	r.mu.Lock()
	r.inserts = nil
	r.mu.Unlock()
}

func (r *batchInsertRecorder) snapshot() []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]error(nil), r.inserts...)
}

type batchInsertConnector struct {
	driver.Connector
	rec *batchInsertRecorder
}

func (c *batchInsertConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &batchInsertConn{Conn: conn, rec: c.rec}, nil
}

// batchInsertConn forwards every optional interface pq implements, through a
// checked assertion, so wrapping the connection does not change how database/sql
// drives it. READ: pq v1.12.3 implements all of them, so the fallbacks are never
// taken today.
type batchInsertConn struct {
	driver.Conn
	rec *batchInsertRecorder
}

func (c *batchInsertConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	ex, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	if !strings.Contains(q, "INSERT INTO event_history") {
		return ex.ExecContext(ctx, q, args)
	}
	if c.rec.failNext.CompareAndSwap(true, false) {
		return ex.ExecContext(ctx, "SELECT 1/0", nil)
	}
	res, err := ex.ExecContext(ctx, q, args)
	c.rec.mu.Lock()
	c.rec.inserts = append(c.rec.inserts, err)
	c.rec.mu.Unlock()
	return res, err
}

func (c *batchInsertConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	qr, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return qr.QueryContext(ctx, q, args)
}

func (c *batchInsertConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, q)
}

func (c *batchInsertConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, o)
}

func (c *batchInsertConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *batchInsertConn) CheckNamedValue(nv *driver.NamedValue) error {
	if v, ok := c.Conn.(driver.NamedValueChecker); ok {
		return v.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

func (c *batchInsertConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *batchInsertConn) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

type batchFlushRLSRig struct {
	store  WorkflowStore
	rec    *batchInsertRecorder
	af     *AdaptiveFlusher
	wfID   string
	t0     int64
	tenant string
}

const batchFlushRLSTenant = "d4919000-4919-4919-8919-d49190004919"

// setupBatchFlushRLS builds a flusher that writes through the NOSUPERUSER role and
// a history whose rows make the `DO UPDATE ... WHERE ... NOT EXISTS` branch run
// against real rows.
func setupBatchFlushRLS(t *testing.T) *batchFlushRLSRig {
	t.Helper()
	ctx := context.Background()
	tenant := batchFlushRLSTenant

	adminDB := testutil.TestDB(t, testutil.DialectPostgres)
	t.Cleanup(func() { adminDB.Close() })
	testutil.SetupFullSchema(t, adminDB, testutil.DialectPostgres)
	testutil.CleanupPostgresTestData(t, adminDB)
	t.Cleanup(func() { testutil.CleanupPostgresTestData(t, adminDB) })

	rlsDB := testutil.OpenPostgresRLSTestDB(t, adminDB)
	t.Cleanup(func() { rlsDB.Close() })

	// The recorded pool is on the database adminDB is on, as the NOSUPERUSER
	// role. testutil does not export the DSN of its RLS pool, so it is rebuilt
	// the way OpenPostgresRLSTestDB builds it.
	var dbName string
	if err := adminDB.QueryRowContext(ctx, `SELECT current_database()`).Scan(&dbName); err != nil {
		t.Fatalf("reading the database adminDB is on: %v", err)
	}
	base := testutil.PostgresTestDSN()
	if !strings.HasPrefix(base, "postgres://") && !strings.HasPrefix(base, "postgresql://") {
		t.Fatalf("the PostgreSQL test DSN is not URL form, which testutil.PostgresRLSDSN needs")
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse the PostgreSQL test DSN: %v", err)
	}
	u.Path = "/" + dbName
	dsn, err := testutil.PostgresRLSDSN(u.String())
	if err != nil {
		t.Fatalf("derive the RLS role DSN: %v", err)
	}
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		t.Fatalf("pq.NewConnector: %v", err)
	}
	rec := &batchInsertRecorder{}
	appDB := sql.OpenDB(&batchInsertConnector{Connector: connector, rec: rec})
	t.Cleanup(func() { appDB.Close() })
	if err := appDB.PingContext(ctx); err != nil {
		t.Fatalf("the recorded pool cannot connect: %v", err)
	}
	var appDBName string
	if err := appDB.QueryRowContext(ctx, `SELECT current_database()`).Scan(&appDBName); err != nil || appDBName != dbName {
		t.Fatalf("the recorded pool is on database %q (err %v), want %q", appDBName, err, dbName)
	}

	// Seed through rlsDB so seeding never touches the recorder.
	store := NewPostgresStore(rlsDB).WithTenant(tenant)
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{
		Name: "batch-tenant", Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d},
		ABIVersion: 1, MinVersion: 1,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}
	wfID := fmt.Sprintf("batch-tenant-%d", time.Now().UnixNano())
	if _, _, err := store.StartNewRun(ctx, wfID, "batch-tenant", 1, json.RawMessage(`{}`), "", tenant, 0); err != nil {
		t.Fatalf("StartNewRun: %v", err)
	}
	if h, err := store.LoadEventHistory(ctx, wfID); err != nil || len(h) != 0 {
		t.Fatalf("PRECONDITION FAILED: a fresh run already has %d history rows (err %v); the seeded steps below assume none", len(h), err)
	}
	t0 := time.Now().UnixMilli() - 20000
	for _, r := range []EventRecord{
		{Step: 0, EventType: EventTypeAwaitChild, RunID: "r1", TimestampMs: t0},
		{Step: 1, EventType: EventTypeUpdateReceived, UpdateHandlerName: "bump", UpdatePayload: `{}`, UpdateRequestID: "u1", UpdateInterruptsWait: true, TimestampMs: t0 + 10},
		{Step: 2, EventType: EventTypeUpdateCompleted, UpdateRequestID: "u1", Response: `{}`, TimestampMs: t0 + 20},
		{Step: 3, EventType: EventTypeAwaitChild, RunID: "r1", TimestampMs: t0 + 30},
	} {
		if err := store.AppendEventHistoryBatch(ctx, wfID, []EventRecord{r}); err != nil {
			t.Fatalf("seed step %d: %v", r.Step, err)
		}
	}

	// THE PRECONDITION, checked rather than assumed, and ONLY NOW: a policy's USING
	// clause is a row predicate, so against an empty table it is never evaluated
	// and an unscoped read succeeds under any role. event_history holds four rows
	// here. An unscoped read must RAISE on both connections, or nothing below is
	// measuring row-level security.
	for name, db := range map[string]*sql.DB{"the recorded pool": appDB, "the plain RLS pool": rlsDB} {
		var n int
		perr := db.QueryRowContext(ctx, `SELECT count(*) FROM event_history`).Scan(&n)
		if perr == nil {
			t.Fatalf("PRECONDITION FAILED: an unscoped read of event_history succeeded on %s (count %d), so it does not enforce row-level security", name, n)
		}
		if !strings.Contains(perr.Error(), "tenant_id is not set") {
			t.Fatalf("PRECONDITION FAILED: the unscoped read on %s failed for another reason: %v", name, perr)
		}
	}

	af := NewAdaptiveFlusher(appDB, tenant, DefaultBatchFlushMaxWait, 1, 0, 0, 0)
	// Batch mode, as the task states it. flushAndNotify and retryBatchFlush do not
	// consult it; it is set so the flusher is in the state the defect lives in.
	af.mu.Lock()
	af.batchMode = true
	af.mu.Unlock()
	af.setRetryWindow(200 * time.Millisecond) // a red run is short

	return &batchFlushRLSRig{store: store, rec: rec, af: af, wfID: wfID, t0: t0, tenant: tenant}
}

func (r *batchFlushRLSRig) entry(t *testing.T, rec EventRecord) batchEntry {
	t.Helper()
	e, err := r.af.prepareEntry(r.wfID, rec, computeEventChecksum(rec, ""))
	if err != nil {
		t.Fatalf("prepareEntry: %v", err)
	}
	return e
}

func (r *batchFlushRLSRig) body(t *testing.T, rec EventRecord) []byte {
	t.Helper()
	b, err := json.Marshal([]map[string]interface{}{batchEntryJSONRow(r.entry(t, rec))})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

// batchFlushWrite is one shape of write, with what must be true of the history
// after it.
type batchFlushWrite struct {
	name   string
	rec    func(r *batchFlushRLSRig) EventRecord
	assert func(t *testing.T, r *batchFlushRLSRig)
}

func batchFlushWrites() []batchFlushWrite {
	const why = " (cleat#4919: the batch statement's NOT EXISTS scan of event_history ran without the tenant)"
	return []batchFlushWrite{
		{
			// No row behind it: the INSERT takes the no-conflict path. Whether this
			// shape fails on the unfixed statement is read off the red run.
			name: "a fresh step lands",
			rec: func(r *batchFlushRLSRig) EventRecord {
				return EventRecord{Step: 10, EventType: EventTypeSideEffect, Response: `{"v":1}`, TimestampMs: r.t0 + 8000}
			},
			assert: func(t *testing.T, r *batchFlushRLSRig) {
				if got := staleChildRow(t, r.store, r.wfID, 10); got.EventType != EventTypeSideEffect || got.Response != `{"v":1}` {
					t.Errorf("the fresh step 10 is %q with response %q, want side_effect with {\"v\":1}"+why, got.EventType, got.Response)
				}
			},
		},
		{
			// The control that the NOT EXISTS subquery saw update_received at step 1
			// UNDER THIS TENANT. If it saw nothing the stray answer would land.
			name: "the stray answer over the stale row is refused",
			rec: func(r *batchFlushRLSRig) EventRecord {
				return EventRecord{Step: 0, EventType: EventTypeAwaitChild, RunID: "r1", Response: `{"ok":true}`, TimestampMs: r.t0 + 9000}
			},
			assert: func(t *testing.T, r *batchFlushRLSRig) {
				if got := staleChildRow(t, r.store, r.wfID, 0); got.Response != "" || got.TimestampMs != r.t0 {
					t.Errorf("the stray answer over the stale row landed: step 0 response %q at %+dms. "+
						"The NOT EXISTS subquery did not see the update_received row behind it", got.Response, got.TimestampMs-r.t0)
				}
			},
		},
		{
			name: "the live answer lands",
			rec: func(r *batchFlushRLSRig) EventRecord {
				return EventRecord{Step: 3, EventType: EventTypeAwaitChild, RunID: "r1", Response: `{"ok":true}`, TimestampMs: r.t0 + 9000}
			},
			assert: func(t *testing.T, r *batchFlushRLSRig) {
				if got := staleChildRow(t, r.store, r.wfID, 3); got.Response != `{"ok":true}` {
					t.Errorf("the answer over the LIVE wait did not land: response %q"+why, got.Response)
				}
			},
		},
	}
}

// TestTheBatchFlushRetryCarriesItsTenant reaches retryBatchFlush's copy of the
// statement directly, as #2364's test does, because it runs only after a first
// failure.
func TestTheBatchFlushRetryCarriesItsTenant(t *testing.T) {
	r := setupBatchFlushRLS(t)
	ctx := context.Background()
	for _, w := range batchFlushWrites() {
		w := w
		t.Run(w.name, func(t *testing.T) {
			rec := w.rec(r)
			if err := retryBatchFlush(ctx, r.af, r.body(t, rec), 1); err != nil {
				t.Fatalf("retryBatchFlush under row-level security returned: %v\n\ncleat#4919: its statement carried the tenant in a CTE that took effect too late for the NOT EXISTS scan", err)
			}
			w.assert(t, r)
		})
	}
}

// TestTheBatchFlushCarriesItsTenant reaches flushAndNotify's own copy.
func TestTheBatchFlushCarriesItsTenant(t *testing.T) {
	r := setupBatchFlushRLS(t)
	ctx := context.Background()
	for _, w := range batchFlushWrites() {
		w := w
		t.Run(w.name, func(t *testing.T) {
			e := r.entry(t, w.rec(r))
			e.done = make(chan error, 1) // workerID stays empty: the fence check is not this test's subject
			r.rec.reset()
			r.af.flushAndNotify(ctx, []batchEntry{e})
			select {
			case err, ok := <-e.done:
				if ok {
					t.Fatalf("flushAndNotify under row-level security reported %v (cleat#4919)", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatalf("flushAndNotify never answered its entry")
			}
			// A success on done is not yet a success of THIS function's statement: a
			// failed first attempt falls through to retryBatchFlush, whose copy
			// can land the row. The first INSERT itself must have returned nil.
			ins := r.rec.snapshot()
			if len(ins) == 0 {
				t.Fatalf("the recorder saw no INSERT INTO event_history, so it cannot say which statement wrote the row")
			}
			if ins[0] != nil {
				t.Errorf("flushAndNotify's first attempt failed with %v and the retry rescued it (%d INSERTs seen). "+
					"cleat#4919: this function's own statement is the one that is broken", ins[0], len(ins))
			}
			if len(ins) != 1 {
				t.Errorf("the recorder saw %d INSERTs, want exactly the first attempt's", len(ins))
			}
			w.assert(t, r)
		})
	}
}

// TestTheBatchFlushRetryOpensAFreshTransactionPerAttempt is the known-positive
// for where the retry's transaction lives. An attempt that fails server-side
// leaves its transaction aborted, so a transaction opened OUTSIDE the retried
// closure would fail every later attempt with 25P02 until the window ran out.
// The injected failure is a real server-side one (SELECT 1/0, 22012) on the open
// transaction's connection, and errIsRetryable retries it by its default clause.
func TestTheBatchFlushRetryOpensAFreshTransactionPerAttempt(t *testing.T) {
	r := setupBatchFlushRLS(t)
	ctx := context.Background()
	r.af.setRetryWindow(2 * time.Second) // a 50ms backoff fits comfortably
	rec := EventRecord{Step: 11, EventType: EventTypeSideEffect, Response: `{"v":2}`, TimestampMs: r.t0 + 8100}
	body := r.body(t, rec)

	r.rec.reset()
	r.rec.failNext.Store(true)
	if err := retryBatchFlush(ctx, r.af, body, 1); err != nil {
		t.Fatalf("retryBatchFlush after one aborted attempt returned: %v\n\n"+
			"A later attempt must run in its own transaction, not in the one the first attempt left aborted", err)
	}
	if r.rec.failNext.Load() {
		t.Fatalf("PRECONDITION FAILED: the injected failure never fired, so this test measured nothing")
	}
	ins := r.rec.snapshot()
	if len(ins) != 1 || ins[0] != nil {
		t.Fatalf("recorded INSERT results = %v, want exactly one, nil: the injected attempt is not recorded and the second attempt landed. "+
			"An empty list means the recorder never saw the statement", ins)
	}
	if got := staleChildRow(t, r.store, r.wfID, 11); got.EventType != EventTypeSideEffect || got.Response != `{"v":2}` {
		t.Errorf("step 11 is %q with response %q after the retry, want side_effect with {\"v\":2}", got.EventType, got.Response)
	}
}
