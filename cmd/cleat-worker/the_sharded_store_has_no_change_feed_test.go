package main

import (
	"context"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// READ: the inner stores implement both interfaces; this isolates the wrapper's capabilities.
type feedStoreThatAlsoSweeps struct {
	*feedStore
	feed *feedSweepProbe
}

func (s *feedStoreThatAlsoSweeps) SweepChangeFeed(ctx context.Context) (engine.ChangeFeedSweep, error) {
	return s.feed.sweep(ctx)
}
func newFeedStoreThatAlsoSweeps() *feedStoreThatAlsoSweeps {
	return &feedStoreThatAlsoSweeps{feedStore: publicFeedStore(), feed: &feedSweepProbe{}}
}
func TestAShardedStoreHasNoChangeFeed(t *testing.T) {
	innerA, innerB := newFeedStoreThatAlsoSweeps(), newFeedStoreThatAlsoSweeps()
	var _ engine.ChangeFeedReader = innerA
	var _ engine.ChangeFeedSweeper = innerA

	sharded, err := engine.NewShardedStore(
		[]engine.ShardConfig{{Name: "s0"}, {Name: "s1"}},
		[]engine.WorkflowStore{innerA, innerB},
		[]func() error{func() error { return nil }, func() error { return nil }})
	if err != nil {
		t.Fatalf("NewShardedStore: %v", err)
	}

	var st engine.WorkflowStore = sharded
	if _, ok := st.(engine.ChangeFeedReader); ok {
		t.Error("a sharded store answers engine.ChangeFeedReader: the route's 501 would become a read of ONE shard's database reported as the tenant's feed")
	}
	if _, ok := st.(engine.ChangeFeedSweeper); ok {
		t.Error("a sharded store answers engine.ChangeFeedSweeper: the retention loop would sweep ONE shard and move no tenant's mark")
	}

	var pg engine.WorkflowStore = &engine.PostgresStore{}
	if _, ok := pg.(engine.ChangeFeedReader); !ok {
		t.Fatal("CONTROL: *engine.PostgresStore is not a reader, so this test can never fail for the reason it names")
	}
	if _, ok := pg.(engine.ChangeFeedSweeper); !ok {
		t.Fatal("CONTROL: *engine.PostgresStore is not a sweeper, so this test can never fail for the reason it names")
	}
}

func TestAShardedStoreCannotSweepTheChangeFeed(t *testing.T) {
	a, b := newSweeperOwn(), newSweeperOwn()
	sharded, err := engine.NewShardedStore(
		[]engine.ShardConfig{{Name: "a"}, {Name: "b"}},
		[]engine.WorkflowStore{a, b},
		[]func() error{func() error { return nil }, func() error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	w := newTestWorkerFromStore(sharded)
	defer w.cancel()
	if w.changeFeedSweepable() {
		t.Fatal("changeFeedSweepable() is true for a sharded store")
	}
	control := newTestWorkerFromStore(a)
	defer control.cancel()
	if !control.changeFeedSweepable() {
		t.Fatal("CONTROL: inner store is not sweepable")
	}
	w.retentionInterval = time.Hour
	w.wg.Add(1)
	done := make(chan struct{})
	go func() { w.retentionLoop(0, 0, 0); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("waiting for retentionLoop(0,0,0) to return on a sharded store")
	}
	// READ: setup.go uses the same sweeper type assertion in the production arm.
	// Exercise it with run retention enabled; this case has no separate mutant.
	w.runRetentionSweepAt(time.Now(), 30, 0, 0)
	if a.feed.count() != 0 || b.feed.count() != 0 {
		t.Fatal("a sharded store swept an inner feed")
	}
}
