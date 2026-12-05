package engine

// cleat#4741. Helpers that hold a change-feed sweep open at a chosen point, and that read PostgreSQL's own
// lock state to prove a wait rather than sleep and hope. No Test function lives here.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// sweepOutcome is what one sweep returned, and when.
type sweepOutcome struct {
	res ChangeFeedSweep
	err error
	at  time.Time
}

// heldSweep is a sweep parked at its beforeMark hook, between the DELETE and the mark. Reached closes when the
// hook has run and Done carries the outcome once the sweep returns.
type heldSweep struct {
	reached  chan struct{} // closed inside beforeMark, after the DELETE
	release  chan struct{} // the test closes it, once, to let the sweep continue
	done     chan sweepOutcome
	finished chan struct{} // closed after done is sent, so the helper can be polled without consuming the outcome
	once     sync.Once
	mu       sync.Mutex
	out      *sweepOutcome // the outcome, once somebody has received it
}

// holdSweepAtBeforeMark starts sweepChangeFeed in a goroutine with a hook that closes reached and blocks on
// release. A failed test never leaves a transaction open or a goroutine parked on <-release: the cleanup
// releases, waits (bounded), then cancels the sweep's context. It is registered before any mustConn connection,
// so LIFO runs it last, after those connections have been cancelled and closed.
func holdSweepAtBeforeMark(t *testing.T, s *PostgresStore, label string) *heldSweep {
	t.Helper()
	h := &heldSweep{
		reached:  make(chan struct{}),
		release:  make(chan struct{}),
		done:     make(chan sweepOutcome, 1),
		finished: make(chan struct{}),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	var reachedOnce sync.Once
	go func() {
		res, err := s.sweepChangeFeed(ctx, changeFeedSweepHooks{beforeMark: func(*sql.Tx) error {
			reachedOnce.Do(func() { close(h.reached) })
			<-h.release
			return nil
		}})
		h.done <- sweepOutcome{res: res, err: err, at: time.Now()}
		close(h.finished)
	}()
	t.Cleanup(func() {
		h.Release()
		// Wait only if the test has not already taken the outcome. If it has, there is nothing to join, and
		// the sweep has returned; the select below would otherwise block on an empty channel for 15s.
		h.mu.Lock()
		got := h.out
		h.mu.Unlock()
		if got == nil {
			select {
			case out := <-h.done:
				h.record(out)
			case <-time.After(15 * time.Second):
				t.Logf("%s: the held sweep did not return within 15s of its release", label)
			}
		}
		cancel()
	})
	return h
}

// Release lets the sweep continue. It is safe to call more than once and from a cleanup.
func (h *heldSweep) Release() { h.once.Do(func() { close(h.release) }) }

func (h *heldSweep) record(out sweepOutcome) sweepOutcome {
	h.mu.Lock()
	h.out = &out
	h.mu.Unlock()
	return out
}

// Reached reports, without blocking, whether the hook has run.
func (h *heldSweep) Reached() bool {
	select {
	case <-h.reached:
		return true
	default:
		return false
	}
}

// Finished reports, without consuming the outcome, whether the sweep has returned.
func (h *heldSweep) Finished() bool {
	select {
	case <-h.finished:
		return true
	default:
		return false
	}
}

// WaitReached waits for the sweep to reach its beforeMark hook. If it returns first (an error, or a fixture with
// nothing to do), this fails naming what came back instead of waiting out the timeout.
func (h *heldSweep) WaitReached(t *testing.T, label string) {
	t.Helper()
	select {
	case <-h.reached:
		return
	case out := <-h.done:
		h.record(out)
		t.Fatalf("%s: the sweep returned before reaching its beforeMark hook: %+v, err %v", label, out.res, out.err)
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: the sweep did not reach its beforeMark hook within 30s", label)
	}
}

// Wait waits (60s) for the sweep to return, and records the outcome for the cleanup.
func (h *heldSweep) Wait(t *testing.T, label string) sweepOutcome {
	t.Helper()
	h.mu.Lock()
	if h.out != nil {
		out := *h.out
		h.mu.Unlock()
		return out
	}
	h.mu.Unlock()
	select {
	case out := <-h.done:
		return h.record(out)
	case <-time.After(60 * time.Second):
		t.Fatalf("%s: the sweep did not return within 60s of its release", label)
	}
	return sweepOutcome{}
}

// returnedCheck is what the lock-evidence helpers poll to notice that the waiter they are watching has moved on,
// rather than timing out 30s later with a message that only says the lock was never seen. A waiter that has
// reached its own hook, or returned, will never show the lock the evidence is waiting for.
func (h *heldSweep) returnedCheck(label string) func() (bool, string) {
	return func() (bool, string) {
		if h.Reached() {
			return true, label + " reached its beforeMark hook instead of blocking"
		}
		if h.Finished() {
			return true, label + " returned instead of blocking"
		}
		return false, ""
	}
}

// runningSweep is a sweep started and left to run (items 2 and 3).
type runningSweep struct {
	done     chan sweepOutcome
	finished chan struct{}
	mu       sync.Mutex
	out      *sweepOutcome
}

// startSweep starts a sweep in a goroutine under a 90s context. Its cleanup cancels that context and joins the
// goroutine (bounded), so a failed test leaves no query running into the next cleanup.
func startSweep(t *testing.T, s *PostgresStore, label string) *runningSweep {
	t.Helper()
	r := &runningSweep{done: make(chan sweepOutcome, 1), finished: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	go func() {
		res, err := s.SweepChangeFeed(ctx)
		r.done <- sweepOutcome{res: res, err: err, at: time.Now()}
		close(r.finished)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.finished:
		case <-time.After(15 * time.Second):
			t.Logf("%s: the sweep did not return within 15s of its context being cancelled", label)
		}
	})
	return r
}

