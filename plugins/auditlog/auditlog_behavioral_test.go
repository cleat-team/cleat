// Package auditlog behavioral tests — fake DB + in-memory store, no PostgreSQL.
package auditlog

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"github.com/cleat-team/cleat/plugins/plugintest"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// In-memory fake DB store
// ---------------------------------------------------------------------------

type auditEventRow struct {
	id         uuid.UUID
	tenantID   uuid.UUID
	timestamp  time.Time
	method     string
	path       string
	statusCode int64
	userID     string
	ipAddress  string
	userAgent  string
	durationMs int64
	metadata   []byte
	seq        int64
}

type fakeDBStore struct {
	mu      sync.RWMutex
	events  []auditEventRow
	apiKeys map[string]string // key_hash_hex -> tenant_id string
	// heads is audit_chain_heads: tenant -> {seq, hash}. The chain's append is a
	// lock-read-insert-move sequence against it, and this double honours the sequence
	// rather than ignoring it, so a regression that skips the head is not papered over.
	heads map[string]*fakeHead
	// eventsRowsErr, when set, ends the events result set with this error at row
	// eventsRowsFailAt.
	eventsRowsErr    error
	eventsRowsFailAt int
}

type fakeHead struct {
	seq  int64
	hash string
}

func newFakeDBStore() *fakeDBStore {
	return &fakeDBStore{
		events:  make([]auditEventRow, 0),
		apiKeys: make(map[string]string),
		heads:   make(map[string]*fakeHead),
	}
}

// ---------------------------------------------------------------------------
// Fake SQL driver
// ---------------------------------------------------------------------------

type fakeConnector struct {
	store *fakeDBStore
}

func (c *fakeConnector) Connect(_ context.Context) (driver.Conn, error) {
	return &fakeConn{store: c.store}, nil
}
func (c *fakeConnector) Driver() driver.Driver { return &fakeDrv{} }

type fakeDrv struct{}

func (*fakeDrv) Open(_ string) (driver.Conn, error) {
	return nil, fmt.Errorf("fakeDriver: use sql.OpenDB")
}

type fakeConn struct {
	store *fakeDBStore
}

func (*fakeConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, fmt.Errorf("fakeConn: unexpected Prepare call")
}
func (*fakeConn) Close() error              { return nil }
func (*fakeConn) Begin() (driver.Tx, error) { return &fakeTx{}, nil }

type fakeTx struct{}

func (*fakeTx) Commit() error   { return nil }
func (*fakeTx) Rollback() error { return nil }

// --- ExecContext ---

func (c *fakeConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.store.mu.Lock()
	defer c.store.mu.Unlock()

	switch {
	case strings.Contains(query, "INSERT INTO audit_chain_heads"):
		tid, err := argString(args, 1)
		if err != nil {
			return nil, err
		}
		hash, err := argString(args, 2)
		if err != nil {
			return nil, err
		}
		if _, ok := c.store.heads[tid]; !ok {
			c.store.heads[tid] = &fakeHead{hash: hash}
		}
		return &fakeResult{rowsAffected: 1}, nil
	case strings.Contains(query, "UPDATE audit_chain_heads SET seq"):
		seq, err := argInt64(args, 1)
		if err != nil {
			return nil, err
		}
		hash, err := argString(args, 2)
		if err != nil {
			return nil, err
		}
		tid, err := argString(args, 3)
		if err != nil {
			return nil, err
		}
		was, err := argInt64(args, 4)
		if err != nil {
			return nil, err
		}
		h, ok := c.store.heads[tid]
		if !ok || h.seq != was {
			return &fakeResult{rowsAffected: 0}, nil
		}
		h.seq, h.hash = seq, hash
		return &fakeResult{rowsAffected: 1}, nil
	case strings.Contains(query, "INSERT INTO audit_events"):
		return c.execInsertAuditEvent(args)
	case strings.Contains(query, "DELETE FROM audit_events"):
		return c.execDeleteAuditEvents(args)
	default:
		return nil, fmt.Errorf("fakeConn: unexpected Exec query: %s", query)
	}
}

// --- QueryContext ---

