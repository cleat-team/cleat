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
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := enConn.ExecContext(ctx, `EXEC admin.change_feed_enable`)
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
	var w2Committed time.Time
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
		w2Done <- tx2.Commit()
	}()
	w2Blocked := false
	var w2Wait string
	deadline := time.Now().Add(3 * time.Second)
	w2Finished := false
	for time.Now().Before(deadline) && !w2Blocked && !w2Finished {
		select {
		case err := <-w2Done:
			if err != nil {
				t.Fatalf("W2: %v", err)
			}
			w2Finished = true
			w2Committed = time.Now()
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
	if w2Finished {
		t.Logf("MEASURED: W2 was granted S, read off and committed before the enable completed (case b); %v", w2Committed.Format(time.RFC3339Nano))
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
	if !w2Finished {
		select {
		case err := <-w2Done:
			if err != nil {
				t.Fatalf("W2: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("W2 did not finish within 30s of the enable completing")
		}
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
	// The invariant: a writer that committed after the enable completed must have emitted.
	if !w2Finished {
		if n := rig.count(obs, "sw-y"); n != 1 {
			t.Errorf("W2 committed after the enable and left %d row(s) for sw-y, want exactly 1: the change the race would have lost", n)
		}
	} else if n := rig.count(obs, "sw-y"); n > 1 {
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