// Finished reports, without consuming the outcome, whether the sweep has returned.
func (r *runningSweep) Finished() bool {
	select {
	case <-r.finished:
		return true
	default:
		return false
	}
}

// returnedCheck is the running sweep's version of heldSweep.returnedCheck.
func (r *runningSweep) returnedCheck() func() (bool, string) {
	return func() (bool, string) {
		if r.Finished() {
			return true, "the sweep returned instead of waiting"
		}
		return false, ""
	}
}

// Wait waits (60s) for the sweep to return.
func (r *runningSweep) Wait(t *testing.T, label string) sweepOutcome {
	t.Helper()
	r.mu.Lock()
	if r.out != nil {
		out := *r.out
		r.mu.Unlock()
		return out
	}
	r.mu.Unlock()
	select {
	case out := <-r.done:
		r.mu.Lock()
		r.out = &out
		r.mu.Unlock()
		return out
	case <-time.After(60 * time.Second):
		t.Fatalf("%s: the sweep did not return within 60s", label)
	}
	return sweepOutcome{}
}

// WaitWithin reports whether the sweep finished inside d, and does NOT fail the test when it does not: the caller
// decides, because "the sweep did not finish" is a measurement (item 3's claim that the sweeper takes no advisory
// lock) rather than an assertion about the code.
func (r *runningSweep) WaitWithin(t *testing.T, d time.Duration, label string) (sweepOutcome, bool) {
	t.Helper()
	select {
	case out := <-r.done:
		r.mu.Lock()
		r.out = &out
		r.mu.Unlock()
		return out, true
	case <-time.After(d):
		return sweepOutcome{}, false
	}
}

// switchResult is what an admin.change_feed_* call returned.
type switchResult struct {
	epoch string
	err   error
}