func (c *fakeConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(query, "FROM audit_chain_heads"):
		c.store.mu.RLock()
		defer c.store.mu.RUnlock()
		tid, err := argString(args, 1)
		if err != nil {
			return nil, err
		}
		h, ok := c.store.heads[tid]
		if !ok {
			return &fakeRows{columns: []string{"seq", "hash"}}, nil
		}
		return &fakeRows{columns: []string{"seq", "hash"}, data: [][]driver.Value{{h.seq, h.hash}}}, nil
	case strings.Contains(query, "SELECT id, tenant_id, timestamp, method, path, status_code"):
		c.store.mu.RLock()
		defer c.store.mu.RUnlock()
		return c.queryAuditEvents(query, args)
	case strings.Contains(query, "tenant_api_keys") && strings.Contains(query, "tenant_id"):
		c.store.mu.RLock()
		defer c.store.mu.RUnlock()
		return c.queryTenantLookup(args)
	default:
		return nil, fmt.Errorf("fakeConn: unexpected Query query: %s", query)
	}
}

// ---------------------------------------------------------------------------
// Exec implementations
// ---------------------------------------------------------------------------

func (c *fakeConn) execInsertAuditEvent(args []driver.NamedValue) (driver.Result, error) {
	// The id is arg 1 and every other argument shifted by one when cleat#958
	// made the caller supply it. Before that this fake INVENTED an id with
	// uuid.New(), which is the shape that hid the defect: the double had an
	// opinion the database did not share, so a statement MySQL rejected --
	// `Field 'id' doesn't have a default value` -- looked fine here.
	//
	// It now reads what the caller actually sent and rejects anything that is
	// not a UUID, so a regression to omitting the id fails rather than being
	// papered over.
	idStr, err := argString(args, 1)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(idStr)
	if err != nil {
		return nil, fmt.Errorf("audit insert supplied %q as the id, which is not a UUID: %w\n\n"+
			"The caller must supply the id: MySQL's audit_events.id is CHAR(36) with no default, "+
			"so an insert that omits it fails there while succeeding on PostgreSQL and SQL Server "+
			"(cleat#958)", idStr, err)
	}
	tenantID, err := argString(args, 2)
	if err != nil {
		return nil, err
	}
	method, err := argString(args, 4)
	if err != nil {
		return nil, err
	}
	path, err := argString(args, 5)
	if err != nil {
		return nil, err
	}
	statusCode, err := argInt64(args, 6)
	if err != nil {
		return nil, err
	}
	userID, err := argString(args, 7)
	if err != nil {
		return nil, err
	}
	ipAddress, err := argString(args, 8)
	if err != nil {
		return nil, err
	}
	userAgent, err := argString(args, 9)
	if err != nil {
		return nil, err
	}
	durationMs, err := argInt64(args, 10)
	if err != nil {
		return nil, err
	}

	// This double does not run the rest of the append (the stored-metadata read, the
	// row hash, the head move), so the head never advances and every row would arrive with
	// seq 1. It numbers the tenant's rows itself, as the head would.
	var seq int64
	for _, e := range c.store.events {
		if e.tenantID.String() == tenantID && e.seq > seq {
			seq = e.seq
		}
	}
	seq++

	c.store.events = append(c.store.events, auditEventRow{
		seq:        seq,
		id:         id,
		tenantID:   uuid.MustParse(tenantID),
		timestamp:  time.Now(),
		method:     method,
		path:       path,
		statusCode: statusCode,
		userID:     userID,
		ipAddress:  ipAddress,
		userAgent:  userAgent,
		durationMs: durationMs,
		metadata:   []byte("{}"),
	})
	return &fakeResult{rowsAffected: 1}, nil
}

func (c *fakeConn) execDeleteAuditEvents(args []driver.NamedValue) (driver.Result, error) {
	cutoffVal, err := argAny(args, 1)
	if err != nil {
		return nil, err
	}
	cutoff, ok := cutoffVal.(time.Time)
	if !ok {
		return nil, fmt.Errorf("arg 1: want time.Time, got %T", cutoffVal)
	}

	var remaining []auditEventRow
	var deleted int64
	for _, e := range c.store.events {
		if e.timestamp.Before(cutoff) {
			deleted++
		} else {
			remaining = append(remaining, e)
		}
	}
	c.store.events = remaining
	return &fakeResult{rowsAffected: deleted}, nil
}

