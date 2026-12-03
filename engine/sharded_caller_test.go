package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// callerStoreRecordingShard is a shard store that records callers (CallerRecordingStore) and reports where a signal went (SignalReceiptStore).
type callerStoreRecordingShard struct {
	*mockShardStore
	updateFn  func() (string, error)
	signalFn  func() (SignalReceipt, error)
	gotCaller string
}

func (f *callerStoreRecordingShard) CreateUpdateRequestWithCaller(_ context.Context, _, _, _, _, caller string) (string, error) {
	f.recordCall("CreateUpdateRequestWithCaller")
	f.gotCaller = caller
	if f.updateFn != nil {
		return f.updateFn()
	}
	return "callerStore-req-1", nil
}

func (f *callerStoreRecordingShard) DeliverSignalReceiptWithCaller(_ context.Context, wf, _, _, _, caller string) (SignalReceipt, error) {
	f.recordCall("DeliverSignalReceiptWithCaller")
	f.gotCaller = caller
	if f.signalFn != nil {
		return f.signalFn()
	}
	return SignalReceipt{DeliveredTo: wf, SignalID: 7}, nil
}

func (f *callerStoreRecordingShard) DeliverSignalReceipt(_ context.Context, wf, _, _, _ string) (SignalReceipt, error) {
	f.recordCall("DeliverSignalReceipt")
	return SignalReceipt{DeliveredTo: wf}, nil
}

// callerStoreReceiptShard implements SignalReceiptStore only, and says the signal was forwarded.
type callerStoreReceiptShard struct{ *mockShardStore }

func (f *callerStoreReceiptShard) DeliverSignalReceipt(_ context.Context, _, _, _, _ string) (SignalReceipt, error) {
	f.recordCall("DeliverSignalReceipt")
	return SignalReceipt{DeliveredTo: "callerStore-successor", Forwarded: true}, nil
}

// callerStoreIdempotentShard implements SignalIdempotencyStore only, and says every key is a replay.
type callerStoreIdempotentShard struct{ *mockShardStore }

func (f *callerStoreIdempotentShard) DeliverSignalIdempotent(_ context.Context, _, _, _, _ string) (bool, error) {
	f.recordCall("DeliverSignalIdempotent")
	return true, nil
}

func callerStoreSharded(t *testing.T, stores ...WorkflowStore) *ShardedStore {
	t.Helper()
	cfgs := make([]ShardConfig, len(stores))
	closers := make([]func() error, len(stores))
	for i := range stores {
		cfgs[i] = ShardConfig{Name: fmt.Sprintf("s%d", i)}
		closers[i] = func() error { return nil }
	}
	ss, err := NewShardedStore(cfgs, stores, closers)
	if err != nil {
		t.Fatal(err)
	}
	return ss
}

// callerStoreIDOnShard finds a run id that getShard maps to want (getShard is deterministic).
func callerStoreIDOnShard(t *testing.T, ss *ShardedStore, want *Shard) string {
	t.Helper()
	for i := 0; i < 2000; i++ {
		if id := fmt.Sprintf("callerStore-run-%d", i); ss.getShard(id) == want {
			return id
		}
	}
	t.Fatal("no run id hashes to the wanted shard")
	return ""
}

func TestCallerStoreShardedForwardsTheCallerToAShardThatRecordsIt(t *testing.T) {
	ctx := context.Background()
	shard := &callerStoreRecordingShard{mockShardStore: &mockShardStore{}}
	ss := callerStoreSharded(t, shard)

	id, err := ss.CreateUpdateRequestWithCaller(ctx, "wf", "u", `"x"`, "", `{"sub":"u1"}`)
	if err != nil || id != "callerStore-req-1" {
		t.Errorf("CreateUpdateRequestWithCaller = %q, %v; want the shard's request id", id, err)
	}
	if shard.gotCaller != `{"sub":"u1"}` {
		t.Errorf("update: the shard saw caller %q, want the document", shard.gotCaller)
	}
	shard.gotCaller = ""
	r, err := ss.DeliverSignalReceiptWithCaller(ctx, "wf", "s", `"x"`, "", `{"sub":"s1"}`)
	if err != nil || r.SignalID != 7 {
		t.Errorf("DeliverSignalReceiptWithCaller = %+v, %v; want SignalID 7 from the shard", r, err)
	}
	if shard.gotCaller != `{"sub":"s1"}` {
		t.Errorf("signal: the shard saw caller %q, want the document", shard.gotCaller)
	}
}

