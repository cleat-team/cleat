package tenantquota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
)

const testCeiling int64 = 1000

// fakeClock is a movable clock for the measurement cache.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// newHistoryPlugin is a Plugin with the history ceiling on at the given default,
// 60 s TTL and 30 s timeout, and a clock the test moves.
func newHistoryPlugin(db *fakeDB, ceiling int64) (*Plugin, *fakeClock) {
	p := newPlugin(db)
	clk := &fakeClock{t: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}
	p.history.ceiling = ceiling
	p.history.ttl = 60 * time.Second
	p.history.timeout = 30 * time.Second
	p.history.nowFn = clk.now
	p.history.init()
	p.history.on = true
	return p, clk
}

type startResult struct {
	rec     *httptest.ResponseRecorder
	handled bool
}

// start drives one start request for tid through the middleware.
func start(ctx context.Context, p *Plugin, tid uuid.UUID) startResult {
	var res startResult
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		res.handled = true
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodPost, "/api/workflows/my-wf/start", nil)
	req = req.WithContext(auth.WithTenantID(ctx, tid))
	res.rec = httptest.NewRecorder()
	p.Middleware(next).ServeHTTP(res.rec, req)
	return res
}

func body(t *testing.T, r startResult) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("response body is not JSON: %v: %q", err, r.rec.Body.String())
	}
	return m
}

func TestHistoryUnderTheCeilingServesTheStart(t *testing.T) {
	db := &fakeDB{histBytes: testCeiling - 1}
	p, _ := newHistoryPlugin(db, testCeiling)
	r := start(context.Background(), p, uuid.New())
	if r.rec.Code != http.StatusOK || !r.handled {
		t.Fatalf("a start under the ceiling got %d handled=%t, want 200 and served", r.rec.Code, r.handled)
	}
}

func TestHistoryAtTheCeilingRefusesTheStart(t *testing.T) {
	db := &fakeDB{histBytes: testCeiling, quotaRow: &quota{limitCount: 100, windowSeconds: 3600}}
	p, _ := newHistoryPlugin(db, testCeiling)
	r := start(context.Background(), p, uuid.New())
	if r.rec.Code != http.StatusTooManyRequests || r.handled {
		t.Fatalf("a start at the ceiling got %d handled=%t, want 429 and not served", r.rec.Code, r.handled)
	}
	b := body(t, r)
	if b["resource"] != ResourceHistoryBytes || b["limit"] != float64(testCeiling) || b["used"] != float64(testCeiling) {
		t.Errorf("body = %v, want resource, limit and used named", b)
	}
	for h := range r.rec.Header() {
		if len(h) > 8 && h[:8] == "X-Quota-" {
			t.Errorf("header %s set: those carry start counts, not bytes", h)
		}
	}
	if db.execs != 0 {
		t.Errorf("a refused start incremented the start counter %d time(s)", db.execs)
	}
}

func TestAHistoryRowOverridesTheDefaultCeiling(t *testing.T) {
	db := &fakeDB{histBytes: 100, histRow: &quota{limitCount: 100, windowSeconds: 1, enforce: true}}
	p, _ := newHistoryPlugin(db, testCeiling)
	if r := start(context.Background(), p, uuid.New()); r.rec.Code != http.StatusTooManyRequests {
		t.Errorf("used 100 against a row of 100 got %d, want 429", r.rec.Code)
	}

	db = &fakeDB{histBytes: testCeiling, histRow: &quota{limitCount: 1_000_000_000_000, windowSeconds: 1, enforce: true}}
	p, _ = newHistoryPlugin(db, testCeiling)
	if r := start(context.Background(), p, uuid.New()); r.rec.Code != http.StatusOK {
		t.Errorf("used = the default against a row of 1e12 got %d, want 200", r.rec.Code)
	}
}

func TestAnUnenforcedHistoryRowIsExempt(t *testing.T) {
	db := &fakeDB{histBytes: 5000, histErr: errors.New("would fail"),
		histRow: &quota{limitCount: 100, windowSeconds: 1, enforce: false}}
	p, _ := newHistoryPlugin(db, testCeiling)
	r := start(context.Background(), p, uuid.New())
	if r.rec.Code != http.StatusOK || !r.handled {
		t.Fatalf("an enforce=false row got %d, want 200 (exempt)", r.rec.Code)
	}
	if q := db.queries(); q != 0 {
		t.Errorf("an exempt tenant was measured %d time(s), want 0", q)
	}
}