// ---------------------------------------------------------------------------
// Query implementations
// ---------------------------------------------------------------------------

// eventsPredicate is one `<column> <op> $N` comparison of the events query. The fake applies
// each by the placeholder number it names, so a clause added to or removed from the statement
// cannot shift the arguments of the others.
var eventsPredicate = regexp.MustCompile(`\b(method|path|status_code|user_id|timestamp|seq) (=|<|>=|<=) \$(\d+)`)

// queryAuditEvents handles the SELECT ... FROM audit_events WHERE tenant_id = $1 ... of
// GET /audit/events: the tenant, the comparisons above, `seq IS NULL`, the order and the LIMIT.
func (c *fakeConn) queryAuditEvents(query string, args []driver.NamedValue) (driver.Rows, error) {
	tenantID, err := argString(args, 1)
	if err != nil {
		return nil, err
	}
	tid := uuid.MustParse(tenantID)

	var results []auditEventRow
	for _, e := range c.store.events {
		if e.tenantID == tid {
			results = append(results, e)
		}
	}
	// Every fake row is chained, so the unchained phase finds nothing.
	if strings.Contains(query, "seq IS NULL") {
		results = nil
	}
	for _, m := range eventsPredicate.FindAllStringSubmatch(query, -1) {
		col, op := m[1], m[2]
		n, _ := strconv.Atoi(m[3])
		v, err := argAny(args, n)
		if err != nil {
			return nil, err
		}
		var kept []auditEventRow
		for _, e := range results {
			if eventsMatch(e, col, op, v) {
				kept = append(kept, e)
			}
		}
		results = kept
	}

	sort.Slice(results, func(i, j int) bool { return results[i].seq > results[j].seq })

	if m := regexp.MustCompile(`LIMIT \$(\d+)`).FindStringSubmatch(query); m != nil {
		n, _ := strconv.Atoi(m[1])
		if v, err := argAny(args, n); err == nil {
			if lim, ok := v.(int64); ok && lim >= 0 && int(lim) < len(results) {
				results = results[:lim]
			}
		}
	}
	return c.buildEventRows(results)
}

func eventsMatch(e auditEventRow, col, op string, v any) bool {
	switch col {
	case "method", "path", "user_id":
		s, _ := v.(string)
		got := map[string]string{"method": e.method, "path": e.path, "user_id": e.userID}[col]
		return got == s
	case "status_code":
		n, _ := v.(int64)
		return e.statusCode == n
	case "seq":
		n, _ := v.(int64)
		return e.seq < n
	case "timestamp":
		t, _ := v.(time.Time)
		if op == ">=" {
			return !e.timestamp.Before(t)
		}
		return !e.timestamp.After(t)
	}
	return false
}

func (c *fakeConn) queryTenantLookup(args []driver.NamedValue) (driver.Rows, error) {
	keyHash, err := argBytes(args, 1)
	if err != nil {
		return nil, err
	}
	hashHex := fmt.Sprintf("%x", keyHash)
	tid, ok := c.store.apiKeys[hashHex]
	if !ok {
		return &fakeRows{columns: plugintest.APIKeyLookupColumns}, nil
	}
	return &fakeRows{
		columns: plugintest.APIKeyLookupColumns,
		data:    [][]driver.Value{{tid, fakeKeyID(hashHex).String(), nil, nil, nil, nil}},
	}, nil
}

// fakeKeyID is the key id this fake serves for a key hash (cleat#3623): stable, a valid uuid, and a
// function of the hash alone, so the tests that populate apiKeys need not also name an id and a test
// that wants the subject a key will be recorded under can compute it from the same hash.
func fakeKeyID(keyHashHex string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(keyHashHex))
}

func (c *fakeConn) buildEventRows(events []auditEventRow) (driver.Rows, error) {
	columns := []string{"id", "tenant_id", "timestamp", "method", "path", "status_code", "user_id", "ip_address", "user_agent", "duration_ms", "metadata", "seq", "micros"}
	var data [][]driver.Value
	for _, e := range events {
		data = append(data, []driver.Value{
			e.id.String(),
			e.tenantID.String(),
			e.timestamp,
			e.method,
			e.path,
			e.statusCode,
			e.userID,
			e.ipAddress,
			e.userAgent,
			e.durationMs,
			e.metadata,
			e.seq,
			e.timestamp.UnixMicro(),
		})
	}
	return &fakeRows{columns: columns, data: data, failAt: c.store.eventsRowsFailAt, failErr: c.store.eventsRowsErr}, nil
}

