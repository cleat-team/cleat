package main

import (
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/lib/pq"
)

// cleat#4690. lib/pq sends a nil *Notification on Listener.Notify after every reconnect ("some notifications may have been lost"). The forwarding loop returned on it, so one dropped listener
// connection ended every later wake-up and every held-run nudge for the life of the process.
//
// This row drives the forwarding loop with the channel pq would give it, no database: a real notification, then the nil a reconnect sends, then a real notification again. The end-to-end row
// (a real listener backend killed with pg_terminate_backend) is the second test in this file and needs PostgreSQL; this one runs everywhere, so a revert fails in every job.

func TestTheForwardingLoopSurvivesTheNilAReconnectSends(t *testing.T) {
	in := make(chan *pq.Notification, 8)
	notifyCh := make(chan struct{}, 1)
	var hooks atomic.Int64
	done := make(chan struct{})
	go func() { forwardNotifications(in, notifyCh, func() { hooks.Add(1) }); close(done) }()

	waitHooks := func(want int64) bool {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if hooks.Load() >= want {
				return true
			}
			time.Sleep(2 * time.Millisecond)
		}
		return hooks.Load() >= want
	}
	// The hook runs BEFORE the dispatch wake-up is queued, so a count that has reached its value does not yet mean the wake-up is in the channel: wait for it, do not poll once.
	drain := func() bool {
		select {
		case <-notifyCh:
			return true
		case <-time.After(5 * time.Second):
			return false
		}
	}

	in <- &pq.Notification{Channel: "c"}
	if !waitHooks(1) {
		t.Fatal("a real notification did not reach the hook: this test does not reach the loop")
	}
	if !drain() {
		t.Fatal("a real notification queued no dispatch wake-up")
	}

	// The reconnect's nil. It must be treated as "a notification may have been missed": one nudge, one wake-up, and the loop still alive.
	in <- nil
	if !waitHooks(2) {
		t.Fatal("the nil a reconnect sends did not nudge: the forwarding loop ended on it, and every later wake-up is lost")
	}
	if !drain() {
		t.Fatal("the nil a reconnect sends queued no dispatch wake-up")
	}
	select {
	case <-done:
		t.Fatal("the forwarding loop returned on the nil a reconnect sends")
	default:
	}

	// The loop is still forwarding AFTER the reconnect.
	in <- &pq.Notification{Channel: "c"}
	if !waitHooks(3) {
		t.Fatal("a notification after the reconnect never reached the hook")
	}
	if !drain() {
		t.Fatal("a notification after the reconnect queued no dispatch wake-up")
	}

	// And it ends when pq closes the channel, which is what the closer waits for.
	close(in)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the forwarding loop did not end when the channel closed: the listener's closer would hang")
	}
}

// The end-to-end row: a REAL listener backend killed on a REAL PostgreSQL, and a NOTIFY sent after pq has reconnected must still reach the hook and the dispatch channel.
//
// The pieces that make it read as what it is, because a green here that measured nothing is the failure this repository keeps recording:
//   - PRECONDITION 1: the listener's backend is found in pg_stat_activity before the kill, and pg_terminate_backend reports true for it. Otherwise nothing was killed.
//   - PRECONDITION 2: after the kill, a DIFFERENT backend is listening on the channel. pq reconnects on its own whatever the forwarding loop does, so seeing it proves the reconnect happened and
//     the nil was sent; a failure after that is the forwarding loop and nothing else. Without it, "no wake-up after the kill" could be a reconnect that never came (it is reached after pq's
//     10 s minimum reconnect interval, so the wait is long).
//   - The baseline: one notification before the kill is delivered, so the listener worked to begin with.
//   - The check: after the reconnect the hook count grew by the nil's nudge AND by a real notification sent afterwards.
func TestAListenerWhoseConnectionIsKilledStillForwardsTheNextNotify(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectPostgres)
	t.Cleanup(func() { db.Close() })
	channel := fmt.Sprintf("cleat_reconnect_probe_%d", time.Now().UnixNano())
	var hooks atomic.Int64
	notifyCh := make(chan struct{}, 1)
	closeFn := startNotifyListener(testutil.PostgresTestDSN(), channel, notifyCh, func() { hooks.Add(1) }, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	t.Cleanup(closeFn)

	waitHooks := func(want int64, within time.Duration) bool {
		deadline := time.Now().Add(within)
		for time.Now().Before(deadline) {
			if hooks.Load() >= want {
				return true
			}
			time.Sleep(20 * time.Millisecond)
		}
		return hooks.Load() >= want
	}
	listenerPIDs := func() map[int]bool {
		rows, err := db.Query(`SELECT pid FROM pg_stat_activity WHERE query LIKE 'LISTEN%' AND query LIKE '%' || $1 || '%' AND pid <> pg_backend_pid()`, channel)
		if err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		defer rows.Close()
		out := map[int]bool{}
		for rows.Next() {
			var pid int
			if err := rows.Scan(&pid); err != nil {
				t.Fatalf("scan: %v", err)
			}
			out[pid] = true
		}
		return out
	}

	// Baseline: the listener works before anything is killed.
	if _, err := db.Exec("SELECT pg_notify($1, '')", channel); err != nil {
		t.Fatalf("pg_notify: %v", err)
	}
	if !waitHooks(1, 5*time.Second) {
		t.Fatal("PRECONDITION: the listener delivered nothing before the kill, so the test cannot say anything about a reconnect")
	}
	<-notifyCh

	before := listenerPIDs()
	if len(before) != 1 {
		t.Fatalf("PRECONDITION: found %d listener backends for the channel (%v), want exactly 1; UNMEASURED", len(before), before)
	}
	var killed int
	for pid := range before {
		killed = pid
		var ok bool
		if err := db.QueryRow(`SELECT pg_terminate_backend($1)`, pid).Scan(&ok); err != nil || !ok {
			t.Fatalf("PRECONDITION: pg_terminate_backend(%d) = %v, err %v; nothing was killed; UNMEASURED", pid, ok, err)
		}
	}
	atKill := hooks.Load()

	// PRECONDITION 2: pq reconnects (its minimum reconnect interval is 10 s) to a NEW backend.
	reconnected := false
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if pids := listenerPIDs(); len(pids) == 1 && !pids[killed] {
			reconnected = true
			break
		}
	}
	if !reconnected {
		t.Fatalf("PRECONDITION: no new listener backend appeared within 60 s of killing backend %d; UNMEASURED", killed)
	}

	// The reconnect's nil is a nudge of its own, then a real notification must follow it through.
	if !waitHooks(atKill+1, 10*time.Second) {
		t.Fatalf("the listener reconnected (a new backend is listening) but the hook count stayed at %d: the forwarding loop is dead after the reconnect", hooks.Load())
	}
	// Drain what the nil queued, so what arrives next can only be the notification sent below. The hook runs before the wake-up is queued, so wait for it: a non-blocking read here could miss it,
	// leave it in the channel, and let the check below pass on the nil's wake-up instead of the real notification's.
	select {
	case <-notifyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("the nil a reconnect sends queued no dispatch wake-up")
	}
	base := hooks.Load()
	if _, err := db.Exec("SELECT pg_notify($1, '')", channel); err != nil {
		t.Fatalf("pg_notify: %v", err)
	}
	if !waitHooks(base+1, 10*time.Second) {
		t.Fatalf("a notification sent after the reconnect never reached the hook (count %d, was %d)", hooks.Load(), base)
	}
	select {
	case <-notifyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("a notification sent after the reconnect queued no dispatch wake-up")
	}
}