func TestCallerStoreShardedFallsBackToTheSameThreeArms(t *testing.T) {
	ctx := context.Background()

	t.Run("receipt store keeps DeliveredTo and Forwarded and has no SignalID", func(t *testing.T) {
		ss := callerStoreSharded(t, &callerStoreReceiptShard{&mockShardStore{}})
		r, err := ss.DeliverSignalReceiptWithCaller(ctx, "wf", "s", `"x"`, "", `{"sub":"u"}`)
		if err != nil || r.DeliveredTo != "callerStore-successor" || !r.Forwarded || r.SignalID != 0 {
			t.Errorf("receipt = %+v, %v; want the shard's own DeliveredTo and Forwarded=true, SignalID 0", r, err)
		}
	})
	t.Run("a keyed delivery goes to the idempotency arm", func(t *testing.T) {
		ss := callerStoreSharded(t, &callerStoreIdempotentShard{&mockShardStore{}})
		r, err := ss.DeliverSignalReceiptWithCaller(ctx, "wf", "s", `"x"`, "k", `{"sub":"u"}`)
		if err != nil || !r.Replay {
			t.Errorf("receipt = %+v, %v; want Replay=true from DeliverSignalIdempotent", r, err)
		}
	})
	t.Run("a store with neither gets DeliverSignal and the plain update", func(t *testing.T) {
		m := &mockShardStore{}
		ss := callerStoreSharded(t, m)
		r, err := ss.DeliverSignalReceiptWithCaller(ctx, "wf", "s", `"x"`, "", `{"sub":"u"}`)
		if err != nil || r.DeliveredTo != "wf" || m.CallCount("DeliverSignal") != 1 {
			t.Errorf("receipt = %+v, %v, DeliverSignal calls = %d; want DeliveredTo wf and one DeliverSignal", r, err, m.CallCount("DeliverSignal"))
		}
		id, err := ss.CreateUpdateRequestWithCaller(ctx, "wf", "u", `"x"`, "", `{"sub":"u"}`)
		if err != nil || id != "" || m.CallCount("CreateUpdateRequest") != 1 {
			t.Errorf("update = %q, %v, CreateUpdateRequest calls = %d; want \"\" and one plain call", id, err, m.CallCount("CreateUpdateRequest"))
		}
	})
	t.Run("the plain DeliverSignalReceipt does not use the WithCaller method", func(t *testing.T) {
		shard := &callerStoreRecordingShard{mockShardStore: &mockShardStore{}}
		ss := callerStoreSharded(t, shard)
		if _, err := ss.DeliverSignalReceipt(ctx, "wf", "s", `"x"`, ""); err != nil {
			t.Fatal(err)
		}
		if shard.CallCount("DeliverSignalReceipt") != 1 || shard.CallCount("DeliverSignalReceiptWithCaller") != 0 {
			t.Errorf("plain call reached DeliverSignalReceipt %d times and WithCaller %d times, want 1 and 0",
				shard.CallCount("DeliverSignalReceipt"), shard.CallCount("DeliverSignalReceiptWithCaller"))
		}
	})
}

// cleat#4500 on the caller path: a successor addressed by its own id hashes to a shard that does not hold it, and onHolder finds the one that does.
func TestCallerStoreShardedSignalReachesTheShardThatHoldsTheRun(t *testing.T) {
	a := &callerStoreRecordingShard{mockShardStore: &mockShardStore{}}
	b := &callerStoreRecordingShard{mockShardStore: &mockShardStore{}}
	ss := callerStoreSharded(t, a, b)
	id := callerStoreIDOnShard(t, ss, ss.shards[0])
	a.signalFn = func() (SignalReceipt, error) {
		return SignalReceipt{}, fmt.Errorf("callerStore: no row: %w", ErrWorkflowNotFound)
	}
	b.getWorkflowByIDFn = func(context.Context, string) (*WorkflowInstance, error) { return &WorkflowInstance{ID: id}, nil }
	b.signalFn = func() (SignalReceipt, error) { return SignalReceipt{DeliveredTo: id, SignalID: 9}, nil }

	r, err := ss.DeliverSignalReceiptWithCaller(context.Background(), id, "S", `"x"`, "", `{"sub":"u"}`)
	if err != nil || r.SignalID != 9 {
		t.Fatalf("receipt = %+v, %v; want SignalID 9 from the shard that holds the run", r, err)
	}
	if b.gotCaller != `{"sub":"u"}` {
		t.Errorf("the holding shard saw caller %q, want the document", b.gotCaller)
	}
	if a.CallCount("DeliverSignalReceiptWithCaller") != 1 {
		t.Errorf("the hashed shard was tried %d times, want 1 (it is tried first)", a.CallCount("DeliverSignalReceiptWithCaller"))
	}
}

