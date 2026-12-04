package main

// cleat#4553, slice 4 (PostgreSQL only). The three waits that need the real read behind the real route: a change committed
// during a wait is delivered, a change held back by an open transaction is not skipped, and an epoch reset or a switch-off
// answers at the next poll. Plus the cross-tenant known-positive.
//
// Each test has its own suite database (testutil.SuiteTestDB with a name nothing else uses), so the unqualified DELETEs of
// other packages cannot reach it. The feed switch is global to a database, so the suite is the unit.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// countingFeedStore counts the polls a waiter makes, so a test can wait for "several empty polls have happened" without
// sleeping to let things settle. It embeds *engine.PostgresStore, so every other method is promoted.
type countingFeedStore struct {
	*engine.PostgresStore
	mu    sync.Mutex
	calls int
}

func (c *countingFeedStore) ReadChanges(ctx context.Context, req engine.ChangeFeedRead) (engine.ChangeFeedPage, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return c.PostgresStore.ReadChanges(ctx, req)
}

func (c *countingFeedStore) readCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// staticTenantFactory hands each tenant its own store and records nothing. fakeStoreFactory appends to an unlocked slice,
// which races when parked requests share one factory; these tests park requests, so they use this.
type staticTenantFactory struct {
	byTenant map[string]engine.WorkflowStore
}

func (f staticTenantFactory) OpenStore(_ context.Context, tenant string, _ ...string) (engine.WorkflowStore, io.Closer, error) {
	st, ok := f.byTenant[tenant]
	if !ok {
		return nil, nil, fmt.Errorf("staticTenantFactory: no store for tenant %s", tenant)
	}
	return st, nopCloser{}, nil
}
func (f staticTenantFactory) DriverName() string      { return "fake" }
func (f staticTenantFactory) Dialect() engine.Dialect { return engine.DialectPostgres }

type feedPage struct {
	Changes []struct {
		RunID string `json:"run_id"`
	} `json:"changes"`
	Next   string `json:"next"`
	Detail string `json:"detail"`
	Error  string `json:"error"`
}

// feedPG is one suite database behind the real route.
type feedPG struct {
	db     *sql.DB
	store  *engine.PostgresStore
	reader *countingFeedStore
	api    *apiServer
	mux    *http.ServeMux
	schema string
	def    string
}

func newFeedPG(t *testing.T, suite, def string) *feedPG {
	t.Helper()
	db := testutil.SuiteTestDB(t, suite)
	ctx := context.Background()
	var schema string
	if err := db.QueryRow(`SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = 'change_feed_meta' AND c.relkind = 'r'`).Scan(&schema); err != nil {
		t.Fatalf("find the schema holding change_feed_meta: %v", err)
	}
	if _, err := db.Exec(`SELECT admin.change_feed_enable($1)`, schema); err != nil {
		t.Fatalf("enable the feed: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`SELECT admin.change_feed_disable($1)`, schema) })

	store := engine.NewPostgresStore(db)
	if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: def, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1,
	}); err != nil {
		t.Fatalf("deploy %q: %v", def, err)
	}
	reader := &countingFeedStore{PostgresStore: store}
	api := &apiServer{store: store, worker: newTestWorker(&mockStore{}), maxBodySize: 1 << 20,
		factory: staticTenantFactory{byTenant: map[string]engine.WorkflowStore{engine.DefaultTenantUUID: reader}}}
	return &feedPG{db: db, store: store, reader: reader, api: api, mux: registerRoutes(http.NewServeMux(), api), schema: schema, def: def}
}

// readAs performs one GET as tenant.
func (h *feedPG) readAs(t *testing.T, tenant, target string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req = req.WithContext(auth.WithTenantID(req.Context(), uuid.MustParse(tenant)))
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// startWaitAs runs a waiting GET as tenant in a goroutine; the returned func cancels it and waits for it to return.
func (h *feedPG) startWaitAs(t *testing.T, tenant, target string) (done chan *httptest.ResponseRecorder, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ctx = auth.WithTenantID(ctx, uuid.MustParse(tenant))
	done = make(chan *httptest.ResponseRecorder, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		req := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		done <- rec
	}()
	return done, func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Errorf("the wait on %s did not return within 5s of its context being cancelled", target)
		}
	}
}

