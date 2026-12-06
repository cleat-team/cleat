package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4553, slice 3a. The worker's retention loop sweeps the change feed, for its own tenant and for the others it serves, whatever the three run-retention flags are and only while
// the feed is on. These are the routing half, against recording doubles and with no database: which store is asked, in how many passes, and what a failure of the feed's arm stops.

// feedSweepProbe makes a store a ChangeFeedSweeper, counts its calls and can make the sweep fail or report the feed off.
type feedSweepProbe struct {
	mu    sync.Mutex
	calls int
	off   bool
	err   error
}

func (p *feedSweepProbe) sweep(context.Context) (engine.ChangeFeedSweep, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.err != nil {
		return engine.ChangeFeedSweep{}, p.err
	}
	return engine.ChangeFeedSweep{Enabled: !p.off}, nil
}

func (p *feedSweepProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

type sweeperTenant struct {
	*retentionProbe
	feed *feedSweepProbe
}

func (s *sweeperTenant) SweepChangeFeed(ctx context.Context) (engine.ChangeFeedSweep, error) {
	return s.feed.sweep(ctx)
}

type sweeperOwn struct {
	*ownRetention
	feed *feedSweepProbe
}

func (s *sweeperOwn) SweepChangeFeed(ctx context.Context) (engine.ChangeFeedSweep, error) {
	return s.feed.sweep(ctx)
}

func newSweeperOwn(failing ...string) *sweeperOwn {
	return &sweeperOwn{ownRetention: &ownRetention{retentionProbe: newRetentionProbe(failing...), tenants: []string{tenantSelf, tenantOther, "tenant-c"}}, feed: &feedSweepProbe{}}
}

func newSweeperTenant() *sweeperTenant {
	return &sweeperTenant{retentionProbe: newRetentionProbe(), feed: &feedSweepProbe{}}
}

func TestTheRetentionLoopSweepsTheChangeFeedWhateverTheRunRetentionFlags(t *testing.T) {
	t.Run("a loop with all three flags at 0 still runs and sweeps once at startup", func(t *testing.T) {
		own := newSweeperOwn()
		w := newTestWorkerFromStore(own)
		w.retentionInterval = time.Hour
		done := make(chan struct{})
		w.wg.Add(1)
		go func() { w.retentionLoop(0, 0, 0); close(done) }()
		deadline := time.After(5 * time.Second)
		for own.feed.count() < 1 {
			select {
			case <-done:
				t.Fatal("retentionLoop(0,0,0) returned at once: the feed is never swept on a worker whose run-retention flags are all 0")
			case <-deadline:
				t.Fatal("the loop did not sweep the feed at startup within 5 s (waiting for the own store's SweepChangeFeed)")
			case <-time.After(10 * time.Millisecond):
			}
		}
		w.cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the loop did not stop after cancel (waiting for retentionLoop to return)")
		}
		if got := own.feed.count(); got != 1 {
			t.Errorf("the own feed was swept %d times at startup, want 1", got)
		}
	})

	t.Run("an arm failing on the own store does not stop the own feed sweep", func(t *testing.T) {
		own := newSweeperOwn("events")
		w := newRetentionWorker(own.ownRetention, &perTenantFactory{})
		w.store = own
		defer w.cancel()
		w.runRetentionSweepAt(time.Now(), 30, 0, 0)
		if got := own.feed.count(); got != 1 {
			t.Errorf("the own feed was swept %d times after the events arm failed, want 1 (the arms are independent)", got)
		}
	})

	t.Run("one pass over the other tenants serves the run arms and the feed", func(t *testing.T) {
		own := newSweeperOwn()
		a, c := newSweeperTenant(), newSweeperTenant()
		f := &perTenantFactory{stores: map[string]engine.WorkflowStore{tenantOther: a, "tenant-c": c}}
		w := newRetentionWorker(own.ownRetention, f)
		w.store = own
		defer w.cancel()
		w.runRetentionSweepAt(time.Now(), 30, 7, 14)
		for name, p := range map[string]*sweeperTenant{tenantOther: a, "tenant-c": c} {
			if got := p.feed.count(); got != 1 {
				t.Errorf("tenant %s: the feed was swept %d times, want 1", name, got)
			}
			if got := len(p.asked("events")); got != 1 {
				t.Errorf("tenant %s: the events arm ran %d times, want 1", name, got)
			}
		}
		f.mu.Lock()
		opened, closed := len(f.opened), f.closed
		f.mu.Unlock()
		if opened != 2 || closed != 2 {
			t.Errorf("the factory opened %d and released %d tenant stores, want 2 and 2: the feed must ride the run arms' pass, not make a second one", opened, closed)
		}
	})

	t.Run("a failing own feed sweep stops no other tenant's run retention", func(t *testing.T) {
		own := newSweeperOwn()
		own.feed.err = errors.New("the feed's sweep failed")
		a := newSweeperTenant()
		f := &perTenantFactory{stores: map[string]engine.WorkflowStore{tenantOther: a, "tenant-c": newSweeperTenant()}}
		w := newRetentionWorker(own.ownRetention, f)
		w.store = own
		defer w.cancel()
		w.runRetentionSweepAt(time.Now(), 30, 0, 0)
		if got := len(a.asked("events")); got != 1 {
			t.Errorf("another tenant's events arm ran %d times, want 1: a feed fault stopped run retention", got)
		}
		if got := a.feed.count(); got != 0 {
			t.Errorf("another tenant's feed was swept %d times after the own feed sweep failed, want 0", got)
		}
	})

	t.Run("with the feed off and every flag at 0 tenants are visited but feeds are not swept", func(t *testing.T) {
		own := newSweeperOwn()
		own.feed.off = true
		a := newSweeperTenant()
		f := &perTenantFactory{stores: map[string]engine.WorkflowStore{tenantOther: a}}
		w := newRetentionWorker(own.ownRetention, f)
		w.store = own
		defer w.cancel()
		w.runRetentionSweepAt(time.Now(), 0, 0, 0)
		f.mu.Lock()
		opened := len(f.opened)
		f.mu.Unlock()
		if opened != 2 || a.feed.count() != 0 {
			t.Errorf("opened %d tenant stores and swept %d feeds with the feed off and no flag set, want 2 and 0", opened, a.feed.count())
		}
	})
}
