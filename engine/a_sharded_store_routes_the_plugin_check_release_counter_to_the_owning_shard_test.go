package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// cleat#4857. The plugin_check release counter is an OPTIONAL interface the worker asserts on the store it holds, and ShardedStore is a
// store the worker can be handed. Two properties, at unit level with fake shards:
//
//   - both methods land on the shard that OWNS the run (the routing ReleaseWorkflow uses), with every argument passed through;
//   - a shard whose store cannot count answers ErrPluginCheckCounterUnsupported and does NOT release the run itself: the worker, not the
//     store, decides the fallback, and a second release here would be a release the worker did not ask for.

// pluginCheckShard records the calls the counter makes.
type pluginCheckShard struct {
	WorkflowStore
	calls []string
}

func (s *pluginCheckShard) ReleaseForPluginCheck(_ context.Context, runID, workerID string, generation int64, wake time.Time) error {
	s.calls = append(s.calls, fmt.Sprintf("release|%s|%s|%d|%d", runID, workerID, generation, wake.Unix()))
	return nil
}

func (s *pluginCheckShard) ClearPluginCheckReleases(_ context.Context, runID, workerID string, generation int64) error {
	s.calls = append(s.calls, fmt.Sprintf("clear|%s|%s|%d", runID, workerID, generation))
	return nil
}

// releasingShard is a store that cannot count but can release, and records that it was asked to.
type releasingShard struct {
	WorkflowStore
	releases int
}

func (s *releasingShard) ReleaseWorkflow(context.Context, string, string, int64, time.Time) error {
	s.releases++
	return nil
}

func TestAShardedStoreRoutesThePluginCheckReleaseCounterToTheOwningShard(t *testing.T) {
	ctx := context.Background()
	wake := time.Unix(1_900_000_000, 0)

	t.Run("routed", func(t *testing.T) {
		a, b := &pluginCheckShard{}, &pluginCheckShard{}
		st, err := NewShardedStore([]ShardConfig{{Name: "a"}, {Name: "b"}}, []WorkflowStore{a, b}, []func() error{nil, nil})
		if err != nil {
			t.Fatalf("NewShardedStore: %v", err)
		}
		onA, onB := twoWorkflowsOnDifferentShards(t, st, st.shards)
		var r PluginCheckReleaser = st

		if err := r.ReleaseForPluginCheck(ctx, onA, "w1", 3, wake); err != nil {
			t.Fatalf("ReleaseForPluginCheck(%s): %v", onA, err)
		}
		if err := r.ReleaseForPluginCheck(ctx, onB, "w1", 4, wake); err != nil {
			t.Fatalf("ReleaseForPluginCheck(%s): %v", onB, err)
		}
		if err := r.ClearPluginCheckReleases(ctx, onB, "w2", 5); err != nil {
			t.Fatalf("ClearPluginCheckReleases(%s): %v", onB, err)
		}
		wantA := []string{fmt.Sprintf("release|%s|w1|3|%d", onA, wake.Unix())}
		wantB := []string{fmt.Sprintf("release|%s|w1|4|%d", onB, wake.Unix()), fmt.Sprintf("clear|%s|w2|5", onB)}
		if fmt.Sprint(a.calls) != fmt.Sprint(wantA) {
			t.Errorf("shard a (owns %s) saw %q, want exactly %q", onA, a.calls, wantA)
		}
		if fmt.Sprint(b.calls) != fmt.Sprint(wantB) {
			t.Errorf("shard b (owns %s) saw %q, want exactly %q", onB, b.calls, wantB)
		}
	})

	t.Run("unsupported", func(t *testing.T) {
		a, b := &releasingShard{}, &releasingShard{}
		st, err := NewShardedStore([]ShardConfig{{Name: "a"}, {Name: "b"}}, []WorkflowStore{a, b}, []func() error{nil, nil})
		if err != nil {
			t.Fatalf("NewShardedStore: %v", err)
		}
		if err := st.ReleaseForPluginCheck(ctx, "wf-1", "w1", 1, wake); !errors.Is(err, ErrPluginCheckCounterUnsupported) {
			t.Errorf("ReleaseForPluginCheck on a shard that cannot count = %v, want ErrPluginCheckCounterUnsupported", err)
		}
		if err := st.ClearPluginCheckReleases(ctx, "wf-1", "w1", 1); !errors.Is(err, ErrPluginCheckCounterUnsupported) {
			t.Errorf("ClearPluginCheckReleases on a shard that cannot count = %v, want ErrPluginCheckCounterUnsupported", err)
		}
		if a.releases+b.releases != 0 {
			t.Errorf("the sharded store released the run itself %d time(s); the worker decides the fallback, and a release here is one it did not ask for", a.releases+b.releases)
		}
	})
}
