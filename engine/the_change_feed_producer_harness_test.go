package engine

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// cleat#4553, slice 1b. Helpers shared by the tests of the change feed's producer (the triggers of migration 016). No Test function lives here.
//
// Every test that turns the feed on does it in a scratch database (bootstrapScratchDB): with the feed left on in the shared database, every other test's writes would emit.

// feedRow is one row of workflow_changes, with the columns a producer test asserts on.
type feedRow struct {
	Kind         string
	Status       sql.NullString
	DefName      string
	ChangeSeq    int64
	StateVersion sql.NullInt64
	State        sql.NullString // the jsonb as text; never printed
	RunCreatedAt sql.NullTime
}

// newFeedStore returns a store over a fresh scratch database, the database, and its schema name. sealed turns on sensitive-payload encryption with a fixed test key.
func newFeedStore(t *testing.T, dbName string, sealed bool) (*PostgresStore, *sql.DB, string) {
	t.Helper()
	// The legacy label is diagnostic only. Bootstrap always allocates a fresh database.
	t.Logf("change feed fixture %q", dbName)
	db := bootstrapScratchDB(t)
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("current_schema: %v", err)
	}
	store := NewPostgresStore(db)
	if sealed {
		enc, err := NewPayloadEncryption(validKey(t))
		if err != nil {
			t.Fatalf("NewPayloadEncryption: %v", err)
		}
		store = store.WithEncryption(enc, true)
	}
	return store, db, schema
}

// enableFeed switches the feed on and returns the new epoch.
func enableFeed(t *testing.T, db *sql.DB, schema string) string {
	t.Helper()
	var epoch string
	if err := db.QueryRow(`SELECT admin.change_feed_enable($1)::text`, schema).Scan(&epoch); err != nil {
		t.Fatalf("admin.change_feed_enable: %v", err)
	}
	return epoch
}

// feedRows returns the run's rows in outbox order (xid, seq).
func feedRows(t *testing.T, db *sql.DB, runID string) []feedRow {
	t.Helper()
	rows, err := db.Query(`SELECT kind, status, def_name, change_seq, state_version, state::text, run_created_at FROM workflow_changes WHERE run_id = $1 ORDER BY xid, seq`, runID)
	if err != nil {
		t.Fatalf("reading the feed rows of %s: %v", runID, err)
	}
	defer rows.Close()
	var out []feedRow
	for rows.Next() {
		var r feedRow
		if err := rows.Scan(&r.Kind, &r.Status, &r.DefName, &r.ChangeSeq, &r.StateVersion, &r.State, &r.RunCreatedAt); err != nil {
			t.Fatalf("scanning a feed row: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading the feed rows: %v", err)
	}
	return out
}

func feedCount(t *testing.T, db *sql.DB, runID string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_changes WHERE run_id = $1`, runID).Scan(&n); err != nil {
		t.Fatalf("counting the feed rows of %s: %v", runID, err)
	}
	return n
}

// feedRun is a run created and claimed by the store, with the feed already on.
type feedRun struct {
	ID  string
	Gen int64
}

func newClaimedRun(t *testing.T, ctx context.Context, store *PostgresStore, label string) feedRun {
	t.Helper()
	id := newIntentWorkflow(t, ctx, store, label)
	wf, err := claimSpecific(t, ctx, store, id, "w-feed")
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: claim %s: %v", id, err)
	}
	return feedRun{ID: id, Gen: wf.Generation}
}

// step runs fn and returns the rows it added for the run (by count), failing the test on an error.
func stepRows(t *testing.T, db *sql.DB, runID, what string, fn func() error) int {
	t.Helper()
	before := feedCount(t, db, runID)
	if err := fn(); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return feedCount(t, db, runID) - before
}

func lastRow(t *testing.T, db *sql.DB, runID string) feedRow {
	t.Helper()
	rows := feedRows(t, db, runID)
	if len(rows) == 0 {
		t.Fatalf("the run %s has no feed row", runID)
	}
	return rows[len(rows)-1]
}

func uniq(prefix string) string { return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano()) }