// ---------------------------------------------------------------------------
// Argument extractors
// ---------------------------------------------------------------------------

func argString(args []driver.NamedValue, ordinal int) (string, error) {
	for _, a := range args {
		if a.Ordinal == ordinal {
			switch v := a.Value.(type) {
			case string:
				return v, nil
			case []byte:
				return string(v), nil
			default:
				return "", fmt.Errorf("arg %d: want string, got %T", ordinal, a.Value)
			}
		}
	}
	return "", fmt.Errorf("arg %d not found", ordinal)
}

func argBytes(args []driver.NamedValue, ordinal int) ([]byte, error) {
	for _, a := range args {
		if a.Ordinal == ordinal {
			b, ok := a.Value.([]byte)
			if !ok {
				return nil, fmt.Errorf("arg %d: want []byte, got %T", ordinal, a.Value)
			}
			return b, nil
		}
	}
	return nil, fmt.Errorf("arg %d not found", ordinal)
}

func argInt64(args []driver.NamedValue, ordinal int) (int64, error) {
	for _, a := range args {
		if a.Ordinal == ordinal {
			switch v := a.Value.(type) {
			case int64:
				return v, nil
			case float64:
				return int64(v), nil
			default:
				return 0, fmt.Errorf("arg %d: want int64, got %T", ordinal, a.Value)
			}
		}
	}
	return 0, fmt.Errorf("arg %d not found", ordinal)
}

func argAny(args []driver.NamedValue, ordinal int) (driver.Value, error) {
	for _, a := range args {
		if a.Ordinal == ordinal {
			return a.Value, nil
		}
	}
	return nil, fmt.Errorf("arg %d not found", ordinal)
}

// ---------------------------------------------------------------------------
// driver.Result / driver.Rows stubs
// ---------------------------------------------------------------------------

type fakeResult struct {
	rowsAffected int64
}

func (r *fakeResult) LastInsertId() (int64, error) { return 0, nil }
func (r *fakeResult) RowsAffected() (int64, error) { return r.rowsAffected, nil }

type fakeRows struct {
	columns []string
	data    [][]driver.Value
	pos     int
	// failErr, when set, is returned by Next instead of the row at index failAt, which is
	// how a result set that breaks part way through reads to database/sql.
	failAt  int
	failErr error
}

func (r *fakeRows) Columns() []string { return r.columns }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.failErr != nil && r.pos == r.failAt {
		return r.failErr
	}
	if r.pos >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.pos])
	r.pos++
	return nil
}

// ---------------------------------------------------------------------------
// Test setup
// ---------------------------------------------------------------------------

var testTenantID = uuid.MustParse("00000000-0000-0000-0000-000000000001")
var testTenantStr = testTenantID.String()

// setupTestPlugin creates a Plugin wired to an in-memory fake database.
// READ (Middleware): the default all policy records requests; auth middleware
// authenticates requests with "Authorization: Bearer test-api-key".
func setupTestPlugin(t *testing.T) (*Plugin, http.Handler, *fakeDBStore) {
	t.Helper()

	store := newFakeDBStore()

	// Pre-populate tenant API key so the auth middleware succeeds.
	keyHash := sha256.Sum256([]byte("test-api-key"))
	store.apiKeys[fmt.Sprintf("%x", keyHash)] = testTenantStr

	db := sql.OpenDB(&fakeConnector{store: store})
	t.Cleanup(func() { db.Close() })

	p := &Plugin{
		db:     &engine.SQLDBAdapter{DB: db},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		config: Config{RetentionDays: 90},
	}

	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}

	// Auth middleware -> Plugin middleware -> Mux.
	handler := auth.MiddlewareWithMux(engine.NewPostgresStore(db), false, mux)(p.Middleware(mux))
	return p, handler, store
}

func authedRequest(method, target string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("Authorization", "Bearer test-api-key")
	return req
}