// runSwitch calls admin.change_feed_<fn> on a pinned connection in a goroutine, so the test can prove it waits.
func runSwitch(ctx context.Context, conn *sql.Conn, fn, schema string) <-chan switchResult {
	ch := make(chan switchResult, 1)
	go func() {
		var ret string
		err := conn.QueryRowContext(ctx, `SELECT admin.change_feed_`+fn+`($1)::text`, schema).Scan(&ret)
		ch <- switchResult{epoch: ret, err: err}
	}()
	return ch
}

// returnedSwitch is a non-consuming poll for a switch that has returned. The value is consumed only in the case
// where the caller fails on it, so no later receive loses it.
func returnedSwitch(ch <-chan switchResult) func() (bool, string) {
	return func() (bool, string) {
		select {
		case r := <-ch:
			return true, fmt.Sprintf("the switch returned (epoch %q, err %v)", r.epoch, r.err)
		default:
			return false, ""
		}
	}
}

// lockPollInterval and lockPollBound are the one polling discipline every wait helper here uses.
const (
	lockPollInterval = 20 * time.Millisecond
	lockPollBound    = 30 * time.Second
)

// waitForUngrantedRelationLock polls until pid requests, and has not been granted, a relation lock of mode on
// table. returned, when non-nil, reports whether the waiter has stopped waiting; the poll then fails at once with
// that message, because a waiter that has moved on will never show the lock (the sibling pattern at
// the_change_feed_switch_waits_for_writers_test.go:196-201 selects on the waiter's done for the same reason).
// Every failure path dumps the waiter's actual ungranted locks, so a wait on another table is never read as
// "does not wait".
func waitForUngrantedRelationLock(t *testing.T, db *sql.DB, pid int, table, mode, what string, returned func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(lockPollBound)
	for {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_locks
			WHERE pid = $1 AND NOT granted AND locktype = 'relation'
			  AND relation = to_regclass($2) AND mode = $3`, pid, table, mode).Scan(&n); err != nil {
			t.Fatalf("%s: reading pg_locks: %v", what, err)
		}
		if n > 0 {
			return
		}
		if returned != nil {
			if done, why := returned(); done {
				t.Fatalf("%s: the waiter is not waiting: %s (its ungranted locks: %s)", what, why, ungrantedLockSummary(t, db, pid))
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: no ungranted %s on %s for pid %d within %s; its ungranted locks: %s",
				what, mode, table, pid, lockPollBound, ungrantedLockSummary(t, db, pid))
		}
		time.Sleep(lockPollInterval)
	}
}

// waitForAdvisoryLock polls until pid holds (granted) or requests (not granted) the feed's advisory lock in mode.
// The classid is the constant the migrations' call sites are written against, never a literal. There is
// deliberately no objid predicate: the second key is hashtext(<schema>), which can be negative and cannot be cast
// to oid, so the namespace alone identifies the change feed's lock (the_change_feed_switch_waits_for_a_real_writer_test.go:68).
func waitForAdvisoryLock(t *testing.T, db *sql.DB, pid int, mode string, granted bool, what string, returned func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(lockPollBound)
	for {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_locks
			WHERE pid = $1 AND mode = $2 AND granted = $3 AND locktype = 'advisory' AND classid = $4`,
			pid, mode, granted, changeFeedLockNamespace).Scan(&n); err != nil {
			t.Fatalf("%s: reading pg_locks: %v", what, err)
		}
		if n > 0 {
			return
		}
		if returned != nil {
			if done, why := returned(); done {
				t.Fatalf("%s: the waiter is not waiting: %s (its ungranted locks: %s)", what, why, ungrantedLockSummary(t, db, pid))
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: no %s advisory lock (granted=%v) for pid %d within %s; its ungranted locks: %s",
				what, mode, granted, pid, lockPollBound, ungrantedLockSummary(t, db, pid))
		}
		time.Sleep(lockPollInterval)
	}
}