func TestAnUnmeasurableHistoryRefusesTheStart(t *testing.T) {
	db := &fakeDB{histErr: errors.New("connection refused")}
	p, _ := newHistoryPlugin(db, testCeiling)
	r := start(context.Background(), p, uuid.New())
	if r.rec.Code != http.StatusServiceUnavailable || r.handled {
		t.Fatalf("an unmeasurable tenant got %d handled=%t, want 503 and not served", r.rec.Code, r.handled)
	}
	if body(t, r)["resource"] != ResourceHistoryBytes {
		t.Errorf("the 503 body does not name %s: %s", ResourceHistoryBytes, r.rec.Body.String())
	}
	if !strings.Contains(r.rec.Body.String(), keyHistoryMeasureTimeout) {
		t.Errorf("the 503 body does not name %s: %s", keyHistoryMeasureTimeout, r.rec.Body.String())
	}
}

func TestAnUnreadableHistoryRowRefusesTheStart(t *testing.T) {
	// A default ceiling is in effect: an unreadable row refuses.
	db := &fakeDB{histRowErr: errors.New("table unreadable"), histBytes: 1}
	p, _ := newHistoryPlugin(db, testCeiling)
	if r := start(context.Background(), p, uuid.New()); r.rec.Code != http.StatusServiceUnavailable || r.handled {
		t.Errorf("an unreadable history row got %d handled=%t, want 503", r.rec.Code, r.handled)
	}

	// The start-rate quota still fails open when ITS row is unreadable.
	db = &fakeDB{quotaErr: errors.New("table unreadable"), histBytes: 1}
	p, _ = newHistoryPlugin(db, testCeiling)
	if r := start(context.Background(), p, uuid.New()); r.rec.Code != http.StatusOK || !r.handled {
		t.Errorf("an unreadable workflow_starts row got %d, want 200 (still fails open)", r.rec.Code)
	}

	// No default ceiling in effect: BOTH rows unreadable -> the start is allowed,
	// as the start-rate quota alone allows it (the plugin database being down must
	// not refuse starts the operator never put a history ceiling on).
	db = &fakeDB{quotaErr: errors.New("down"), histRowErr: errors.New("down")}
	p, _ = newHistoryPlugin(db, 0)
	if r := start(context.Background(), p, uuid.New()); r.rec.Code != http.StatusOK || !r.handled {
		t.Errorf("both rows unreadable with no default ceiling got %d, want 200", r.rec.Code)
	}
}

func TestAZeroCeilingStillEnforcesARow(t *testing.T) {
	db := &fakeDB{histBytes: 10_000_000}
	p, _ := newHistoryPlugin(db, 0)
	if r := start(context.Background(), p, uuid.New()); r.rec.Code != http.StatusOK || db.queries() != 0 {
		t.Errorf("key 0 and no row: got %d with %d measurement(s), want 200 and 0", r.rec.Code, db.queries())
	}

	db = &fakeDB{histBytes: 100, histRow: &quota{limitCount: 100, windowSeconds: 1, enforce: true}}
	p, _ = newHistoryPlugin(db, 0)
	if r := start(context.Background(), p, uuid.New()); r.rec.Code != http.StatusTooManyRequests {
		t.Errorf("key 0 with an enforced row of 100, used 100: got %d, want 429", r.rec.Code)
	}
}