// latestCursor takes after=latest as tenant and returns the route's `next`.
func (h *feedPG) latestCursor(t *testing.T, tenant string) string {
	t.Helper()
	code, body := h.readAs(t, tenant, "/api/workflows/changes?def_name="+h.def+"&after=latest")
	var page feedPage
	if err := json.Unmarshal(body, &page); err != nil || code != http.StatusOK || page.Next == "" {
		t.Fatalf("after=latest as %s: %d %s (%v)", tenant, code, body, err)
	}
	return page.Next
}

func parsePage(t *testing.T, rec *httptest.ResponseRecorder) feedPage {
	t.Helper()
	var page feedPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("the body is not a page: %v: %s", err, rec.Body.String())
	}
	return page
}

func hasRun(page feedPage, runID string) bool {
	for _, c := range page.Changes {
		if c.RunID == runID {
			return true
		}
	}
	return false
}

// startRun starts a real run as tenant, which fires the change feed's created trigger.
func (h *feedPG) startRun(t *testing.T, tenant, runID string) {
	t.Helper()
	if _, _, err := h.store.StartNewRun(context.Background(), runID, h.def, 1, json.RawMessage(`{}`), "", tenant, 0); err != nil {
		t.Fatalf("start the run %q as %s: %v", runID, tenant, err)
	}
}

// TestAChangeFeedWaitAnswersWhenARunStarts is test (a)'s real half: a waiter parked on a cursor is answered by a run that
// starts during the wait.
func TestAChangeFeedWaitAnswersWhenARunStarts(t *testing.T) {
	const def = "feed-wait-commit-def"
	h := newFeedPG(t, "cleat_wk_feedwait4553commit", def)
	const tenant = engine.DefaultTenantUUID
	cursor := h.latestCursor(t, tenant)

	done, stop := h.startWaitAs(t, tenant, "/api/workflows/changes?def_name="+def+"&after="+cursor+"&wait=30000")
	defer stop()
	waitForChangeFeedWaiters(t, h.api, 1)
	select {
	case rec := <-done:
		t.Fatalf("the wait answered %d %s before any run started, want it parked", rec.Code, rec.Body.String())
	case <-time.After(150 * time.Millisecond):
	}

	const runID = "feed-wait-run"
	h.startRun(t, tenant, runID)
	select {
	case rec := <-done:
		if rec.Code != http.StatusOK || !hasRun(parsePage(t, rec), runID) {
			t.Fatalf("the wait answered %d %s, want 200 with the change for %s", rec.Code, rec.Body.String(), runID)
		}
	case <-time.After(3 * time.Second):
		h.explainUndelivered(t, tenant, runID, "the wait did not answer within 3s of "+runID+" starting")
	}
}

