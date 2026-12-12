package engine

// cleat#4553 (SQL Server, producers, part two). The switch waits for a writer that read "off".
//
// A writer W1 changes a run's status with the feed OFF and keeps its transaction open: its trigger read dbo.change_feed_meta WITH (HOLDLOCK), so it holds S on the one row. admin.change_feed_enable
// UPDATEs that row and must WAIT for W1 -- otherwise W1 commits after the enable having emitted nothing, and the change is lost to every consumer of the new epoch. A second writer W2, starting while
// the enabler waits, either (a) is queued behind the enable and, once it runs, reads "on" and emits, or (b) is granted S, reads "off" and commits before the enable completes, in which case the
// enable's truncation and new epoch cover it. The invariant asserted is the narrow one correctness needs: NO WRITER COMMITS AFTER THE ENABLE WITH ZERO ROWS. Which of (a) and (b) happens is
// lock-manager queueing behaviour; it is logged as MEASURED information and accepted either way.
//
// Both halves are required: `rcsi_off` and `rcsi_on` (READ_COMMITTED_SNAPSHOT set before any pool opens), because under row versioning a plain read takes no lock and only the HOLDLOCK hint makes
// this a locking read.
//
// Mutant (working tree only): drop `WITH (HOLDLOCK)` on the meta read in 031 -> the enabler is never observed blocked by W1 and both halves red at the poll.

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestMSSQLTheSwitchWaitsForAWriterThatReadOff(t *testing.T) {
	mssqlFeedRequire(t)
	for _, c := range []struct {
		name string
		opts []mssqlFeedRigOpt
	}{{"rcsi_off", nil}, {"rcsi_on", []mssqlFeedRigOpt{withRCSI()}}} {
		t.Run(c.name, func(t *testing.T) {
			rig := mssqlFeedProducerRig(t, "t6"+c.name[5:], c.opts...)
			rig.t = t
			switchWaitsForAWriter(t, rig)
		})
	}
}

