package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// cleat#4611. ShardedStore is on release/v0.6.1 too, and an engine that is handed one must take the ONE-TRANSACTION path (UpdateOutcomeStore) rather than the separate writes, which can
// leave a request row and its promise disagreeing. Two properties, tested at unit level with two fake shards:
//
//   - ShardedStore satisfies UpdateOutcomeStore, so settleUpdate's type assertion takes the combined path (dropping the method, or its receiver, makes the assertion fail);
//   - SettleUpdateOutcome reaches the shard that OWNS the workflow (the same routing as CompleteUpdateRequest: getShard by workflow id), not another one.
//
// A shard whose store cannot settle in one transaction answers errNoCombinedOutcome, which settleUpdate treats as "use the separate writes".

// settlingShard is a WorkflowStore (the embedded interface is nil: only the method under test may be called) that records SettleUpdateOutcome calls.
type settlingShard struct {
	WorkflowStore
	name  string
	calls []string
	err   error
}

func (s *settlingShard) SettleUpdateOutcome(_ context.Context, workflowID, requestID, promiseID, result, errMsg string) error {
	s.calls = append(s.calls, fmt.Sprintf("%s|%s|%s|%s|%s", workflowID, requestID, promiseID, result, errMsg))
	return s.err
}

// plainShard is a shard whose store has no combined settle.
type plainShard struct{ WorkflowStore }

// twoWorkflowsOnDifferentShards finds ids that getShard routes to shard 0 and shard 1.
func twoWorkflowsOnDifferentShards(t *testing.T, st *ShardedStore, shards []*Shard) (on0, on1 string) {
	t.Helper()
	for i := 0; i < 1000 && (on0 == "" || on1 == ""); i++ {
		id := fmt.Sprintf("wf-%d", i)
		switch st.getShard(id) {
		case shards[0]:
			if on0 == "" {
				on0 = id
			}
		case shards[1]:
			if on1 == "" {
				on1 = id
			}
		}
	}
	if on0 == "" || on1 == "" {
		t.Fatalf("PRECONDITION FAILED: no pair of workflow ids that hash to different shards (%q, %q)", on0, on1)
	}
	return on0, on1
}

func TestAShardedStoreSettlesAnUpdateOutcomeOnTheShardThatOwnsTheWorkflow(t *testing.T) {
	s0, s1 := &settlingShard{name: "s0"}, &settlingShard{name: "s1"}
	st, err := NewShardedStore([]ShardConfig{{Name: "s0"}, {Name: "s1"}}, []WorkflowStore{s0, s1}, []func() error{nil, nil})
	if err != nil {
		t.Fatalf("NewShardedStore: %v", err)
	}
	// What settleUpdate asserts on the store the engine holds: a sharded engine must take the combined path.
	var engineStore UpdateStore = st
	o, ok := engineStore.(UpdateOutcomeStore)
	if !ok {
		t.Fatalf("*ShardedStore does not satisfy UpdateOutcomeStore: a sharded engine would take the separate, non-atomic writes")
	}
	on0, on1 := twoWorkflowsOnDifferentShards(t, st, st.shards)

	ctx := context.Background()
	if err := o.SettleUpdateOutcome(ctx, on0, "req-a", "prom-a", `{"ok":true}`, ""); err != nil {
		t.Fatalf("SettleUpdateOutcome(%s): %v", on0, err)
	}
	if err := o.SettleUpdateOutcome(ctx, on1, "req-b", "prom-b", "", "refused"); err != nil {
		t.Fatalf("SettleUpdateOutcome(%s): %v", on1, err)
	}
	want0 := fmt.Sprintf("%s|req-a|prom-a|{\"ok\":true}|", on0)
	want1 := fmt.Sprintf("%s|req-b|prom-b||refused", on1)
	if len(s0.calls) != 1 || s0.calls[0] != want0 {
		t.Errorf("shard 0 (owns %s) saw %q; want exactly %q", on0, s0.calls, want0)
	}
	if len(s1.calls) != 1 || s1.calls[0] != want1 {
		t.Errorf("shard 1 (owns %s) saw %q; want exactly %q", on1, s1.calls, want1)
	}
}

func TestAShardWithoutACombinedSettleSaysSoInsteadOfSettlingNothing(t *testing.T) {
	st, err := NewShardedStore([]ShardConfig{{Name: "s0"}}, []WorkflowStore{&plainShard{}}, []func() error{nil})
	if err != nil {
		t.Fatalf("NewShardedStore: %v", err)
	}
	// Through the interface, as the engine holds it, so that a dropped method is a failing test and not a build error.
	o, ok := UpdateStore(st).(UpdateOutcomeStore)
	if !ok {
		t.Fatalf("*ShardedStore does not satisfy UpdateOutcomeStore")
	}
	err = o.SettleUpdateOutcome(context.Background(), "wf-1", "req", "prom", `{}`, "")
	if !errors.Is(err, errNoCombinedOutcome) {
		t.Errorf("SettleUpdateOutcome over a shard that cannot settle in one transaction = %v; want errNoCombinedOutcome, which makes settleUpdate use the separate writes", err)
	}
}