// TestAChangeFeedWaitDoesNotSkipAChangeHeldBackByAnOpenTransaction is test (b): a row that commits while an older
// transaction holds the bound back must still be delivered, not skipped by a poll that moved its cursor.
//
// The geometry is recorded and asserted: the holder's xid H, the committed row's (W, seq) read back, W > H, and during the
// hold the bound (pg_snapshot_xmin) has not passed H. The inequality, not equality: the cluster is shared with other test
// runs, whose older transactions only lower the bound, and the row is above it either way. If the geometry is not what this
// describes, the test says so rather than reporting a red it cannot explain.
func TestAChangeFeedWaitDoesNotSkipAChangeHeldBackByAnOpenTransaction(t *testing.T) {
	const def = "feed-wait-stall-def"
	h := newFeedPG(t, "cleat_wk_feedwait4553stall", def)
	const tenant = engine.DefaultTenantUUID
	ctx := context.Background()
	cursor := h.latestCursor(t, tenant)

	// The bound is long (15s) because the setup below -- a holder, a committed row, a bound read and two polls -- runs
	// before the release; if it ever outran the bound, the bound's own empty answer would be read as a skipped change.
	// The elapsed check before the release makes that case name itself.
	done, stop := h.startWaitAs(t, tenant, "/api/workflows/changes?def_name="+def+"&after="+cursor+"&wait=15000")
	waitStarted := time.Now()
	defer stop()
	waitForChangeFeedWaiters(t, h.api, 1)

	// Hold the bound back with an open transaction that has been assigned an xid.
	holder, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin the holding transaction: %v", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = holder.Rollback()
		}
	}()
	var hxidS string
	if err := holder.QueryRow(`SELECT pg_current_xact_id()::text`).Scan(&hxidS); err != nil {
		t.Fatalf("take the holder's xid: %v", err)
	}
	H, err := strconv.ParseUint(hxidS, 10, 64)
	if err != nil {
		t.Fatalf("the holder's xid %q is not a number: %v", hxidS, err)
	}

	// A row commits while H is still open: its xid is above H, so the bound (xmin) does not pass it yet.
	const runID = "feed-wait-stalled-run"
	h.startRun(t, tenant, runID)
	var wxidS string
	var seq int64
	if err := h.db.QueryRow(`SELECT xid::text, seq FROM workflow_changes WHERE tenant_id = $1 AND run_id = $2`,
		tenant, runID).Scan(&wxidS, &seq); err != nil {
		t.Fatalf("read back the committed row for %s: %v", runID, err)
	}
	W, err := strconv.ParseUint(wxidS, 10, 64)
	if err != nil {
		t.Fatalf("the row's xid %q is not a number: %v", wxidS, err)
	}
	t.Logf("geometry: holder H=%d, committed row W=%d seq=%d", H, W, seq)
	if W <= H {
		t.Fatalf("geometry is not the one this test describes: the row's xid %d is not above the holder's %d; re-run rather than report a red this cannot explain", W, H)
	}
	var xminS string
	var xmin uint64
	if err := h.db.QueryRow(`SELECT pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&xminS); err != nil {
		t.Fatalf("read the bound: %v", err)
	}
	xmin, err = strconv.ParseUint(xminS, 10, 64)
	if err != nil {
		t.Fatalf("the bound %q is not a number: %v", xminS, err)
	}
	// The property that makes the stall real is "the bound has NOT passed the holder", not "the bound IS the holder":
	// this cluster is shared with other packages' test runs, and an older transaction elsewhere only lowers xmin, which
	// still leaves W above it. READ: engine's own held-back read test asserts the same inequality (bound <= the holder's
	// xid), not equality.
	if xmin > H {
		t.Fatalf("PRECONDITION: the bound %d has already passed the holder's xid %d before the hold; re-run rather than report a red this cannot explain", xmin, H)
	}
	t.Logf("geometry: bound=%d (must not exceed the holder's %d)", xmin, H)

	// Several empty polls must pass while the bound is held back; a count is used, never a sleep.
	waitForFeedReadsReal(t, h.reader, h.reader.readCount()+2)

	// The setup must still be well inside the wait's own bound, or the bound's empty answer would be the next thing the
	// select receives and the failure below would name a skipped change that was not skipped.
	if elapsed := time.Since(waitStarted); elapsed >= 10*time.Second {
		t.Fatalf("PRECONDITION: the setup took %v of the wait's 15s bound; a bound answer would be reported as a skipped change — re-run rather than report a red this cannot explain", elapsed)
	}
	select {
	case rec := <-done:
		t.Fatalf("the wait answered %d %s while the row was still below the bound, want it parked", rec.Code, rec.Body.String())
	default:
	}

	// Release the bound; the row becomes visible and the wait must deliver it.
	if err := holder.Rollback(); err != nil {
		t.Fatalf("release the holding transaction: %v", err)
	}
	closed = true

	select {
	case rec := <-done:
		if rec.Code != http.StatusOK || !hasRun(parsePage(t, rec), runID) {
			t.Fatalf("the wait answered %d %s after the bound passed, want 200 with the change for %s (a change committed during a wait must not be skipped)", rec.Code, rec.Body.String(), runID)
		}
	case <-time.After(3 * time.Second):
		h.explainUndelivered(t, tenant, runID, "the wait did not deliver "+runID+" within 3s of the bound passing")
	}
}

// explainUndelivered makes a wait that answered empty, or did not answer, say WHICH case it is. The visibility bound is
// cluster-wide, so another package's open transaction on the same server can hold a committed row below it; that is a
// PRECONDITION failure rather than a defect in the wait. If the row IS below the bound, the wait lost a visible change and
// the failure is the test's real subject.
func (h *feedPG) explainUndelivered(t *testing.T, tenant, runID, what string) {
	t.Helper()
	var wxidS string
	if err := h.db.QueryRow(`SELECT xid::text FROM workflow_changes WHERE tenant_id = $1 AND run_id = $2`,
		tenant, runID).Scan(&wxidS); err != nil {
		t.Fatalf("%s; and the committed row for %s could not be read back: %v", what, runID, err)
	}
	W, err := strconv.ParseUint(wxidS, 10, 64)
	if err != nil {
		t.Fatalf("%s; the row's xid %q is not a number: %v", what, wxidS, err)
	}
	var xminS string
	if err := h.db.QueryRow(`SELECT pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&xminS); err != nil {
		t.Fatalf("%s; and the bound could not be read: %v", what, err)
	}
	xmin, err := strconv.ParseUint(xminS, 10, 64)
	if err != nil {
		t.Fatalf("%s; the bound %q is not a number: %v", what, xminS, err)
	}
	if xmin <= W {
		t.Fatalf("PRECONDITION: %s; the row's xid %d is not below the cluster-wide bound %d, so another transaction on this server is holding it back — re-run rather than report a red this cannot explain", what, W, xmin)
	}
	t.Fatalf("%s; the row's xid %d IS below the bound %d, so a visible change was not delivered", what, W, xmin)
}

