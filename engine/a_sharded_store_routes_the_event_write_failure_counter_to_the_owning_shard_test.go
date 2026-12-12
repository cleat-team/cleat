package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// cleat#4167. ShardedStore is a WorkflowStore the worker can be handed, and the event-write failure counter is an OPTIONAL interface the worker
// asserts on the store it holds. Two properties, at unit level with fake shards:
//
//   - the count lands on the shard that OWNS the run (the same routing as FinalizeWorkflowSegment), so it is read back by that shard's claim;
//   - a shard whose store cannot count answers ErrEventWriteCounterUnsupported, which the worker reports as `uncounted` rather than as a failure.

// countingShard records the calls the counter makes and answers a value of its own, so a call routed to the wrong shard is visible by value.
type countingShard struct {
	WorkflowStore
	name  string
	value int64
	calls []string
}

func (s *countingShard) NoteEventWriteFailure(_ context.Context, runID, workerID string, generation int64) (int64, error) {
	s.calls = append(s.calls, fmt.Sprintf("note|%s|%s|%d", runID, workerID, generation))
	return s.value, nil
}

func (s *countingShard) ClearEventWriteFailures(_ context.Context, runID, workerID string, generation int64) error {
	s.calls = append(s.calls, fmt.Sprintf("clear|%s|%s|%d", runID, workerID, generation))
	return nil
}

func TestAShardedStoreRoutesTheEventWriteFailureCounterToTheOwningShard(t *testing.T) {
	ctx := context.Background()

	t.Run("routed", func(t *testing.T) {
		a, b := &countingShard{name: "a", value: 7}, &countingShard{name: "b", value: 11}
		st, err := NewShardedStore([]ShardConfig{{Name: "a"}, {Name: "b"}}, []WorkflowStore{a, b}, []func() error{nil, nil})
		if err != nil {
			t.Fatalf("NewShardedStore: %v", err)
		}
		onA, onB := twoWorkflowsOnDifferentShards(t, st, st.shards)
		var c EventWriteFailureCounter = st

		if n, err := c.NoteEventWriteFailure(ctx, onA, "w1", 3); err != nil || n != 7 {
			t.Fatalf("Note(%s) = (%d, %v), want shard a's (7, nil)", onA, n, err)
		}
		if n, err := c.NoteEventWriteFailure(ctx, onB, "w1", 4); err != nil || n != 11 {
			t.Fatalf("Note(%s) = (%d, %v), want shard b's (11, nil)", onB, n, err)
		}
		if err := c.ClearEventWriteFailures(ctx, onB, "w2", 5); err != nil {
			t.Fatalf("Clear(%s): %v", onB, err)
		}
		wantA := []string{fmt.Sprintf("note|%s|w1|3", onA)}
		wantB := []string{fmt.Sprintf("note|%s|w1|4", onB), fmt.Sprintf("clear|%s|w2|5", onB)}
		if fmt.Sprint(a.calls) != fmt.Sprint(wantA) {
			t.Errorf("shard a (owns %s) saw %q, want exactly %q", onA, a.calls, wantA)
		}
		if fmt.Sprint(b.calls) != fmt.Sprint(wantB) {
			t.Errorf("shard b (owns %s) saw %q, want exactly %q", onB, b.calls, wantB)
		}
	})

	t.Run("unsupported", func(t *testing.T) {
		a, b := &plainShard{}, &plainShard{}
		st, err := NewShardedStore([]ShardConfig{{Name: "a"}, {Name: "b"}}, []WorkflowStore{a, b}, []func() error{nil, nil})
		if err != nil {
			t.Fatalf("NewShardedStore: %v", err)
		}
		n, err := st.NoteEventWriteFailure(ctx, "wf-1", "w1", 1)
		if !errors.Is(err, ErrEventWriteCounterUnsupported) || n != 0 {
			t.Errorf("Note on a shard that cannot count = (%d, %v), want (0, ErrEventWriteCounterUnsupported)", n, err)
		}
		if err := st.ClearEventWriteFailures(ctx, "wf-1", "w1", 1); !errors.Is(err, ErrEventWriteCounterUnsupported) {
			t.Errorf("Clear on a shard that cannot count = %v, want ErrEventWriteCounterUnsupported", err)
		}
	})
}
