package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// cleat#4553, slice 2. GET /api/workflows/changes, driven through the real route table with a store double that carries ReadChanges.
//
// THE DOUBLE. mockStore (worker_daemon_test.go) has no ReadChanges and is the no-feed store of H4. feedStore wraps it: embedding the *mockStore pointer promotes every WorkflowStore method, and
// ReadChanges is added here. noFeedStore embeds the engine.WorkflowStore INTERFACE, which promotes only the interface's methods, so a store that happens to implement ReadChanges loses it when
// wrapped -- which is the shape of a MySQL or SQL Server store, and of ShardedStore.

type feedStore struct {
	*mockStore
	readFn func(context.Context, engine.ChangeFeedRead) (engine.ChangeFeedPage, error)
	reads  []engine.ChangeFeedRead
}

func (f *feedStore) ReadChanges(ctx context.Context, req engine.ChangeFeedRead) (engine.ChangeFeedPage, error) {
	f.reads = append(f.reads, req)
	if f.readFn != nil {
		return f.readFn(ctx, req)
	}
	return engine.ChangeFeedPage{Next: engine.ChangeFeedCursor{Epoch: "e1"}}, nil
}

type noFeedStore struct{ engine.WorkflowStore }

func newFeedAPI(st engine.WorkflowStore) *apiServer {
	return &apiServer{store: st, worker: newTestWorker(&mockStore{}), maxBodySize: 1 << 20, factory: &fakeStoreFactory{fallback: st}}
}

func publicFeedStore() *feedStore {
	return &feedStore{mockStore: storeServing(engine.ExposureAuth, true)}
}

func getChanges(t *testing.T, api *apiServer, target string) (int, string) {
	t.Helper()
	return getChangesCtx(t, api, target, nil)
}

func getChangesCtx(t *testing.T, api *apiServer, target string, wrap func(context.Context) context.Context) (int, string) {
	t.Helper()
	mux := registerRoutes(http.NewServeMux(), api)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	ctx := auth.WithTenantID(req.Context(), exposureTestTenant)
	if wrap != nil {
		ctx = wrap(ctx)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(ctx))
	return rec.Code, rec.Body.String()
}

func TestChangesIsNotARunID(t *testing.T) {
	fs := publicFeedStore()
	var asked []string
	fs.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
		asked = append(asked, id)
		return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "ready"}, nil
	}
	api := newFeedAPI(fs)
	if code, body := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after=latest"); code != 200 {
		t.Fatalf("GET /api/workflows/changes = %d %s", code, body)
	}
	if len(fs.reads) != 1 || len(asked) != 0 {
		t.Errorf("ReadChanges reached %d times and the run route asked for %v: `changes` was taken for a run id", len(fs.reads), asked)
	}
	// The control: a path one segment longer is still the run route's.
	asked = nil
	getChanges(t, api, "/api/workflows/changes/terminal")
	if len(asked) == 0 || asked[0] != "changes" {
		t.Errorf("/api/workflows/changes/terminal did not reach the run routes (asked %v): the case is too wide", asked)
	}
}

func TestTheChangeFeedRouteRefusesWhatItCannotHonour(t *testing.T) {
	fs := publicFeedStore()
	api := newFeedAPI(fs)
	cur := encodeChangeFeedCursor(engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 7}}, exposureTestTenant.String(), "wfd")
	other := encodeChangeFeedCursor(engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 7}}, exposureTestTenant.String(), "another")
	for _, tc := range []struct{ name, q string }{
		{"no def_name", "after=latest"},
		{"no after", "def_name=wfd"},
		{"a malformed cursor", "def_name=wfd&after=not-a-cursor"},
		{"a cursor for another definition", "def_name=wfd&after=" + other},
	} {
		if code, body := getChanges(t, api, "/api/workflows/changes?"+tc.q); code != 400 {
			t.Errorf("%s: %d %s, want 400", tc.name, code, body)
		}
	}
	if len(fs.reads) != 0 {
		t.Errorf("a refused request reached the store %d times", len(fs.reads))
	}
	for _, tc := range []struct {
		q    string
		want int
	}{{"limit=abc", 100}, {"limit=0", 100}, {"limit=5000", 1000}, {"limit=7", 7}} {
		fs.reads = nil
		if code, body := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after="+cur+"&"+tc.q); code != 200 {
			t.Fatalf("%s: %d %s", tc.q, code, body)
		}
		if len(fs.reads) != 1 || fs.reads[0].Limit != tc.want {
			t.Errorf("%s: store saw %+v, want Limit %d", tc.q, fs.reads, tc.want)
		}
	}
}