// waitForFeedReadsReal spins until the counting store has been read at least n times, with a deadline.
func waitForFeedReadsReal(t *testing.T, c *countingFeedStore, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := c.readCount(); got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %d reads of the store, there were %d after 5s", n, c.readCount())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestAChangeFeedWaitAnswersAnEpochChangeAtTheNextPoll is test (c): an epoch reset answers 410 at the next poll, and a
// switch-off answers 409 -- neither waits for the bound.
func TestAChangeFeedWaitAnswersAnEpochChangeAtTheNextPoll(t *testing.T) {
	const def = "feed-wait-epoch-def"
	h := newFeedPG(t, "cleat_wk_feedwait4553epoch", def)
	const tenant = engine.DefaultTenantUUID

	t.Run("a reset epoch answers 410 at the next poll", func(t *testing.T) {
		cursor := h.latestCursor(t, tenant)
		done, stop := h.startWaitAs(t, tenant, "/api/workflows/changes?def_name="+def+"&after="+cursor+"&wait=30000")
		defer stop()
		waitForChangeFeedWaiters(t, h.api, 1)
		if _, err := h.db.Exec(`SELECT admin.change_feed_reset_epoch($1)`, h.schema); err != nil {
			t.Fatalf("reset the epoch: %v", err)
		}
		select {
		case rec := <-done:
			page := parsePage(t, rec)
			if rec.Code != http.StatusGone || page.Detail != "change_feed_cursor_expired" {
				t.Fatalf("the wait answered %d %s, want 410 change_feed_cursor_expired at the next poll", rec.Code, rec.Body.String())
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("the wait did not answer within 3s of an epoch reset; it swallowed the error and kept waiting")
		}
	})

	t.Run("a switch-off answers 409 at the next poll", func(t *testing.T) {
		// A fresh cursor: the reset above moved the epoch.
		cursor := h.latestCursor(t, tenant)
		done, stop := h.startWaitAs(t, tenant, "/api/workflows/changes?def_name="+def+"&after="+cursor+"&wait=30000")
		defer stop()
		waitForChangeFeedWaiters(t, h.api, 1)
		if _, err := h.db.Exec(`SELECT admin.change_feed_disable($1)`, h.schema); err != nil {
			t.Fatalf("disable the feed: %v", err)
		}
		select {
		case rec := <-done:
			page := parsePage(t, rec)
			if rec.Code != http.StatusConflict || page.Detail != "change_feed_disabled" {
				t.Fatalf("the wait answered %d %s, want 409 change_feed_disabled at the next poll", rec.Code, rec.Body.String())
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("the wait did not answer within 3s of the feed being switched off; it swallowed the error and kept waiting")
		}
	})
}

// TestAChangeFeedWaitIsNotWokenByAnotherTenantsChange is test (e), a cross-tenant known-positive: tenant B's waiter is not
// woken by tenant A's change and never sees it, and the same fixture as tenant A shows the row (so a refusal is not a
// broken fixture).
func TestAChangeFeedWaitIsNotWokenByAnotherTenantsChange(t *testing.T) {
	const def = "feed-wait-tenant-def"
	db := testutil.SuiteTestDB(t, "cleat_wk_feedwait4553tenant")
	ctx := context.Background()
	var schema string
	if err := db.QueryRow(`SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = 'change_feed_meta' AND c.relkind = 'r'`).Scan(&schema); err != nil {
		t.Fatalf("find the schema: %v", err)
	}
	if _, err := db.Exec(`SELECT admin.change_feed_enable($1)`, schema); err != nil {
		t.Fatalf("enable the feed: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`SELECT admin.change_feed_disable($1)`, schema) })

	store := engine.NewPostgresStore(db)
	storeA, storeB := store.WithTenant(tenantA), store.WithTenant(tenantB)
	for _, st := range []*engine.PostgresStore{storeA, storeB} {
		if err := st.DeployWorkflowDef(ctx, &engine.WorkflowDef{
			Name: def, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1,
		}); err != nil {
			t.Fatalf("deploy %q: %v", def, err)
		}
	}
	api := &apiServer{store: store, worker: newTestWorker(&mockStore{}), maxBodySize: 1 << 20,
		factory: staticTenantFactory{byTenant: map[string]engine.WorkflowStore{tenantA: storeA, tenantB: storeB}}}
	h := &feedPG{db: db, store: store, api: api, mux: registerRoutes(http.NewServeMux(), api), schema: schema, def: def}

	// B parks on B's own cursor. The bound is 5s and the "must not be woken at once" window below is 500ms: with the
	// window well inside the bound, an answer during it cannot be B's own bound answer, so the failure names the cause.
	cursorB := h.latestCursor(t, tenantB)
	doneB, stopB := h.startWaitAs(t, tenantB, "/api/workflows/changes?def_name="+def+"&after="+cursorB+"&wait=5000")
	defer stopB()
	waitForChangeFeedWaiters(t, h.api, 1)

	// A commits a change. B must not be woken by it.
	const runA1 = "feed-wait-tenant-a1"
	if _, _, err := storeA.StartNewRun(ctx, runA1, def, 1, json.RawMessage(`{}`), "", tenantA, 0); err != nil {
		t.Fatalf("start %s as tenant A: %v", runA1, err)
	}
	select {
	case rec := <-doneB:
		t.Fatalf("tenant B's wait was woken at once by tenant A's change: %d %s", rec.Code, rec.Body.String())
	case <-time.After(500 * time.Millisecond):
	}
	select {
	case rec := <-doneB:
		page := parsePage(t, rec)
		if rec.Code != http.StatusOK || len(page.Changes) != 0 {
			t.Fatalf("tenant B's bound answer was %d %s, want 200 with an empty page: B never sees A's change", rec.Code, rec.Body.String())
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("tenant B's wait did not answer within 8s of a 5s bound")
	}

	// The known-positive: the same fixture as tenant A shows a change.
	cursorA := h.latestCursor(t, tenantA)
	doneA, stopA := h.startWaitAs(t, tenantA, "/api/workflows/changes?def_name="+def+"&after="+cursorA+"&wait=3000")
	defer stopA()
	waitForChangeFeedWaiters(t, h.api, 1)
	const runA2 = "feed-wait-tenant-a2"
	if _, _, err := storeA.StartNewRun(ctx, runA2, def, 1, json.RawMessage(`{}`), "", tenantA, 0); err != nil {
		t.Fatalf("start %s as tenant A: %v", runA2, err)
	}
	select {
	case rec := <-doneA:
		if rec.Code != http.StatusOK || !hasRun(parsePage(t, rec), runA2) {
			t.Fatalf("tenant A's wait answered %d %s, want 200 with %s: the fixture works, so B's refusal is a real refusal", rec.Code, rec.Body.String(), runA2)
		}
	case <-time.After(3 * time.Second):
		h.explainUndelivered(t, tenantA, runA2, "tenant A's wait did not deliver "+runA2+" within 3s, so B's empty answer proves nothing")
	}
}