// advisoryLockWithin is waitForAdvisoryLock without the Fatalf: its answer either way is a measurement (item 1's
// Evidence C, which either confirms or disproves the sweeper header's claim). It returns whether the lock was
// seen, and the waiter's ungranted locks as text for the failure case.
func advisoryLockWithin(t *testing.T, db *sql.DB, pid int, mode string, granted bool, d time.Duration) (bool, string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_locks
			WHERE pid = $1 AND mode = $2 AND granted = $3 AND locktype = 'advisory' AND classid = $4`,
			pid, mode, granted, changeFeedLockNamespace).Scan(&n); err != nil {
			return false, fmt.Sprintf("<reading pg_locks: %v>", err)
		}
		if n > 0 {
			return true, ""
		}
		if time.Now().After(deadline) {
			return false, ungrantedLockSummary(t, db, pid)
		}
		time.Sleep(lockPollInterval)
	}
}

// backendBlockedBy polls until waiterPID is blocked by blockerPID, as PostgreSQL itself reports with
// pg_blocking_pids. The locktype is deliberately not asserted: the run decides (row, tuple and transactionid
// locks are all possible for two deletes over overlapping rows), so the blocker is the question.
func backendBlockedBy(t *testing.T, db *sql.DB, waiterPID, blockerPID int, what string, returned func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(lockPollBound)
	for {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_stat_activity
			WHERE pid = $1 AND $2 = ANY(pg_blocking_pids(pid))`, waiterPID, blockerPID).Scan(&n); err != nil {
			t.Fatalf("%s: pg_blocking_pids: %v", what, err)
		}
		if n > 0 {
			return
		}
		if returned != nil {
			if done, why := returned(); done {
				t.Fatalf("%s: the waiter is not waiting: %s (its ungranted locks: %s)", what, why, ungrantedLockSummary(t, db, waiterPID))
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: pid %d is not blocked by pid %d within %s; the waiter's ungranted locks: %s",
				what, waiterPID, blockerPID, lockPollBound, ungrantedLockSummary(t, db, waiterPID))
		}
		time.Sleep(lockPollInterval)
	}
}