func switchWaitsForAWriter(t *testing.T, rig *mssqlFeedRig) {
	A := rig.tenantA
	obs := rig.observe(A)
	rig.deployDef(A, "feed-switch")
	rig.startRun(A, "sw-x", "feed-switch")
	rig.startRun(A, "sw-y", "feed-switch")
	if mssqlFeedEnabled(t, rig.admin) {
		t.Fatalf("PRECONDITION FAILED: the switch is on")
	}
	epoch := mssqlFeedEpoch(t, rig.admin)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// W1: a qualifying update with the feed off, transaction held open.
	w1 := rig.appConn(A)
	tx1, err := w1.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("W1 begin: %v", err)
	}
	defer func() { _ = tx1.Rollback() }()
	if _, err := tx1.ExecContext(ctx, `UPDATE dbo.workflow_instances SET status = N'failed' WHERE id = @p1`, "sw-x"); err != nil {
		t.Fatalf("W1 update: %v", err)
	}
	w1spid := mssqlFeedSpid(t, w1)
	// The lock W1 holds is the point: S on change_feed_meta, held to commit. (The DMV is read as sa, which sees every session.)
	if n := mssqlFeedMetaLocks(t, rig.admin, w1spid); n < 1 {
		t.Fatalf("PRECONDITION FAILED: W1 (spid %d) holds no lock on dbo.change_feed_meta after a qualifying update with the feed off", w1spid)
	}

	// The enabler, on a connection of its own.
	enConn, err := rig.admin.Conn(ctx)
	if err != nil {
		t.Fatalf("open the enabler connection: %v", err)
	}
	defer enConn.Close()
	enSpid := mssqlFeedSpid(t, enConn)
	var wg sync.WaitGroup
	enDone := make(chan error, 1)
	var enReturnedAt time.Time // written before the send on enDone
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := enConn.ExecContext(ctx, `EXEC admin.change_feed_enable`)
		enReturnedAt = time.Now()
		enDone <- err
	}()
	waitsOn := func(spid, blocker int) (string, bool) {
		var wt sql.NullString
		var b sql.NullInt64
		err := rig.admin.QueryRowContext(ctx, `SELECT wait_type, blocking_session_id FROM sys.dm_exec_requests WHERE session_id = @p1`, spid).Scan(&wt, &b)
		if err != nil {
			return "", false
		}
		return wt.String, wt.Valid && len(wt.String) > 6 && wt.String[:6] == "LCK_M_" && b.Valid && int(b.Int64) == blocker
	}
	mssqlFeedWait(t, 15*time.Second, fmt.Sprintf("the enabler (spid %d) to wait on W1 (spid %d) with a lock wait", enSpid, w1spid), func() bool {
		_, ok := waitsOn(enSpid, w1spid)
		return ok
	})
	select {
	case err := <-enDone:
		t.Fatalf("the enable returned (%v) while W1 still held its transaction", err)
	default:
	}

	// W2: a different run, so it cannot wait on W1's row lock.
	w2 := rig.appConn(A)
	w2spid := mssqlFeedSpid(t, w2)
	w2Done := make(chan error, 1)
	var w2CommittedAt time.Time // written before the send on w2Done
	wg.Add(1)
	go func() {
		defer wg.Done()
		tx2, err := w2.BeginTx(ctx, nil)
		if err != nil {
			w2Done <- err
			return
		}
		defer func() { _ = tx2.Rollback() }()
		if _, err := tx2.ExecContext(ctx, `UPDATE dbo.workflow_instances SET status = N'failed' WHERE id = @p1`, "sw-y"); err != nil {
			w2Done <- err
			return
		}
		err = tx2.Commit()
		w2CommittedAt = time.Now()
		w2Done <- err
	}()
	w2Blocked := false
	var w2Wait string
	deadline := time.Now().Add(3 * time.Second)
	w2Early := false // W2 had finished before the enable was released: case (b), observed directly, not inferred from a timer
	var w2Err error
	for time.Now().Before(deadline) && !w2Blocked && !w2Early {
		select {
		case w2Err = <-w2Done:
			w2Early = true
		default:
			w2Wait = ""
			var wt sql.NullString
			var b sql.NullInt64
			if err := rig.admin.QueryRowContext(ctx, `SELECT wait_type, blocking_session_id FROM sys.dm_exec_requests WHERE session_id = @p1`, w2spid).Scan(&wt, &b); err == nil && wt.Valid && b.Valid && b.Int64 != 0 {
				w2Blocked, w2Wait = true, fmt.Sprintf("%s blocked by spid %d (the enabler is %d, W1 is %d)", wt.String, b.Int64, enSpid, w1spid)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	if w2Early {
		t.Logf("MEASURED: W2 was granted S, read off and committed while the enable still waited on W1 (case b)")
	} else if w2Blocked {
		t.Logf("MEASURED: W2 queued: %s (case a)", w2Wait)
	} else {
		t.Logf("MEASURED: W2 neither finished nor showed a blocker within 3s")
	}

	// W1 commits; the enable can finish.
	if err := tx1.Commit(); err != nil {
		t.Fatalf("W1 commit: %v", err)
	}
	select {
	case err := <-enDone:
		if err != nil {
			t.Fatalf("the enable failed: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the enable did not return within 30s of W1 committing")
	}
	if !w2Early {
		select {
		case w2Err = <-w2Done:
		case <-time.After(30 * time.Second):
			t.Fatalf("W2 did not finish within 30s of the enable completing")
		}
	}
	if w2Err != nil {
		t.Fatalf("W2: %v", w2Err)
	}
	wg.Wait()

	if got := mssqlFeedEpoch(t, rig.admin); got == epoch {
		t.Errorf("the epoch did not change across the enable")
	}
	if !mssqlFeedEnabled(t, rig.admin) {
		t.Errorf("the switch is not on after the enable")
	}
	if n := rig.count(obs, "sw-x"); n != 0 {
		t.Errorf("sw-x (written while off, before the new epoch) has %d row(s), want 0", n)
	}
	// The invariant: a writer that ran after the enable must have emitted. "Ran after" is decided without a wall-clock sample of W2: W2 was seen queued behind the enabler (it can only have
	// read "on"), or it was never seen finishing early and its commit was recorded well after the enable returned. A writer that finished while the enable still waited (case b) read "off", and
	// the enable's truncation covers it, so 0 or 1 rows is right for it.
	n := rig.count(obs, "sw-y")
	afterEnable := w2Blocked || (!w2Early && w2CommittedAt.After(enReturnedAt.Add(250*time.Millisecond)))
	switch {
	case afterEnable && n != 1:
		t.Errorf("W2 ran after the enable (queued=%v) and left %d row(s) for sw-y, want exactly 1: the change the race would have lost", w2Blocked, n)
	case n > 1:
		t.Errorf("sw-y has %d rows", n)
	}
}

// mssqlFeedMetaLocks counts the locks a session holds on dbo.change_feed_meta.
func mssqlFeedMetaLocks(t *testing.T, admin *sql.DB, spid int) int {
	t.Helper()
	var n int
	err := admin.QueryRow(`
		SELECT count(*) FROM sys.dm_tran_locks l
		JOIN sys.partitions p ON l.resource_associated_entity_id = p.hobt_id
		WHERE l.request_session_id = @p1 AND l.resource_database_id = DB_ID() AND p.object_id = OBJECT_ID(N'dbo.change_feed_meta')`, spid).Scan(&n)
	if err != nil {
		t.Fatalf("read the locks of spid %d: %v", spid, err)
	}
	return n
}

// TestMSSQLTheSwitchIsReadOnlyAfterTheTransitionTest pins the ordering 031 documents: the trigger reads dbo.change_feed_meta WITH (HOLDLOCK) only AFTER the transition test, so a heartbeat and a
// claim -- the hottest writes on workflow_instances -- never hold a lock on the switch, never make admin.change_feed_enable queue behind them, and need no SELECT on it. The lock a transaction
// holds is read from sys.dm_tran_locks while it is still open. The store commits its own transaction, so the same statement shapes run in a transaction held here; the known-positive is a status
// change that qualifies, which must hold at least one lock on the meta row (the same helper the switch-waits test uses as its precondition).
//
// Mutant (working tree only): move `SELECT @enabled ... WITH (HOLDLOCK)` above the transition test in 031 -> the heartbeat and the claim hold a lock, and this test is red.
func TestMSSQLTheSwitchIsReadOnlyAfterTheTransitionTest(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "t6o")
	rig.t = t
	A := rig.tenantA
	rig.deployDef(A, "feed-order")
	for _, id := range []string{"ord-hb", "ord-claim", "ord-status"} {
		rig.startRun(A, id, "feed-order")
	}
	if mssqlFeedEnabled(t, rig.admin) {
		t.Fatalf("PRECONDITION FAILED: the switch is on")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn := rig.appConn(A)
	spid := mssqlFeedSpid(t, conn)
	for _, c := range []struct {
		name, stmt, run string
		wantLock        bool
	}{
		{"heartbeat", `UPDATE dbo.workflow_instances SET heartbeat_at = SYSUTCDATETIME() WHERE id = @p1`, "ord-hb", false},
		{"claim", `UPDATE dbo.workflow_instances SET status = N'running', assigned_to = N'w-ord', generation = generation + 1 WHERE id = @p1 AND status = N'ready'`, "ord-claim", false},
		{"status change (known-positive)", `UPDATE dbo.workflow_instances SET status = N'failed' WHERE id = @p1`, "ord-status", true},
	} {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("%s: begin: %v", c.name, err)
		}
		res, err := tx.ExecContext(ctx, c.stmt, c.run)
		if err != nil {
			_ = tx.Rollback()
			t.Fatalf("%s: %v", c.name, err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			_ = tx.Rollback()
			t.Fatalf("PRECONDITION FAILED: %s affected %d row(s), want 1; it did not exercise the trigger", c.name, n)
		}
		n := mssqlFeedMetaLocks(t, rig.admin, spid)
		_ = tx.Rollback()
		switch {
		case c.wantLock && n < 1:
			t.Errorf("%s: holds no lock on dbo.change_feed_meta; the probe cannot see the lock it is looking for", c.name)
		case !c.wantLock && n != 0:
			t.Errorf("%s: holds %d lock(s) on dbo.change_feed_meta; the switch must be read only after the transition test", c.name, n)
		}
	}
}