func TestTheHistoryMeasurementIsCachedForItsTTL(t *testing.T) {
	db := &fakeDB{histBytes: 1}
	p, clk := newHistoryPlugin(db, testCeiling)
	tid := uuid.New()
	ctx := context.Background()

	start(ctx, p, tid)
	clk.advance(30 * time.Second)
	start(ctx, p, tid)
	if q := db.queries(); q != 1 {
		t.Fatalf("2 starts inside the TTL issued %d queries, want 1", q)
	}

	// Past the TTL, within maxStale: the old sample serves and ONE refresh runs.
	clk.advance(60 * time.Second)
	db.mu.Lock()
	db.histBytes = 2
	db.mu.Unlock()
	if r := start(ctx, p, tid); r.rec.Code != http.StatusOK {
		t.Fatalf("a stale-but-usable sample got %d, want 200", r.rec.Code)
	}
	waitFor(t, "the background refresh", func() bool { return db.queries() == 2 })

	// Past maxStale with the query failing: 503, and a failure starts the backoff.
	clk.advance(10 * time.Minute)
	db.mu.Lock()
	db.histErr = errors.New("down")
	db.mu.Unlock()
	if r := start(ctx, p, tid); r.rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("past maxStale with a failing query got %d, want 503", r.rec.Code)
	}
	q := db.queries()
	clk.advance(10 * time.Second) // inside the 60 s backoff
	if r := start(ctx, p, tid); r.rec.Code != http.StatusServiceUnavailable || db.queries() != q {
		t.Errorf("inside the backoff got %d with %d new query(ies), want 503 and none", r.rec.Code, db.queries()-q)
	}
	// After the backoff the tenant is tried again.
	clk.advance(2 * time.Minute)
	db.mu.Lock()
	db.histErr = nil
	db.mu.Unlock()
	if r := start(ctx, p, tid); r.rec.Code != http.StatusOK || db.queries() != q+1 {
		t.Errorf("after the backoff got %d with %d new query(ies), want 200 and 1", r.rec.Code, db.queries()-q)
	}
}

func TestConcurrentHistoryMissesIssueOneQuery(t *testing.T) {
	gate := make(chan struct{})
	db := &fakeDB{histBytes: 1, histGate: gate}
	p, _ := newHistoryPlugin(db, testCeiling)
	tid := uuid.New()
	const n = 20
	codes := make(chan int, n)
	for i := 0; i < n; i++ {
		go func() { codes <- start(context.Background(), p, tid).rec.Code }()
	}
	waitFor(t, "the one query to start", func() bool { return db.queries() >= 1 })
	time.Sleep(50 * time.Millisecond) // let the other 19 reach the singleflight
	close(gate)
	for i := 0; i < n; i++ {
		if c := <-codes; c != http.StatusOK {
			t.Fatalf("a coalesced start got %d, want 200", c)
		}
	}
	if q := db.queries(); q != 1 {
		t.Errorf("%d cold starts issued %d queries, want 1", n, q)
	}
}

func TestAStartThatGivesUpDoesNotCancelTheMeasurement(t *testing.T) {
	gate := make(chan struct{})
	db := &fakeDB{histBytes: 1, histGate: gate}
	p, _ := newHistoryPlugin(db, testCeiling)
	tid := uuid.New()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan startResult, 1)
	go func() { done <- start(ctx, p, tid) }()
	waitFor(t, "the query to start", func() bool { return db.queries() == 1 })
	cancel()
	if r := <-done; r.rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a start whose client gave up got %d, want 503", r.rec.Code)
	}
	close(gate)
	// The shared query was not cancelled with the request: it finishes and fills
	// the cache, so the next start issues no query of its own.
	waitFor(t, "the sample to be cached", func() bool {
		p.history.mu.Lock()
		defer p.history.mu.Unlock()
		e := p.history.entries[tid]
		return e != nil && e.has
	})
	if r := start(context.Background(), p, tid); r.rec.Code != http.StatusOK || db.queries() != 1 {
		t.Errorf("the next start got %d with %d total queries, want 200 and 1", r.rec.Code, db.queries())
	}
}

func TestColdHistoryMeasurementsAreCappedPerProcess(t *testing.T) {
	gate := make(chan struct{})
	db := &fakeDB{histBytes: 1, histGate: gate}
	p, _ := newHistoryPlugin(db, testCeiling)
	const n = 10
	codes := make(chan int, n)
	for i := 0; i < n; i++ {
		go func() { codes <- start(context.Background(), p, uuid.New()).rec.Code }()
	}
	waitFor(t, "the slots to fill", func() bool { return db.queries() >= historyMeasureSlots })
	time.Sleep(100 * time.Millisecond)
	db.mu.Lock()
	peak := db.maxInFlight
	db.mu.Unlock()
	if peak > historyMeasureSlots {
		t.Errorf("%d measurements ran at once, want at most %d", peak, historyMeasureSlots)
	}
	close(gate)
	for i := 0; i < n; i++ {
		if c := <-codes; c != http.StatusOK {
			t.Fatalf("a queued cold start got %d, want 200", c)
		}
	}
	if q := db.queries(); q != n {
		t.Errorf("%d tenants issued %d queries, want %d", n, q, n)
	}
}

