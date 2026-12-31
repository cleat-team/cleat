package tenantquota

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/plugin"
)

// panicDB makes the history measurement panic while armed. Everything else is
// the embedded fakeDB.
type panicDB struct {
	*fakeDB
	armed atomic.Bool
	hits  atomic.Int64
	gate  chan struct{} // when set, an armed measurement waits for it before panicking
}

func (d *panicDB) QueryRow(ctx context.Context, query string, args ...any) plugin.RowScanner {
	if d.armed.Load() && strings.Contains(query, "FROM event_history") && !strings.Contains(query, "WHERE 1 = 0") {
		d.hits.Add(1)
		if d.gate != nil {
			<-d.gate
		}
		panic("measurement exploded")
	}
	return d.fakeDB.QueryRow(ctx, query, args...)
}

// A start waits for a measurement for historyRequestWait at most, not for the
// measurement's own timeout, so its reply is written before the server's write
// timeout (cmd/cleat-worker --http-write-timeout, 60 s by default) drops it. The
// scan is not cut short and the retry finds its result.
func TestAStartStopsWaitingBeforeTheMeasurementTimeout(t *testing.T) {
	gate := make(chan struct{})
	db := &fakeDB{histBytes: 1, histGate: gate}
	p, _ := newHistoryPlugin(db, testCeiling)
	p.history.wait = 50 * time.Millisecond // the measurement timeout stays 30 s
	tid := uuid.New()

	began := time.Now()
	r := start(context.Background(), p, tid)
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("the start waited %v, want about the request wait", took)
	}
	if r.rec.Code != http.StatusServiceUnavailable || r.handled {
		t.Fatalf("a start that stopped waiting got %d (handled=%v), want 503 and not handled", r.rec.Code, r.handled)
	}
	if got := r.rec.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want %q", got, "1")
	}
	if m, _ := body(t, r)["error"].(string); !strings.Contains(m, "still being measured") {
		t.Errorf("503 body %q does not say the measurement is still running", m)
	}
	p.history.mu.Lock()
	failed := p.history.entry(tid).failed
	p.history.mu.Unlock()
	if failed {
		t.Error("the request giving up is not a failed measurement, but the tenant is in backoff")
	}

	close(gate)
	waitFor(t, "the detached scan to cache its sample", func() bool {
		p.history.mu.Lock()
		defer p.history.mu.Unlock()
		e := p.history.entries[tid]
		return e != nil && e.has
	})
	if r := start(context.Background(), p, tid); r.rec.Code != http.StatusOK || db.queries() != 1 {
		t.Errorf("the retry got %d with %d total queries, want 200 and 1", r.rec.Code, db.queries())
	}
}

// singleflight re-raises a panic on a goroutine nothing can recover when a
// DoChan waiter is attached, and the foreground path always has one: a panic
// here must come back as a failed measurement, not end the process.
func TestAPanickingForegroundMeasurementIsAFailedMeasurement(t *testing.T) {
	db := &panicDB{fakeDB: &fakeDB{histBytes: 1}}
	db.armed.Store(true)
	p, _ := newHistoryPlugin(db.fakeDB, testCeiling)
	p.db = db
	tid := uuid.New()

	if r := start(context.Background(), p, tid); r.rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a start whose measurement panicked got %d, want 503", r.rec.Code)
	}
	p.history.mu.Lock()
	failed := p.history.entry(tid).failed
	p.history.mu.Unlock()
	if !failed {
		t.Error("a panicking measurement left the tenant out of backoff")
	}
	if r := start(context.Background(), p, tid); r.rec.Code != http.StatusServiceUnavailable || db.hits.Load() != 1 {
		t.Errorf("the second start got %d after %d measurement attempts, want 503 from backoff and 1 attempt",
			r.rec.Code, db.hits.Load())
	}
}

// The background refresh with a request joined to its flight, which is the case
// a recover around the refresh goroutine alone cannot cover.
func TestAPanickingBackgroundRefreshWithAJoinedRequestSurvives(t *testing.T) {
	db := &panicDB{fakeDB: &fakeDB{histBytes: 1}, gate: make(chan struct{})}
	p, clk := newHistoryPlugin(db.fakeDB, testCeiling)
	p.db = db
	tid := uuid.New()
	if r := start(context.Background(), p, tid); r.rec.Code != http.StatusOK {
		t.Fatalf("the first start got %d, want 200", r.rec.Code)
	}

	clk.advance(2 * time.Minute) // past the 60 s TTL, inside the stale window
	db.armed.Store(true)
	if _, err := p.sampleHistory(context.Background(), tid); err != nil {
		t.Fatalf("a stale read returned %v, want the stale sample", err)
	}
	waitFor(t, "the background refresh to reach the database", func() bool { return db.hits.Load() == 1 })

	clk.advance(time.Hour) // now past the stale window: the next read must wait, so it joins the flight
	joined := make(chan error, 1)
	go func() { _, err := p.sampleHistory(context.Background(), tid); joined <- err }()
	time.Sleep(100 * time.Millisecond) // let it reach the singleflight
	close(db.gate)                     // the refresh now panics with a waiter attached

	select {
	case err := <-joined:
		if err == nil {
			t.Error("the joined request got a value from a panicked measurement")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the joined request never got an answer")
	}
	waitFor(t, "the refresh to clear its flag", func() bool {
		p.history.mu.Lock()
		defer p.history.mu.Unlock()
		e := p.history.entry(tid)
		return !e.refreshing && e.failed
	})
	if q := db.hits.Load(); q != 1 {
		t.Errorf("%d measurement attempts, want the one shared flight", q)
	}
}