// waitForEventCount polls the store until at least n events exist or timeout.
func waitForEventCount(store *fakeDBStore, n int, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		store.mu.RLock()
		cnt := len(store.events)
		store.mu.RUnlock()
		if cnt >= n {
			return true
		}
		select {
		case <-deadline:
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// ---------------------------------------------------------------------------
// Behavioral tests
// ---------------------------------------------------------------------------

// TestMiddlewareRecordsEvent verifies that a request passing through the
// plugin middleware creates an audit event in the database.
func TestMiddlewareRecordsEvent(t *testing.T) {
	_, handler, store := setupTestPlugin(t)

	req := authedRequest("GET", "/audit/events", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !waitForEventCount(store, 1, time.Second) {
		t.Fatal("timed out waiting for audit event")
	}

	store.mu.RLock()
	event := store.events[0]
	store.mu.RUnlock()

	if event.method != "GET" {
		t.Errorf("expected method GET, got %s", event.method)
	}
	if event.path != "/audit/events" {
		t.Errorf("expected path /audit/events, got %s", event.path)
	}
	if event.tenantID != testTenantID {
		t.Errorf("expected tenant %s, got %s", testTenantStr, event.tenantID)
	}
}

// TestCreateAndQueryEvents creates events via middleware requests, then
// queries the audit log endpoint and verifies the response includes them.
func TestCreateAndQueryEvents(t *testing.T) {
	_, handler, store := setupTestPlugin(t)

	// Make two requests that will be recorded as audit events.
	for i := 0; i < 2; i++ {
		req := authedRequest("GET", "/audit/events", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /audit/events returned %d: %s", rec.Code, rec.Body.String())
		}
	}

	if !waitForEventCount(store, 2, time.Second) {
		t.Fatal("timed out waiting for 2 audit events")
	}

	// Now query via the route. Each event *about* querying also gets recorded,
	// so we have 4 total: events[0,1] from our two intentional requests,
	// and events[2,3] from the last two GET /audit/events calls.
	// The route returns all events for this tenant. Since we've made 4 total
	// requests through the middleware, we should see 4 events in the response.
	req := authedRequest("GET", "/audit/events", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /audit/events returned %d: %s", rec.Code, rec.Body.String())
	}

	// Wait for the last event to be recorded.
	if !waitForEventCount(store, 3, time.Second) {
		t.Fatal("timed out waiting for 3 audit events")
	}

	var events []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	// We should have events in the response (at least 2 from our original requests).
	if len(events) < 2 {
		t.Fatalf("expected at least 2 events, got %d", len(events))
	}

	// Events are in chain order: seq descending (cleat#4543; it was timestamp
	// descending before, and the two disagree for a row that was retried).
	for i := 1; i < len(events); i++ {
		s1, _ := events[i-1]["seq"].(float64)
		s2, _ := events[i]["seq"].(float64)
		if s1 <= s2 {
			t.Errorf("events not in descending seq order at index %d (%v then %v)", i, s1, s2)
		}
	}
}

// TestFilterByTenant verifies tenant isolation: events from different tenants
// are only visible to their respective tenant.
func TestFilterByTenant(t *testing.T) {
	store := newFakeDBStore()

	// Setup two tenants with API keys.
	tenantA := testTenantStr
	tenantB := uuid.MustParse("00000000-0000-0000-0000-000000000002").String()

	keyHashA := sha256.Sum256([]byte("key-a"))
	store.apiKeys[fmt.Sprintf("%x", keyHashA)] = tenantA

	keyHashB := sha256.Sum256([]byte("key-b"))
	store.apiKeys[fmt.Sprintf("%x", keyHashB)] = tenantB

	// Manually insert events for both tenants.
	store.events = append(store.events,
		auditEventRow{id: uuid.New(), tenantID: uuid.MustParse(tenantA), timestamp: time.Now(), method: "GET", path: "/tenant-a"},
		auditEventRow{id: uuid.New(), tenantID: uuid.MustParse(tenantB), timestamp: time.Now(), method: "POST", path: "/tenant-b"},
	)

	db := sql.OpenDB(&fakeConnector{store: store})
	defer db.Close()

	p := &Plugin{
		db:     &engine.SQLDBAdapter{DB: db},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		config: Config{RetentionDays: 90},
	}

	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}

	handler := auth.MiddlewareWithMux(engine.NewPostgresStore(db), false, mux)(p.Middleware(mux))

	// Query as tenant A — should only see the GET /tenant-a event.
	req := httptest.NewRequest("GET", "/audit/events", nil)
	req.Header.Set("Authorization", "Bearer key-a")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var eventsA []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &eventsA); err != nil {
		t.Fatalf("failed to decode: %v", err)
	}
	if len(eventsA) != 1 {
		t.Fatalf("tenant A: expected 1 event, got %d", len(eventsA))
	}
	if eventsA[0]["method"] != "GET" {
		t.Errorf("tenant A: expected method GET, got %s", eventsA[0]["method"])
	}
	if eventsA[0]["path"] != "/tenant-a" {
		t.Errorf("tenant A: expected path /tenant-a, got %s", eventsA[0]["path"])
	}

	// Query as tenant B — should only see the POST /tenant-b event.
	req = httptest.NewRequest("GET", "/audit/events", nil)
	req.Header.Set("Authorization", "Bearer key-b")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	var eventsB []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &eventsB); err != nil {
		t.Fatalf("failed to decode: %v", err)
	}
	if len(eventsB) != 1 {
		t.Fatalf("tenant B: expected 1 event, got %d", len(eventsB))
	}
	if eventsB[0]["method"] != "POST" {
		t.Errorf("tenant B: expected method POST, got %s", eventsB[0]["method"])
	}
}

