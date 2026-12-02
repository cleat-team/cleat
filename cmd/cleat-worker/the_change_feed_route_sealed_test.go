package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4553, slice 2 (PostgreSQL only). A real sealed store behind the real route: what the feed returns for a run is byte-equal to what /query returns for it, and neither the sentinel nor the
// cursor is written to a log. The database is this test's own (SuiteTestDB with a suite name nothing else uses), so turning the feed on there touches no other test.

func TestASealedChangeFeedRowIsByteEqualToTheQueryRead(t *testing.T) {
	db := testutil.SuiteTestDB(t, "cleat_worker_changefeed4553")
	ctx := context.Background()
	var schema string
	// Not current_schema(): the CI role is named cleat and migrations create a schema of that name, so "$user" resolves to an EMPTY schema there while the
	// tables live where the migrations built them. Ask where the feed's meta table is.
	if err := db.QueryRow(`SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = 'change_feed_meta' AND c.relkind = 'r'`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SELECT admin.change_feed_enable($1)`, schema); err != nil {
		t.Fatalf("enable the feed: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`SELECT admin.change_feed_disable($1)`, schema) })

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	prev := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(prev) })

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	enc, err := engine.NewPayloadEncryption(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	store := engine.NewPostgresStore(db).WithEncryption(enc, true).WithLogger(logger)

	const def = "feed-sealed-def"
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
		Changes []struct {
			RunID           string            `json:"run_id"`
			Kind            string            `json:"kind"`
			State           map[string]string `json:"state"`
			StateUnreadable bool              `json:"state_unreadable"`
		} `json:"changes"`
		Next string `json:"next"`
	}
	code, body := get("/api/workflows/changes?def_name=" + def + "&after=latest")
	var start page
	if err := json.Unmarshal(body, &start); code != 200 || err != nil || start.Next == "" {
		t.Fatalf("after=latest: %d %s (%v)", code, body, err)
	}

	runID := "feed-sealed-run"
	if _, _, err := store.StartNewRun(ctx, runID, def, 1, json.RawMessage(`{}`), "", engine.DefaultTenantUUID, 0); err != nil {
		t.Fatalf("start: %v", err)
	}
	wf, err := store.ClaimWorkflow(ctx, "w-feed")
	if err != nil || wf == nil || wf.ID != runID {
		t.Fatalf("PRECONDITION: claim %s: %v %v", runID, wf, err)
	}
	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	sentinel := "SENTINEL-" + base64.RawURLEncoding.EncodeToString(buf)
	if err := store.PublishQueryState(ctx, runID, "w-feed", wf.Generation, map[string]string{"probe": sentinel}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	var stored string
	if err := db.QueryRow(`SELECT state::text FROM workflow_changes WHERE run_id = $1 AND kind = 'changed' ORDER BY xid DESC, seq DESC LIMIT 1`, runID).Scan(&stored); err != nil || strings.Contains(stored, sentinel) {
		t.Fatalf("PRECONDITION: the stored feed row is missing or holds the sentinel in the clear (%v)", err)
	}

	// The bound passes the writes once nothing older is open; poll, never judge an early page.
	var got page
	var raw []byte
	for i := 0; i < 600; i++ {
		code, raw = get("/api/workflows/changes?def_name=" + def + "&after=" + start.Next)
		got = page{}
		if err := json.Unmarshal(raw, &got); code != 200 || err != nil {
			t.Fatalf("feed read: %d %s (%v)", code, raw, err)
		}
		seen := false
		for _, c := range got.Changes {
			seen = seen || (c.RunID == runID && c.Kind == "changed")
		}
		if seen {
			break
		}
		waitABit()
	}
	var fed map[string]string
	found, unreadable := false, false
	for _, c := range got.Changes {
		if c.RunID == runID && c.Kind == "changed" {
			found, fed, unreadable = true, c.State, c.StateUnreadable
		}
	}
	if !found {
		t.Fatalf("PRECONDITION: no changed row for the run on the page: %s", raw)
	}
	code, qbody := get("/api/workflows/" + runID + "/query")
	var q struct {
		State map[string]string `json:"state"`
	}
	if err := json.Unmarshal(qbody, &q); code != 200 || err != nil {
		t.Fatalf("/query: %d %s (%v)", code, qbody, err)
	}
	if fed["probe"] != sentinel || !reflect.DeepEqual(fed, q.State) {
		t.Errorf("the feed's state (has sentinel: %v, state_unreadable: %v) is not equal to /query's (has sentinel: %v)", fed["probe"] == sentinel, unreadable, q.State["probe"] == sentinel)
	}
	if strings.Contains(logs.String(), sentinel) {
		t.Errorf("the sentinel was written to a log")
	}
	if strings.Contains(logs.String(), start.Next) || strings.Contains(logs.String(), got.Next) {
		t.Errorf("a cursor was written to a log")
	}
}

func waitABit() { time.Sleep(50 * time.Millisecond) }