func TestAnAbsentAndAnInternalDefinitionAreTheSame404(t *testing.T) {
	absent := &feedStore{mockStore: storeServing(engine.ExposureAuth, false)}
	internal := &feedStore{mockStore: storeServing(engine.ExposureInternal, true)}
	ca, ba := getChanges(t, newFeedAPI(absent), "/api/workflows/changes?def_name=wfd&after=latest")
	ci, bi := getChanges(t, newFeedAPI(internal), "/api/workflows/changes?def_name=wfd&after=latest")
	if ca != 404 || ci != 404 || ba != bi {
		t.Errorf("absent = %d %q, internal = %d %q: want the same 404 bytes", ca, ba, ci, bi)
	}
	if len(absent.reads)+len(internal.reads) != 0 {
		t.Errorf("a 404 definition reached the store")
	}
	failing := &feedStore{mockStore: storeServing(engine.ExposureAuth, true)}
	failing.listWorkflowDefsFn = func(context.Context, string) ([]engine.WorkflowDef, error) { return nil, errors.New("boom") }
	if code, _ := getChanges(t, newFeedAPI(failing), "/api/workflows/changes?def_name=wfd&after=latest"); code != 503 {
		t.Errorf("a definition read error answered %d, want 503", code)
	}
	if code, body := getChanges(t, newFeedAPI(publicFeedStore()), "/api/workflows/changes?def_name=wfd&after=latest"); code != 200 {
		t.Errorf("CONTROL: a public definition answered %d %s", code, body)
	}
}

func TestAShardedWorkerIsRefusedWith501(t *testing.T) {
	public := func() *mockStore { return storeServing(engine.ExposureAuth, true) }
	sharded, err := engine.NewShardedStore(
		[]engine.ShardConfig{{Name: "shard0"}, {Name: "shard1"}},
		[]engine.WorkflowStore{public(), public()},
		[]func() error{func() error { return nil }, func() error { return nil }})
	if err != nil {
		t.Fatalf("NewShardedStore: %v", err)
	}
	for name, st := range map[string]engine.WorkflowStore{
		"a sharded store":                          sharded,
		"a store with no feed (MySQL, SQL Server)": noFeedStore{public()},
	} {
		code, body := getChanges(t, newFeedAPI(st), "/api/workflows/changes?def_name=wfd&after=latest")
		var got map[string]string
		_ = json.Unmarshal([]byte(body), &got)
		if code != 501 || got["error"] != changeFeedUnavailableMessage {
			t.Errorf("%s: %d %s, want 501 with exactly changeFeedUnavailableMessage", name, code, body)
		}
	}
}

func TestTheChangeFeedRouteMapsDisabledAndExpired(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		detail string
	}{
		{engine.ErrChangeFeedDisabled, 409, "change_feed_disabled"},
		{engine.ErrChangeFeedCursorExpired, 410, "change_feed_cursor_expired"},
	} {
		fs := publicFeedStore()
		fs.readFn = func(context.Context, engine.ChangeFeedRead) (engine.ChangeFeedPage, error) {
			return engine.ChangeFeedPage{}, tc.err
		}
		code, body := getChanges(t, newFeedAPI(fs), "/api/workflows/changes?def_name=wfd&after=latest")
		var got map[string]string
		_ = json.Unmarshal([]byte(body), &got)
		if code != tc.status || got["detail"] != tc.detail || got["error"] == "" {
			t.Errorf("%v: %d %s, want %d with detail %q", tc.err, code, body, tc.status, tc.detail)
		}
	}
}

func TestTheChangeFeedRouteRedactsLikeTheQueryRoute(t *testing.T) {
	const secret = "sk-live-SECRET123"
	fs := publicFeedStore()
	row := engine.ChangeFeedRow{RunID: "r1", ChangeSeq: 1, Kind: "changed", State: map[string]string{"card": egressSecret, "plain": "ok"}}
	fs.readFn = func(context.Context, engine.ChangeFeedRead) (engine.ChangeFeedPage, error) {
		return engine.ChangeFeedPage{Rows: []engine.ChangeFeedRow{row}, Next: engine.ChangeFeedCursor{Epoch: "e1"}}, nil
	}
	fs.listQueryStateFn = func(context.Context, string) (map[string]string, error) { return row.State, nil }
	api := newFeedAPI(fs)
	_, plain := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after=latest")
	if !strings.Contains(plain, secret) {
		t.Fatalf("CONTROL: without redact=true the secret is not in the response (%s): the redaction below proves nothing", plain)
	}
	_, red := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after=latest&redact=true")
	if strings.Contains(red, secret) {
		t.Errorf("redact=true leaked the secret: %s", red)
	}
	var feed struct {
		Changes []struct{ State map[string]string }
	}
	_ = json.Unmarshal([]byte(red), &feed)
	want := engine.Redact(egressSecret)
	if len(feed.Changes) != 1 || feed.Changes[0].State["card"] != want || feed.Changes[0].State["plain"] != engine.Redact("ok") {
		t.Errorf("redacted state = %v, want each value passed through engine.Redact (card -> %q)", feed.Changes, want)
	}
}