// TestFilterByTimeRange creates events at different timestamps and verifies
// the from/to query parameters filter correctly.
func TestFilterByTimeRange(t *testing.T) {
	store := newFakeDBStore()

	keyHash := sha256.Sum256([]byte("test-api-key"))
	store.apiKeys[fmt.Sprintf("%x", keyHash)] = testTenantStr

	now := time.Now()
	// Insert events with known timestamps.
	store.events = []auditEventRow{
		{id: uuid.New(), tenantID: testTenantID, timestamp: now.Add(-2 * time.Hour), method: "GET", path: "/old"},
		{id: uuid.New(), tenantID: testTenantID, timestamp: now, method: "GET", path: "/current"},
		{id: uuid.New(), tenantID: testTenantID, timestamp: now.Add(2 * time.Hour), method: "GET", path: "/future"},
	}

	db := sql.OpenDB(&fakeConnector{store: store})
	defer db.Close()

	p := &Plugin{
		db:     &engine.SQLDBAdapter{DB: db},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		config: Config{RetentionDays: 90},
	}

	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}

	handler := auth.MiddlewareWithMux(engine.NewPostgresStore(db), false, mux)(mux)

	// Query with from=now-1h, to=now+1h — should only get /current.
	from := now.Add(-1 * time.Hour).Format(time.RFC3339)
	to := now.Add(1 * time.Hour).Format(time.RFC3339)

	req := authedRequest("GET", fmt.Sprintf("/audit/events?from=%s&to=%s", from, to), nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var events []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil {
		t.Fatalf("failed to decode: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event in time range, got %d: %+v", len(events), events)
	}
	if events[0]["path"] != "/current" {
		t.Errorf("expected path /current, got %s", events[0]["path"])
	}
}

// TestFilterByMethod verifies filtering audit events by HTTP method.
func TestFilterByMethod(t *testing.T) {
	store := newFakeDBStore()

	keyHash := sha256.Sum256([]byte("test-api-key"))
	store.apiKeys[fmt.Sprintf("%x", keyHash)] = testTenantStr

	store.events = []auditEventRow{
		{id: uuid.New(), tenantID: testTenantID, timestamp: time.Now(), method: "GET", path: "/resource", statusCode: 200},
		{id: uuid.New(), tenantID: testTenantID, timestamp: time.Now(), method: "POST", path: "/resource", statusCode: 201},
		{id: uuid.New(), tenantID: testTenantID, timestamp: time.Now(), method: "DELETE", path: "/resource", statusCode: 204},
	}

	db := sql.OpenDB(&fakeConnector{store: store})
	defer db.Close()

	p := &Plugin{
		db:     &engine.SQLDBAdapter{DB: db},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		config: Config{RetentionDays: 90},
	}

	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}

	handler := auth.MiddlewareWithMux(engine.NewPostgresStore(db), false, mux)(mux)

	req := authedRequest("GET", "/audit/events?method=POST", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var events []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil {
		t.Fatalf("failed to decode: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event with method POST, got %d", len(events))
	}
	if events[0]["method"] != "POST" {
		t.Errorf("expected method POST, got %s", events[0]["method"])
	}
}

