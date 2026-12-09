package engine

import (
	"context"
	"database/sql"
	"strconv"
	"testing"
	"time"
)

// cleat#4553, slice 2. Helpers shared by the tests of the change feed's READ (ReadChanges). No Test function lives here.
//
// The bound a read answers with is the cluster-wide xmin (design section 4), so any transaction that holds an xid on the container, whatever database it is in, holds every read back. A
// test therefore never concludes anything from a read whose own (bound, hi) says the precondition did not hold: it polls for the precondition (50 ms, 30 s) and fails as PRECONDITION if
// it never does. Nothing here sleeps to make a test pass.

const feedDefName = "intent-workflow" // the definition newIntentWorkflow deploys

func readFeed(t *testing.T, store *PostgresStore, req ChangeFeedRead) ChangeFeedPage {
	t.Helper()
	page, err := store.ReadChanges(context.Background(), req)
	if err != nil {
		t.Fatalf("ReadChanges: %v", err)
	}
	return page
}

func feedLatest(t *testing.T, store *PostgresStore) ChangeFeedCursor {
	t.Helper()
	return readFeed(t, store, ChangeFeedRead{DefName: feedDefName, Latest: true}).Next
}

// readWhen reads from `after` until ok(bound, hi) holds for the (bound, hi) the statement itself returned, then returns that page. A page read while the precondition does not hold says nothing
// about the property under test, so it is discarded, never judged.
func readWhen(t *testing.T, store *PostgresStore, after ChangeFeedCursor, limit int, ok func(bound, hi uint64) bool, what string) (page ChangeFeedPage, bound, hi uint64) {
	t.Helper()
	return readWhenDef(t, store, feedDefName, after, limit, ok, what)
}

func readWhenDef(t *testing.T, store *PostgresStore, def string, after ChangeFeedCursor, limit int, ok func(bound, hi uint64) bool, what string) (page ChangeFeedPage, bound, hi uint64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		req := ChangeFeedRead{DefName: def, After: &after, Limit: limit,
			afterPage: func(b, h uint64, _ int) { bound, hi = b, h }}
		p, err := store.ReadChanges(context.Background(), req)
		if err != nil {
			t.Fatalf("ReadChanges: %v", err)
		}
		if ok(bound, hi) {
			return p, bound, hi
		}
		if time.Now().After(deadline) {
			t.Fatalf("PRECONDITION: %s did not hold for 30 s (last read: bound=%d hi=%d): another transaction holds an xid on this cluster", what, bound, hi)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// holder is an open transaction that has been given an xid and has written nothing else.
type holder struct {
	tx  *sql.Tx
	xid uint64
}

func holdXid(t *testing.T, db *sql.DB) *holder {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	var x string
	if err := tx.QueryRow(`SELECT pg_current_xact_id()::text`).Scan(&x); err != nil {
		tx.Rollback()
		t.Fatalf("pg_current_xact_id: %v", err)
	}
	xid, _ := strconv.ParseUint(x, 10, 64)
	h := &holder{tx: tx, xid: xid}
	t.Cleanup(func() { tx.Rollback() })
	return h
}

// publishRaw writes a state to a run inside tx, so the transaction holds an xid and, on commit, one feed row. The raw write does not touch query_state_version.
func publishRaw(t *testing.T, tx *sql.Tx, runID, value string) {
	t.Helper()
	if _, err := tx.Exec(`UPDATE workflow_payloads SET query_state = jsonb_build_object('v', $2::text) WHERE id = $1`, runID, value); err != nil {
		t.Fatalf("raw publish on %s: %v", runID, err)
	}
}

// rowXids returns the xid of each feed row of the run, in outbox order.
func rowXids(t *testing.T, db *sql.DB, runID string) []uint64 {
	t.Helper()
	rows, err := db.Query(`SELECT xid::text FROM workflow_changes WHERE run_id = $1 ORDER BY xid, seq`, runID)
	if err != nil {
		t.Fatalf("xids of %s: %v", runID, err)
	}
	defer rows.Close()
	var out []uint64
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		x, _ := strconv.ParseUint(s, 10, 64)
		out = append(out, x)
	}
	return out
}

func pageRunIDs(p ChangeFeedPage) []string {
	var ids []string
	for _, r := range p.Rows {
		ids = append(ids, r.RunID)
	}
	return ids
}

func pageHas(p ChangeFeedPage, runID string) bool {
	for _, r := range p.Rows {
		if r.RunID == runID {
			return true
		}
	}
	return false
}

// changeFeedConsumer is the reference consumer of docs/reference/change-feed.md: it applies (change_seq, kind, state) and keeps one record per deleted run (cleat#4720).
type changeFeedConsumer struct {
	proj   map[string]consumed   // run -> what the projection holds
	tombs  map[string]tombRecord // run -> its tombstone
	window time.Duration         // no longer than the feed's retention; measured between the rows' own changed_at values
}

type consumed struct {
	ChangeSeq    int64
	StateVersion *int64
	Status       string
	State        map[string]string
}

// tombRecord is a deleted run's tombstone as the feed delivered it.
type tombRecord struct {
	Seq int64
	At  time.Time
}

func newConsumer() *changeFeedConsumer {
	// 7 days is the feed's default retention (docs/reference/change-feed.md).
	return &changeFeedConsumer{proj: map[string]consumed{}, tombs: map[string]tombRecord{}, window: 7 * 24 * time.Hour}
}

// apply is the consumer rule of docs/reference/change-feed.md. A deletion removes the run unconditionally and records its tombstone. Every other row, a created row included (cleat#4720), is
// dropped when its change_seq is below the run's tombstone and its changed_at is within the window of the tombstone's; otherwise it clears the record and is compared against the projection by
// change_seq.
func (c *changeFeedConsumer) apply(r ChangeFeedRow) {
	if r.Kind == "deleted" {
		delete(c.proj, r.RunID)
		// A record past the window belongs to an earlier incarnation of a reused run id: this tombstone replaces it even at a lower change_seq.
		if old, ok := c.tombs[r.RunID]; !ok || r.ChangeSeq > old.Seq || r.ChangedAt.Sub(old.At) > c.window {
			c.tombs[r.RunID] = tombRecord{Seq: r.ChangeSeq, At: r.ChangedAt}
		}
		return
	}
	if ts, dead := c.tombs[r.RunID]; dead {
		if r.ChangeSeq < ts.Seq && r.ChangedAt.Sub(ts.At) <= c.window {
			return // older than the tombstone, created or changed: the run stays removed
		}
		delete(c.tombs, r.RunID) // past the tombstone, or past the window: the run id lives again
	}
	if cur, ok := c.proj[r.RunID]; ok && r.ChangeSeq <= cur.ChangeSeq {
		return
	}
	c.proj[r.RunID] = consumedOf(r)
}

// prune drops every tombstone record older than the window as of now: the records' storage bound, not part of the apply rule.
func (c *changeFeedConsumer) prune(now time.Time) {
	for id, ts := range c.tombs {
		if now.Sub(ts.At) > c.window {
			delete(c.tombs, id)
		}
	}
}

func consumedOf(r ChangeFeedRow) consumed {
	c := consumed{ChangeSeq: r.ChangeSeq, StateVersion: r.StateVersion, State: r.State}
	if r.Status != nil {
		c.Status = *r.Status
	}
	return c
}