func TestAMeasurementThatNeverGotASlotDoesNotStartTheBackoff(t *testing.T) {
	db := &fakeDB{histBytes: 1}
	p, _ := newHistoryPlugin(db, testCeiling)
	p.history.timeout = 50 * time.Millisecond
	for i := 0; i < historyMeasureSlots; i++ {
		p.history.slots <- struct{}{} // both slots held by someone else for the whole test
	}
	tid := uuid.New()
	if r := start(context.Background(), p, tid); r.rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a start that never got a slot got %d, want 503", r.rec.Code)
	}
	if q := db.queries(); q != 0 {
		t.Fatalf("%d query(ies) ran with no slot free", q)
	}
	p.history.mu.Lock()
	failed := p.history.entry(tid).failed
	p.history.mu.Unlock()
	if failed {
		t.Error("giving up on a slot issued no query, but the tenant is in backoff")
	}
}

func TestMaxStaleIsCapped(t *testing.T) {
	h := historyState{ttl: 60 * time.Second}
	if got := h.maxStale(); got != 300*time.Second {
		t.Errorf("maxStale at TTL 60s = %v, want 5x", got)
	}
	h.ttl = 86400 * time.Second
	if got := h.maxStale(); got != h.ttl {
		t.Errorf("maxStale at TTL 86400s = %v, want it capped at the TTL, not 5 days", got)
	}
	h.ttl = 0
	if got := h.maxStale(); got != 0 {
		t.Errorf("maxStale at TTL 0 = %v, want 0", got)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ---- Init ----

func initWith(t *testing.T, db *fakeDB, cfg string) (*Plugin, error) {
	t.Helper()
	p := &Plugin{}
	env := &plugin.Environment{DB: db, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if cfg != "" {
		env.Config = []byte(cfg)
	}
	return p, p.Init(context.Background(), env)
}

// TestSQLServerDefaultsComeFromItsOwnScanTime pins the per-dialect defaults: the
// timeout must exceed the time to scan a tenant at the ceiling on SQL Server
// (127.9 s measured, emulated), not take PostgreSQL's and MySQL's 29.6 s.
func TestSQLServerDefaultsComeFromItsOwnScanTime(t *testing.T) {
	for _, c := range []struct {
		d       plugin.Dialect
		ttl, to time.Duration
	}{
		{plugin.DialectPostgres, 592 * time.Second, 89 * time.Second},
		{plugin.DialectMySQL, 592 * time.Second, 89 * time.Second},
		{plugin.DialectMSSQL, 600 * time.Second, 384 * time.Second},
	} {
		p := &Plugin{}
		env := &plugin.Environment{DB: &fakeDB{}, Dialect: c.d, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
		if err := p.Init(context.Background(), env); err != nil {
			t.Fatalf("%v: Init: %v", c.d, err)
		}
		if p.history.ttl != c.ttl || p.history.timeout != c.to {
			t.Errorf("%v: ttl %v timeout %v, want %v and %v", c.d, p.history.ttl, p.history.timeout, c.ttl, c.to)
		}
	}
	const sqlServerCeilingScan = 128 * time.Second // 127.9 s, rounded up
	if defaultHistoryMeasureTimeoutSecondsMSSQL < int64(sqlServerCeilingScan/time.Second) {
		t.Errorf("the SQL Server timeout %d s is below its ceiling-sized scan %v", defaultHistoryMeasureTimeoutSecondsMSSQL, sqlServerCeilingScan)
	}
}

func TestTenantQuotaInitReadsTheHistoryKeys(t *testing.T) {
	p, err := initWith(t, &fakeDB{}, "")
	if err != nil {
		t.Fatal(err)
	}
	h := &p.history
	if !h.on || h.ceiling != 10<<30 || h.ttl != 592*time.Second || h.timeout != 89*time.Second || h.explicit {
		t.Errorf("defaults = on:%t ceiling:%d ttl:%v timeout:%v explicit:%t", h.on, h.ceiling, h.ttl, h.timeout, h.explicit)
	}
	// nil clock must not panic.
	if h.now().IsZero() {
		t.Error("now() with no injected clock returned the zero time")
	}

	db := &fakeDB{}
	p, err = initWith(t, db, `{"tenant_history_bytes_ceiling":5,"tenant_history_bytes_cache_seconds":7,"tenant_history_bytes_measure_timeout_seconds":9}`)
	if err != nil {
		t.Fatal(err)
	}
	h = &p.history
	if h.ceiling != 5 || !h.explicit || h.ttl != 7*time.Second || h.timeout != 9*time.Second {
		t.Errorf("explicit = ceiling:%d explicit:%t ttl:%v timeout:%v", h.ceiling, h.explicit, h.ttl, h.timeout)
	}

	// Key 0: no default ceiling, and no probe of event_history.
	db = &fakeDB{probeErr: errors.New("must not be called")}
	p, err = initWith(t, db, `{"tenant_history_bytes_ceiling":0}`)
	if err != nil || p.history.ceiling != 0 {
		t.Errorf("ceiling key 0: err=%v ceiling=%d, want nil and 0 with no probe", err, p.history.ceiling)
	}
}

func TestTenantQuotaInitRefusesABadHistoryConfig(t *testing.T) {
	for _, cfg := range []string{
		`{"tenant_history_bytes_ceiling":-1}`,
		`{"tenant_history_bytes_ceiling":"big"}`,
		`{"tenant_history_bytes_cache_seconds":-1}`,
		`{"tenant_history_bytes_cache_seconds":86401}`,
		`{"tenant_history_bytes_measure_timeout_seconds":0}`,
		`{"tenant_history_bytes_measure_timeout_seconds":86401}`,
		`{"tenant_history_bytes_measure_timeout_seconds":"x"}`,
		`not json`,
	} {
		_, err := initWith(t, &fakeDB{}, cfg)
		if !errors.Is(err, plugin.ErrFatalMisconfiguration) {
			t.Errorf("Init(%s) = %v, want plugin.ErrFatalMisconfiguration", cfg, err)
		}
	}
	// TTL 0 is valid: measure on every start.
	if _, err := initWith(t, &fakeDB{}, `{"tenant_history_bytes_cache_seconds":0}`); err != nil {
		t.Errorf("TTL 0 refused: %v", err)
	}
}

// pgMissing and the like carry the error codes the probe classifies by.
type pgErr struct{ code string }

func (e pgErr) Error() string    { return "relation \"event_history\" does not exist" }
func (e pgErr) SQLState() string { return e.code }

type msErr struct{ n int32 }

func (e msErr) Error() string         { return "Invalid object name 'event_history'" }
func (e msErr) SQLErrorNumber() int32 { return e.n }

func TestTenantQuotaInitClassifiesTheProbe(t *testing.T) {
	for _, missing := range []error{pgErr{"42P01"}, msErr{208}, fmt.Errorf("wrapped: %w", pgErr{"42P01"})} {
		// The key set explicitly: fatal, and it names the key.
		_, err := initWith(t, &fakeDB{probeErr: missing}, `{"tenant_history_bytes_ceiling":100}`)
		if !errors.Is(err, plugin.ErrFatalMisconfiguration) {
			t.Errorf("missing table + explicit key: err=%v, want fatal", err)
		} else if !contains(err.Error(), keyHistoryCeiling) {
			t.Errorf("the fatal error does not name %s: %v", keyHistoryCeiling, err)
		}
		// The default: the default ceiling goes off, Init succeeds.
		p, err := initWith(t, &fakeDB{probeErr: missing}, "")
		if err != nil || p.history.ceiling != 0 || !p.history.on {
			t.Errorf("missing table + default: err=%v ceiling=%d on=%t, want nil, 0, on", err, p.history.ceiling, p.history.on)
		}
	}
	// Another error: stays on, default ceiling kept, no error.
	p, err := initWith(t, &fakeDB{probeErr: errors.New("connection reset")}, "")
	if err != nil || p.history.ceiling != 10<<30 {
		t.Errorf("other probe error: err=%v ceiling=%d, want nil and the default kept", err, p.history.ceiling)
	}
	// Wrong SQLState is not a missing relation.
	p, err = initWith(t, &fakeDB{probeErr: pgErr{"28P01"}}, `{"tenant_history_bytes_ceiling":100}`)
	if err != nil || p.history.ceiling != 100 {
		t.Errorf("auth failure on the probe: err=%v, want nil and the ceiling kept", err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