// TestFilterByStatus verifies filtering audit events by status code.
func TestFilterByStatus(t *testing.T) {
	store := newFakeDBStore()

	keyHash := sha256.Sum256([]byte("test-api-key"))
	store.apiKeys[fmt.Sprintf("%x", keyHash)] = testTenantStr

	store.events = []auditEventRow{
		{id: uuid.New(), tenantID: testTenantID, timestamp: time.Now(), method: "GET", path: "/ok", statusCode: 200},
		{id: uuid.New(), tenantID: testTenantID, timestamp: time.Now(), method: "GET", path: "/not-found", statusCode: 404},
		{id: uuid.New(), tenantID: testTenantID, timestamp: time.Now(), method: "GET", path: "/error", statusCode: 500},
	}

	db := sql.OpenDB(&fakeConnector{store: store})
	defer db.Close()

	p := &Plugin{
		db:     &engine.SQLDBAdapter{DB: db},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		config: Config{RetentionDays: 90},
	}

	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}

	handler := auth.MiddlewareWithMux(engine.NewPostgresStore(db), false, mux)(mux)

	req := authedRequest("GET", "/audit/events?status=404", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var events []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil {
		t.Fatalf("failed to decode: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event with status 404, got %d", len(events))
	}
	if int(events[0]["status_code"].(float64)) != 404 {
		t.Errorf("expected status_code 404, got %v", events[0]["status_code"])
	}
}

// Retention is exercised against real databases, in chain_retention_test.go: it moves
// a per-tenant floor in the same transaction as the delete, and a double that ignored
// that would pass while proving nothing (cleat#2047).

// TestQueryEventsLimit verifies the limit parameter.
func TestQueryEventsLimit(t *testing.T) {
	store := newFakeDBStore()

	keyHash := sha256.Sum256([]byte("test-api-key"))
	store.apiKeys[fmt.Sprintf("%x", keyHash)] = testTenantStr

	// Insert 5 events.
	for i := 0; i < 5; i++ {
		store.events = append(store.events, auditEventRow{
			id: uuid.New(), tenantID: testTenantID, timestamp: time.Now(),
			method: "GET", path: fmt.Sprintf("/item-%d", i),
		})
	}

	db := sql.OpenDB(&fakeConnector{store: store})
	defer db.Close()

	p := &Plugin{
		db:     &engine.SQLDBAdapter{DB: db},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		config: Config{RetentionDays: 90},
	}

	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}

	handler := auth.MiddlewareWithMux(engine.NewPostgresStore(db), false, mux)(mux)

	req := authedRequest("GET", "/audit/events?limit=2", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var events []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil {
		t.Fatalf("failed to decode: %v", err)
	}
	if len(events) > 2 {
		t.Fatalf("expected at most 2 events with limit=2, got %d", len(events))
	}
}

// =========================================================================
// Migrations
// =========================================================================

func TestAL_Migrations(t *testing.T) {
	p := &Plugin{}
	migrations := p.Migrations()
	if len(migrations) == 0 {
		t.Fatal("expected at least 1 migration")
	}
	// One shared predicate, not a seventh inline copy. cleat#1513 extracted it
	// after thirteen plugins were found carrying their own and already
	// drifting -- three checked Up and not Down.
	plugintest.AssertMigrationsDoSomething(t, migrations)
}

// =========================================================================
// Background Run
// =========================================================================

func TestAL_Run_NilDB(t *testing.T) {
	p := &Plugin{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run with nil DB: want nil, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after cancel")
	}
}

func TestAL_Run_Cancel(t *testing.T) {
	p, _, store := setupTestPlugin(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run cancel: want nil, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after cancel")
	}

	// Verify the store is still usable after Run returns.
	store.mu.RLock()
	_ = len(store.events)
	store.mu.RUnlock()
}

// =========================================================================
// RegisterRoutes — nil mux error
// =========================================================================

