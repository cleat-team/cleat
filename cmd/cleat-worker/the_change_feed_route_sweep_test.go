package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4553, slice 3a (PostgreSQL only). A real store behind the real route: once the retention sweep has passed a cursor's position the cursor answers 410, and a fresh `after=latest` cursor is still
// accepted on the next poll. The database is this test's own (SuiteTestDB with a suite name nothing else uses).

func TestTheChangeFeedRouteAnswers410ForACursorBelowTheLowWaterMark(t *testing.T) {
	db := testutil.SuiteTestDB(t, "cleat_wk_feedsweep4553")
	ctx := context.Background()
	var schema string
	if err := db.QueryRow(`SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = 'change_feed_meta' AND c.relkind = 'r'`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SELECT admin.change_feed_enable($1)`, schema); err != nil {
		t.Fatalf("enable the feed: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`SELECT admin.change_feed_disable($1)`, schema) })

	store := engine.NewPostgresStore(db)
	const def = "feed-sweep-def"
	if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: def, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	api := &apiServer{store: store, worker: newTestWorker(&mockStore{}), maxBodySize: 1 << 20, factory: &fakeStoreFactory{fallback: store}}
	mux := registerRoutes(http.NewServeMux(), api)
	get := func(target string) (int, []byte) {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req = req.WithContext(auth.WithTenantID(req.Context(), uuid.MustParse(engine.DefaultTenantUUID)))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Bytes()
	}
	type page struct {
		Changes []json.RawMessage `json:"changes"`
		Next    string            `json:"next"`
		Detail  string            `json:"detail"`
	}
	read := func(target string) (int, page, []byte) {
		code, body := get(target)
		var p page
		if err := json.Unmarshal(body, &p); err != nil {
			t.Fatalf("%s: %d %s (%v)", target, code, body, err)
		}
		return code, p, body
	}
	code, start, body := read("/api/workflows/changes?def_name=" + def + "&after=latest")
	if code != 200 || start.Next == "" {
		t.Fatalf("after=latest: %d %s", code, body)
	}

	// One old-dated row, committed AFTER the cursor was taken: its xid is database-assigned and above the cursor.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SELECT set_config('cleat.tenant_id', $1, true)`, engine.DefaultTenantUUID); err != nil {
		t.Fatal(err)
	}
	var xidS string
	var seq int64
	if err := tx.QueryRow(`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind, changed_at)
		VALUES ($1, $2, 'feed-sweep-run', 1, 'created', now() - interval '10 days') RETURNING xid::text, seq`, engine.DefaultTenantUUID, def).Scan(&xidS, &seq); err != nil {
		t.Fatalf("insert the old row: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rowXID, _ := strconv.ParseUint(xidS, 10, 64)

	// PRECONDITION: sweep until the mark has reached the row. Its xid is database-assigned, so the sweep passes it only once the cluster-wide bound has; another open transaction holds that back.
	deadline := time.Now().Add(30 * time.Second)
	var last engine.ChangeFeedSweep
	for {
		r, err := store.SweepChangeFeed(ctx)
		if err != nil {
			t.Fatalf("SweepChangeFeed: %v", err)
		}
		last = r
		if r.Swept && (r.LowWater.XID > rowXID || (r.LowWater.XID == rowXID && r.LowWater.Seq >= seq)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("PRECONDITION: the sweep did not pass the row (xid %d seq %d) in 30 s: last Bound=%d Swept=%v P=%+v LowWater=%+v; another transaction holds an xid on this cluster", rowXID, seq, last.Bound, last.Swept, last.P, last.LowWater)
		}
		time.Sleep(50 * time.Millisecond)
	}

	code, _, body = read("/api/workflows/changes?def_name=" + def + "&after=" + start.Next)
	if code != http.StatusGone {
		t.Fatalf("a cursor below the low-water mark answered %d %s, want 410", code, body)
	}
	var e struct {
		Detail string `json:"detail"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(body, &e); err != nil || e.Detail != "change_feed_cursor_expired" || e.Error == "" {
		t.Errorf("the 410 body = %s, want detail change_feed_cursor_expired and a resync path in error", body)
	}

	// The idle-database half: after=latest, then an immediate poll from its next, is 200 with an empty page, never 410.
	code, latest, body := read("/api/workflows/changes?def_name=" + def + "&after=latest")
	if code != 200 {
		t.Fatalf("after=latest after a sweep: %d %s", code, body)
	}
	code, again, body := read("/api/workflows/changes?def_name=" + def + "&after=" + latest.Next)
	if code != 200 || len(again.Changes) != 0 {
		t.Errorf("a poll from a fresh latest cursor: %d %s, want 200 with an empty page", code, body)
	}
}