// ungrantedLockSummary is the waiter's ungranted locks as text, for a failure message.
func ungrantedLockSummary(t *testing.T, db *sql.DB, pid int) string {
	t.Helper()
	rows, err := db.Query(`SELECT locktype, mode, COALESCE(relation::regclass::text, '-'), granted
		FROM pg_locks WHERE pid = $1 AND NOT granted ORDER BY locktype, mode`, pid)
	if err != nil {
		return fmt.Sprintf("<reading pg_locks: %v>", err)
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var locktype, mode, rel string
		var granted bool
		if err := rows.Scan(&locktype, &mode, &rel, &granted); err != nil {
			return fmt.Sprintf("<scanning pg_locks: %v>", err)
		}
		parts = append(parts, fmt.Sprintf("%s/%s/%s", locktype, mode, rel))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func logUngrantedLocks(t *testing.T, db *sql.DB, pid int, label string) {
	t.Helper()
	t.Logf("%s: pid %d ungranted locks: %s", label, pid, ungrantedLockSummary(t, db, pid))
}

// mustConn takes a pinned connection with statement_timeout as a backstop, and guarantees that a failure anywhere
// after it is created is reported promptly: its cleanup CANCELS the backend before closing the connection.
//
// (*sql.Conn).Close is safe to call concurrently with other operations and blocks until all other operations
// finish. t.Cleanup runs LIFO, so at item 1 the order is connC, then connS, then the held sweep's release;
// without the cancel, connC.Close waits on an UPDATE queued behind the switch's advisory lock and connS.Close
// waits on a TRUNCATE queued behind the held sweep's row locks, and neither returns until the 120s timeout aborts
// it -- so an evidence failure, which is the case this message exists for, is buried two minutes deep.
func mustConn(t *testing.T, db *sql.DB) *sql.Conn {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatalf("pin a connection: %v", err)
	}
	if _, err := conn.ExecContext(context.Background(), `SET statement_timeout = '120s'`); err != nil {
		_ = conn.Close()
		t.Fatalf("set statement_timeout on a pinned connection: %v", err)
	}
	pid := backendPID(t, conn)
	t.Cleanup(func() {
		cancelBackend(t, db, pid) // FIRST: unblocks any statement queued on a lock
		if err := conn.Close(); err != nil {
			t.Logf("closing a pinned connection: %v", err)
		}
	})
	return conn
}

func backendPID(t *testing.T, conn *sql.Conn) int {
	t.Helper()
	var pid int
	if err := conn.QueryRowContext(context.Background(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("reading the backend pid: %v", err)
	}
	return pid
}

// cancelBackend sends pg_cancel_backend($1). It LOGS the answer and never fails, so it is safe in a cleanup; a pid
// that has already gone returns false, which is fine.
func cancelBackend(t *testing.T, db *sql.DB, pid int) {
	t.Helper()
	var cancelled bool
	if err := db.QueryRow(`SELECT pg_cancel_backend($1)`, pid).Scan(&cancelled); err != nil {
		t.Logf("pg_cancel_backend(%d): %v", pid, err)
		return
	}
	t.Logf("pg_cancel_backend(%d) = %v", pid, cancelled)
}

// sweepPool opens a one-connection pool on the same scratch database, tagged with application_name, so a blocked
// sweep's backend pid can be read back by name instead of guessed from query text.
func sweepPool(t *testing.T, db *sql.DB, name string) (*PostgresStore, *sql.DB) {
	t.Helper()
	var dbName string
	if err := db.QueryRow(`SELECT current_database()`).Scan(&dbName); err != nil {
		t.Fatalf("current_database: %v", err)
	}
	dsn, err := swapDatabase(testutilPostgresDSN(t), dbName)
	if err != nil {
		t.Fatalf("derive a DSN for %s: %v", dbName, err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse a DSN for %s: %v", dbName, err)
	}
	q := u.Query()
	q.Set("application_name", name)
	u.RawQuery = q.Encode()
	pool, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatalf("open the %q pool: %v", name, err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { pool.Close() })
	return NewPostgresStore(pool), pool
}

// warmPool forces a lazily-opened pool to establish its one connection, so its backend exists to be found by name
// and the first round of a race does not pay the connect.
func warmPool(t *testing.T, pool *sql.DB) {
	t.Helper()
	var one int
	if err := pool.QueryRow(`SELECT 1`).Scan(&one); err != nil {
		t.Fatalf("warming a sweep pool: %v", err)
	}
}

// pidOfApp finds the one backend of this database carrying application_name, polling for up to 30s because a pool
// connects lazily. Do NOT filter on state: a sweep parked in beforeMark is 'idle in transaction', not 'active'.
func pidOfApp(t *testing.T, db *sql.DB, name string) int {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var pid int
		err := db.QueryRow(`SELECT pid FROM pg_stat_activity
			WHERE datname = current_database() AND application_name = $1`, name).Scan(&pid)
		if err == nil && pid != 0 {
			return pid
		}
		if err != nil && err != sql.ErrNoRows {
			t.Fatalf("looking up the backend named %q: %v", name, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no backend named %q connected within 30s", name)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// rowsAtOrBelowTheMark counts the tenant's surviving rows at or below its STORED mark. A missing mark makes the
// JOIN yield 0 -- vacuously true -- so every call site that can have no mark asserts the mark's absence too, and
// item 5's control proves the query can return non-zero.
func rowsAtOrBelowTheMark(t *testing.T, db *sql.DB, tenant string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_changes c
		JOIN workflow_change_marks m ON m.tenant_id = c.tenant_id
		WHERE c.tenant_id = $1 AND (c.xid, c.seq) <= (m.low_water_xid, m.low_water_seq)`, tenant).Scan(&n); err != nil {
		t.Fatalf("counting rows at or below the mark: %v", err)
	}
	return n
}

// rowsAtOrBelowPosition counts the tenant's surviving rows at or below an explicit position.
func rowsAtOrBelowPosition(t *testing.T, db *sql.DB, tenant string, p ChangeFeedPosition) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_changes
		WHERE tenant_id = $1 AND (xid, seq) <= ($2::text::xid8, $3)`,
		tenant, strconv.FormatUint(p.XID, 10), p.Seq).Scan(&n); err != nil {
		t.Fatalf("counting rows at or below %+v: %v", p, err)
	}
	return n
}

func assertNoRowAtOrBelowTheMark(t *testing.T, db *sql.DB, tenant, when string) {
	t.Helper()
	if n := rowsAtOrBelowTheMark(t, db, tenant); n != 0 {
		t.Errorf("%s: %d row(s) survive at or below the stored mark", when, n)
	}
}

func mustMark(t *testing.T, db *sql.DB, tenant string) ChangeFeedPosition {
	t.Helper()
	m, ok := markRow(t, db, tenant)
	if !ok {
		t.Fatalf("the tenant has no stored mark")
	}
	return m
}

// markPosition is markRow without t.Fatalf, for the item-5 poller goroutine: t.Fatalf from another goroutine is
// not allowed, so a database error there is returned for the test goroutine to report.
func markPosition(db *sql.DB, tenant string) (pos ChangeFeedPosition, ok bool, err error) {
	var x string
	err = db.QueryRow(`SELECT low_water_xid::text, low_water_seq FROM workflow_change_marks WHERE tenant_id = $1`, tenant).Scan(&x, &pos.Seq)
	if err == sql.ErrNoRows {
		return pos, false, nil
	}
	if err != nil {
		return pos, false, err
	}
	xid, perr := strconv.ParseUint(x, 10, 64)
	if perr != nil {
		return pos, false, perr
	}
	pos.XID = xid
	return pos, true, nil
}

// positionsEqual and positionAfter compare (xid, seq) tuples. Never compare positions as text: text order and
// position order disagree once the xid width changes.
func positionsEqual(a, b ChangeFeedPosition) bool { return a.XID == b.XID && a.Seq == b.Seq }

func positionAfter(a, b ChangeFeedPosition) bool {
	return a.XID > b.XID || (a.XID == b.XID && a.Seq > b.Seq)
}

// seedRaceRows inserts n rows for one tenant in one statement. Their xids run from start+1 to start+n, so the
// caller must have chosen start below the visibility bound; the last ten are one hour old so ten rows survive
// above P while the rest are eight days old and eligible.
func seedRaceRows(t *testing.T, db *sql.DB, tenant, prefix string, start uint64, n int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind, xid, changed_at)
		SELECT $1, 'race-def-' || (i % 4), $2 || '-run-' || i, 1, 'created',
		       ($3::bigint + i)::text::xid8,
		       now() - CASE WHEN i > $4::int - 10 THEN interval '1 hour' ELSE interval '8 days' END
		  FROM generate_series(1, $4::int) i`,
		tenant, prefix, strconv.FormatUint(start, 10), n); err != nil {
		t.Fatalf("seed %d race rows: %v", n, err)
	}
}

// setRetention sets the feed's retention through the operator function, so a fixture never inherits a default.
func setRetention(t *testing.T, db *sql.DB, schema, retention string) {
	t.Helper()
	if _, err := db.Exec(`SELECT admin.change_feed_set_retention($1, $2::interval)`, schema, retention); err != nil {
		t.Fatalf("admin.change_feed_set_retention(%q): %v", retention, err)
	}
}

// truncateFeed empties the three feed tables, keeping the sequence.
func truncateFeed(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`TRUNCATE workflow_changes, workflow_change_heads, workflow_change_marks CONTINUE IDENTITY`); err != nil {
		t.Fatalf("truncate the feed tables: %v", err)
	}
}

// readChangesErr is the error a read answers, without failing the test on it. readFeed treats any error as fatal,
// so it cannot express "this read must be refused". When req.DefName is empty it is filled with feedDefName, so
// every refusal is asked in the shape the consumer asks it: a request without a definition is not the read these
// tests model, and if a future change ever moved the enabled/epoch checks after the row filter, an unnamed read
// would come back as an empty page rather than a refusal. (Today the refusal fires before the definition filter,
// so this is a modelling rule, not a correctness fix.)
func readChangesErr(t *testing.T, store *PostgresStore, req ChangeFeedRead) error {
	t.Helper()
	if req.DefName == "" {
		req.DefName = feedDefName
	}
	_, err := store.ReadChanges(context.Background(), req)
	return err
}

// assertFeedOffRefusesReads asserts that both kinds of read are refused with ErrChangeFeedDisabled while the feed
// is off. The reader refuses every read before it judges the cursor, so this is the shipped end state after a
// disable, and the expiry claim is measured after a re-enable instead.
func assertFeedOffRefusesReads(t *testing.T, store *PostgresStore, before ChangeFeedCursor) {
	t.Helper()
	if err := readChangesErr(t, store, ChangeFeedRead{DefName: feedDefName, After: &before, Limit: 10}); !errors.Is(err, ErrChangeFeedDisabled) {
		t.Errorf("with the feed off, a cursor taken before the switch answered %v, want ErrChangeFeedDisabled", err)
	}
	if err := readChangesErr(t, store, ChangeFeedRead{DefName: feedDefName, Latest: true}); !errors.Is(err, ErrChangeFeedDisabled) {
		t.Errorf("with the feed off, after=latest answered %v, want ErrChangeFeedDisabled", err)
	}
}

// assertFeedOffEndState asserts what a disable leaves behind in items 1 and 3 -- where the held sweep commits
// before the switch's TRUNCATE, so no mark can survive: the three tables empty, no stored mark, no row at or below
// the mark, and both reads refused with ErrChangeFeedDisabled.
func assertFeedOffEndState(t *testing.T, store *PostgresStore, db *sql.DB, before ChangeFeedCursor) {
	t.Helper()
	for _, tbl := range changeFeedTables {
		if n := countRows(t, db, tbl); n != 0 {
			t.Errorf("%s holds %d row(s) after the switch, want 0", tbl, n)
		}
	}
	if m, ok := markRow(t, db, store.tenantID); ok {
		t.Errorf("the stored mark %+v survived the switch, want it truncated with the rest", m)
	}
	assertNoRowAtOrBelowTheMark(t, db, store.tenantID, "after the switch")
	assertFeedOffRefusesReads(t, store, before)
}

// assertPreSwitchCursorExpiresAfterReEnable measures the expiry claim the way the sibling does: re-enable (a new
// epoch), then show the cursor taken before the switch is refused with ErrChangeFeedCursorExpired while a fresh
// after=latest reads. This is the measurement the task's wording wants after a disable, where the shipped reader
// answers ErrChangeFeedDisabled instead.
func assertPreSwitchCursorExpiresAfterReEnable(t *testing.T, store *PostgresStore, db *sql.DB, schema string, before ChangeFeedCursor) {
	t.Helper()
	newEpoch := enableFeed(t, db, schema)
	if newEpoch == before.Epoch {
		t.Errorf("the re-enable did not change the epoch")
	}
	if err := readChangesErr(t, store, ChangeFeedRead{DefName: feedDefName, After: &before, Limit: 10}); !errors.Is(err, ErrChangeFeedCursorExpired) {
		t.Errorf("after a re-enable, a cursor taken before the switch answered %v, want ErrChangeFeedCursorExpired", err)
	}
	fresh := feedLatest(t, store)
	if fresh.Epoch == before.Epoch {
		t.Errorf("the epoch did not change across the switch: still %s", fresh.Epoch)
	}
	t.Logf("MEASURED: a cursor taken before the switch is refused with ErrChangeFeedCursorExpired once the feed is on again")
}