func TestTheChangeFeedRouteNotesItsAuditMetadata(t *testing.T) {
	fs := publicFeedStore()
	api := newFeedAPI(fs)
	cur := encodeChangeFeedCursor(engine.ChangeFeedCursor{Epoch: "e1", Pos: engine.ChangeFeedPosition{XID: 7}}, exposureTestTenant.String(), "wfd")
	var slot *auth.AuditTarget
	code, body := getChangesCtx(t, api, "/api/workflows/changes?def_name=wfd&after="+cur, func(ctx context.Context) context.Context {
		ctx, slot = auth.WithAuditTarget(ctx)
		return ctx
	})
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(slot.Metadata()), &doc); err != nil {
		t.Fatalf("the noted metadata %q is not JSON: %v", slot.Metadata(), err)
	}
	if fmt.Sprint(doc) != fmt.Sprint(map[string]any{"def_name": "wfd", "limit": float64(100), "after": "cursor", "wait": float64(0)}) || len(doc) != 4 {
		t.Errorf("metadata = %v, want {def_name: wfd, limit: 100, after: cursor, wait: 0}", doc)
	}
	cursorMeta := slot.Metadata()
	// A wait is noted as the number of milliseconds asked for, and nothing else about it.
	code, body = getChangesCtx(t, api, "/api/workflows/changes?def_name=wfd&after=latest&wait=1500", func(ctx context.Context) context.Context {
		ctx, slot = auth.WithAuditTarget(ctx)
		return ctx
	})
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if err := json.Unmarshal([]byte(slot.Metadata()), &doc); err != nil {
		t.Fatalf("the noted metadata %q is not JSON: %v", slot.Metadata(), err)
	}
	if doc["wait"] != float64(1500) || len(doc) != 4 {
		t.Errorf("metadata = %v, want wait: 1500 and no other new key", doc)
	}
	if strings.Contains(cursorMeta, cur) {
		t.Errorf("the metadata holds the cursor text")
	}
}

func TestTheCursorTheRouteIssuesIsAcceptedBack(t *testing.T) {
	fs := publicFeedStore()
	fs.readFn = func(context.Context, engine.ChangeFeedRead) (engine.ChangeFeedPage, error) {
		return engine.ChangeFeedPage{Rows: nil, Next: engine.ChangeFeedCursor{Epoch: "epoch-1", Pos: engine.ChangeFeedPosition{XID: 42, Seq: 0}}}, nil
	}
	api := newFeedAPI(fs)
	code, body := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after=latest")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &raw); code != 200 || err != nil {
		t.Fatalf("%d %s (%v)", code, body, err)
	}
	if string(raw["changes"]) != "[]" {
		t.Errorf(`"changes" = %s, want [] (an array, never null)`, raw["changes"])
	}
	var next string
	_ = json.Unmarshal(raw["next"], &next)
	if next == "" {
		t.Fatalf(`"next" is empty`)
	}
	fs.reads = nil
	if code, body := getChanges(t, api, "/api/workflows/changes?def_name=wfd&after="+next); code != 200 {
		t.Fatalf("the cursor the route issued was refused: %d %s", code, body)
	}
	if len(fs.reads) != 1 || fs.reads[0].After == nil || fs.reads[0].After.Pos != (engine.ChangeFeedPosition{XID: 42, Seq: 0}) || fs.reads[0].After.Epoch != "epoch-1" {
		t.Errorf("the store received %+v, want the cursor (epoch-1, 42, 0)", fs.reads)
	}
}

func TestAnUnreadableFeedRowIsMarkedOnTheWire(t *testing.T) {
	status := "failed"
	fs := publicFeedStore()
	now := time.Now()
	fs.readFn = func(context.Context, engine.ChangeFeedRead) (engine.ChangeFeedPage, error) {
		return engine.ChangeFeedPage{Rows: []engine.ChangeFeedRow{
			{RunID: "unreadable", ChangeSeq: 2, Kind: "changed", Status: &status, ChangedAt: now, Unreadable: true},
			{RunID: "readable", ChangeSeq: 3, Kind: "changed", Status: &status, ChangedAt: now, State: map[string]string{"k": "v"}},
			{RunID: "gone", ChangeSeq: 4, Kind: "deleted", ChangedAt: now},
		}, Next: engine.ChangeFeedCursor{Epoch: "e1"}}, nil
	}
	_, body := getChanges(t, newFeedAPI(fs), "/api/workflows/changes?def_name=wfd&after=latest")
	var resp struct {
		Changes []map[string]json.RawMessage
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil || len(resp.Changes) != 3 {
		t.Fatalf("%s (%v)", body, err)
	}
	if string(resp.Changes[0]["state"]) != "null" || string(resp.Changes[0]["state_unreadable"]) != "true" {
		t.Errorf("the unreadable row = %v, want state null and state_unreadable true", resp.Changes[0])
	}
	if _, has := resp.Changes[1]["state_unreadable"]; has || string(resp.Changes[1]["state"]) != `{"k":"v"}` {
		t.Errorf("the readable row = %v, want no state_unreadable key", resp.Changes[1])
	}
	if _, has := resp.Changes[2]["state_unreadable"]; has || string(resp.Changes[2]["state"]) != "null" || string(resp.Changes[2]["status"]) != "null" {
		t.Errorf("the tombstone = %v, want state null, status null and no state_unreadable key", resp.Changes[2])
	}
}