func TestAL_RegisterRoutes_NilMux(t *testing.T) {
	p := &Plugin{}
	err := p.RegisterRoutes(nil)
	if err == nil || !strings.Contains(err.Error(), "nil mux") {
		t.Errorf("want nil mux error, got: %v", err)
	}
}

// =========================================================================
// writeError helper
// =========================================================================

func TestAL_WriteError(t *testing.T) {
	p := &Plugin{}
	rec := httptest.NewRecorder()
	p.writeError(rec, http.StatusBadRequest, "test error")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("want 400, got %d", rec.Code)
	}
	var m map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if m["error"] != "test error" {
		t.Errorf("want 'test error', got %q", m["error"])
	}
}

// =========================================================================
// handleQueryEvents — error paths
// =========================================================================

func TestAL_HandleQueryEvents_MissingTenant(t *testing.T) {
	p := &Plugin{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/audit/events", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("missing tenant: want 401, got %d: %s", rec.Code, rec.Body.String())
	}
}

// =========================================================================
// Plugin info
// =========================================================================

func TestAL_PluginInfo(t *testing.T) {
	p := &Plugin{}
	info := p.Info()
	if info.Name != "audit-log" {
		t.Errorf("want 'audit-log', got %q", info.Name)
	}
	if info.Version == "" {
		t.Error("version should not be empty")
	}
}

// An error that ends the row loop (a dropped connection, a deadlock victim) is a 500, not a
// short page: a client that took a short page for the whole trail would stop early. The
// real stores cannot be made to fail part way through a result set on demand, so this one
// runs on the fake driver. Falsified by dropping the rows.Err() check in queryEventsPage.
func TestEventsAnswer500WhenTheRowsFailPartWay(t *testing.T) {
	store := newFakeDBStore()
	db := sql.OpenDB(&fakeConnector{store: store})
	t.Cleanup(func() { db.Close() })
	p := &Plugin{
		db:     &engine.SQLDBAdapter{DB: db},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		config: Config{RetentionDays: 90},
	}
	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatal(err)
	}

	tenant, other := uuid.New(), uuid.New()
	var mine, theirs []string
	add := func(tenant uuid.UUID, seq int64, ids *[]string) {
		id := uuid.New()
		*ids = append(*ids, id.String())
		store.events = append(store.events, auditEventRow{id: id, tenantID: tenant, seq: seq, timestamp: time.Now(),
			method: "GET", path: "/x", statusCode: 200, metadata: []byte("{}")})
	}
	for i := int64(1); i <= 5; i++ {
		add(tenant, i, &mine)
	}
	for i := int64(1); i <= 3; i++ {
		add(other, i, &theirs)
	}
	get := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/audit/events?limit=2", nil)
		req = req.WithContext(auth.WithTenantID(req.Context(), tenant))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	store.eventsRowsFailAt, store.eventsRowsErr = 2, fmt.Errorf("connection reset (test)")
	rec := get()
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500 when the rows fail part way", rec.Code)
	}
	if got, want := strings.TrimSpace(rec.Body.String()), `{"error":"failed to read audit events"}`; got != want {
		t.Errorf("body %s, want %s", got, want)
	}
	for _, id := range append(append([]string{}, mine...), theirs...) {
		if strings.Contains(rec.Body.String(), id) {
			t.Errorf("a failed read answered with row %s: a partial page", id)
		}
	}
	if h := rec.Header().Get(hdrEventsNextCursor); h != "" {
		t.Errorf("a failed read set %s", hdrEventsNextCursor)
	}

	// The positive control: the same request without the failure is a page of the
	// tenant's own newest 2 rows, with a cursor, and none of the other tenant's.
	store.eventsRowsErr = nil
	rec = get()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d without the failure, want 200", rec.Code)
	}
	var got []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != mine[4] || got[1].ID != mine[3] {
		t.Errorf("page %v, want the tenant's newest two %v", got, mine[3:])
	}
	if rec.Header().Get(hdrEventsNextCursor) == "" {
		t.Errorf("no %s with 3 rows left", hdrEventsNextCursor)
	}
	for _, id := range theirs {
		if strings.Contains(rec.Body.String(), id) {
			t.Errorf("the other tenant's row %s was returned", id)
		}
	}
}