// The update routes as its plain twin does: whatever the plain method does across shards for a not-found run, the WithCaller one does too.
func TestCallerStoreShardedUpdateRoutesAsThePlainUpdateDoes(t *testing.T) {
	notFound := fmt.Errorf("callerStore: no row: %w", ErrWorkflowNotFound)
	build := func() (*ShardedStore, *callerStoreRecordingShard, *callerStoreRecordingShard, string) {
		a := &callerStoreRecordingShard{mockShardStore: &mockShardStore{err: notFound}}
		b := &callerStoreRecordingShard{mockShardStore: &mockShardStore{}}
		a.updateFn = func() (string, error) { return "", notFound }
		b.getWorkflowByIDFn = func(ctx context.Context, id string) (*WorkflowInstance, error) { return &WorkflowInstance{ID: id}, nil }
		ss := callerStoreSharded(t, a, b)
		return ss, a, b, callerStoreIDOnShard(t, ss, ss.shards[0])
	}
	counts := func(b *callerStoreRecordingShard) [3]int {
		return [3]int{b.CallCount("GetWorkflowByID"), b.CallCount("CreateUpdateRequest"), b.CallCount("CreateUpdateRequestWithCaller")}
	}

	ss, _, b, id := build()
	plainErr := ss.CreateUpdateRequest(context.Background(), id, "u", `"x"`, "")
	plain := counts(b)

	ss, a, b, id := build()
	_, withErr := ss.CreateUpdateRequestWithCaller(context.Background(), id, "u", `"x"`, "", `{"sub":"u"}`)
	with := counts(b)

	if !errors.Is(plainErr, ErrWorkflowNotFound) || !errors.Is(withErr, ErrWorkflowNotFound) {
		t.Errorf("plain error %v, WithCaller error %v; want both ErrWorkflowNotFound", plainErr, withErr)
	}
	if plain != with {
		t.Errorf("the other shard saw (GetWorkflowByID, CreateUpdateRequest, WithCaller) = %v for the plain update and %v for the WithCaller one; they must route alike", plain, with)
	}
	if a.CallCount("CreateUpdateRequestWithCaller") != 1 {
		t.Errorf("the hashed shard got %d WithCaller calls, want 1", a.CallCount("CreateUpdateRequestWithCaller"))
	}
}

// withContinuedTo on the caller path: a refusal for a continued (done) run names the end of its chain across shards; a cancelled run's refusal is left alone.
func TestCallerStoreShardedSignalRefusalNamesTheChainEnd(t *testing.T) {
	a := &callerStoreRecordingShard{mockShardStore: &mockShardStore{}}
	b := &callerStoreRecordingShard{mockShardStore: &mockShardStore{}}
	ss := callerStoreSharded(t, a, b)
	run := callerStoreIDOnShard(t, ss, ss.shards[0])
	succ := map[string]string{run: "callerStore-end"}
	finder := func(_ context.Context, id string) (string, error) { return succ[id], nil }
	a.successorOfRunFn, b.successorOfRunFn = finder, finder

	for _, c := range []struct{ status, want string }{{statusDone, "callerStore-end"}, {"cancelled", ""}} {
		a.signalFn = func() (SignalReceipt, error) {
			return SignalReceipt{}, &WorkflowNotOpenError{WorkflowID: run, Status: c.status}
		}
		_, err := ss.DeliverSignalReceiptWithCaller(context.Background(), run, "S", `"x"`, "", `{"sub":"u"}`)
		var ne *WorkflowNotOpenError
		if !errors.As(err, &ne) {
			t.Fatalf("status %s: error = %v, want a *WorkflowNotOpenError", c.status, err)
		}
		if ne.ContinuedTo != c.want {
			t.Errorf("status %s: ContinuedTo = %q, want %q", c.status, ne.ContinuedTo, c.want)
		}
	}
}
