package engine

import (
	"context"
	"strings"
	"testing"
)

// cleat#4136: an in-workflow signal send is keyed by (sender run, guest step, target, name), so the replay of a send whose delivery committed
// and whose event did not is absorbed by the store. These are the unit tests of the key and of the three ways deliverSignal hands it over;
// the store that absorbs it is in an_in_workflow_send_delivered_but_not_recorded_is_delivered_once_test.go.

type keyedCall struct {
	via    string // "caller", "idempotent" or "plain"
	target string
	name   string
	key    string
	caller string
}

// keyRecorder is the SignalStore half of every fake below: it keeps the calls, in order, whichever method made them.
type keyRecorder struct {
	mockSignalStore
	calls []keyedCall
	// replay makes a keyed delivery report a duplicate, as a store does for a key it already holds.
	replay bool
}

func (k *keyRecorder) DeliverSignal(ctx context.Context, wf, name, payload string) error {
	k.calls = append(k.calls, keyedCall{via: "plain", target: wf, name: name})
	return k.mockSignalStore.DeliverSignal(ctx, wf, name, payload)
}

// bothStore implements CallerRecordingStore and SignalIdempotencyStore, as every real store does (arm i).
type bothStore struct{ keyRecorder }

func (b *bothStore) DeliverSignalReceiptWithCaller(_ context.Context, wf, name, _, key, caller string) (SignalReceipt, error) {
	b.calls = append(b.calls, keyedCall{via: "caller", target: wf, name: name, key: key, caller: caller})
	if b.replay && key != "" {
		return SignalReceipt{Replay: true}, nil
	}
	return SignalReceipt{DeliveredTo: wf}, nil
}

func (b *bothStore) CreateUpdateRequestWithCaller(context.Context, string, string, string, string, string) (string, error) {
	return "", nil
}

func (b *bothStore) DeliverSignalIdempotent(_ context.Context, wf, name, _, key string) (bool, error) {
	b.calls = append(b.calls, keyedCall{via: "idempotent", target: wf, name: name, key: key})
	return false, nil
}

// idemOnlyStore implements only SignalIdempotencyStore (arm ii).
type idemOnlyStore struct{ keyRecorder }

func (i *idemOnlyStore) DeliverSignalIdempotent(_ context.Context, wf, name, _, key string) (bool, error) {
	i.calls = append(i.calls, keyedCall{via: "idempotent", target: wf, name: name, key: key})
	return i.replay && key != "", nil
}

// callerOnlyStore implements only CallerRecordingStore: it has nowhere to put a key (arm iii, with a caller).
type callerOnlyStore struct{ keyRecorder }

func (c *callerOnlyStore) DeliverSignalReceiptWithCaller(_ context.Context, wf, name, _, key, caller string) (SignalReceipt, error) {
	c.calls = append(c.calls, keyedCall{via: "caller", target: wf, name: name, key: key, caller: caller})
	return SignalReceipt{DeliveredTo: wf}, nil
}

func (c *callerOnlyStore) CreateUpdateRequestWithCaller(context.Context, string, string, string, string, string) (string, error) {
	return "", nil
}

func sendFrom(t *testing.T, run string, store SignalStore) *execSession {
	t.Helper()
	s := newTestExecSession()
	s.workflowID = run
	s.engine.signalStore = store
	return s
}

func onlyCall(t *testing.T, calls []keyedCall) keyedCall {
	t.Helper()
	if len(calls) != 1 {
		t.Fatalf("the store saw %d deliveries, want 1: %+v", len(calls), calls)
	}
	return calls[0]
}

func TestAnInWorkflowSendCarriesAKeyFromItsRunAndGuestStep(t *testing.T) {
	ctx := context.Background()
	keyOf := func(t *testing.T, run string, step int, target, name string) string {
		t.Helper()
		st := &bothStore{}
		s := sendFrom(t, run, st)
		s.stepCount = step
		if got := s.SignalWorkflow(ctx, nil, target, name, `{}`); got != 0 {
			t.Fatalf("result = %d, want 0", got)
		}
		return onlyCall(t, st.calls).key
	}

	t.Run("a run's send has the wfsend namespace, its run and its step", func(t *testing.T) {
		st := &bothStore{}
		s := sendFrom(t, "run-1", st)
		s.stepCount = 4
		s.SignalWorkflow(ctx, nil, "target-1", "go", `{}`)
		c := onlyCall(t, st.calls)
		if c.via != "caller" {
			t.Fatalf("the send went through %q, want the caller-recording method", c.via)
		}
		if !strings.HasPrefix(c.key, "wfsend\x00run-1\x004\x00") {
			t.Fatalf("key = %q, want the prefix \"wfsend\\x00run-1\\x004\\x00\"", c.key)
		}
		if !strings.Contains(c.caller, "workflow:run-1") {
			t.Fatalf("caller = %q: keying the send must not drop the attested caller", c.caller)
		}
	})

	t.Run("a session with no run id sends unkeyed and unattributed", func(t *testing.T) {
		st := &bothStore{}
		s := sendFrom(t, "", st)
		s.SignalWorkflow(ctx, nil, "target-1", "go", `{}`)
		c := onlyCall(t, st.calls)
		if c.via != "plain" || c.key != "" {
			t.Fatalf("send = %+v, want one plain unkeyed DeliverSignal: there is no run to key on", c)
		}
	})

	t.Run("the same send replayed has the same key", func(t *testing.T) {
		a := keyOf(t, "run-1", 4, "target-1", "go")
		b := keyOf(t, "run-1", 4, "target-1", "go")
		if a != b {
			t.Fatalf("keys differ across two executions of one step: %q vs %q", a, b)
		}
	})

	t.Run("the key moves with the run, the step, the target and the name", func(t *testing.T) {
		base := keyOf(t, "run-1", 4, "target-1", "go")
		for name, got := range map[string]string{
			"run":    keyOf(t, "run-2", 4, "target-1", "go"),
			"step":   keyOf(t, "run-1", 5, "target-1", "go"),
			"target": keyOf(t, "run-1", 4, "target-2", "go"),
			"name":   keyOf(t, "run-1", 4, "target-1", "stop"),
		} {
			if got == base {
				t.Errorf("a different %s gave the same key %q: the second send would be absorbed as a duplicate of the first", name, got)
			}
		}
	})

	t.Run("a target and name that run together do not collide", func(t *testing.T) {
		if a, b := keyOf(t, "r", 0, "ab", "c"), keyOf(t, "r", 0, "a", "bc"); a == b {
			t.Fatalf("target %q/name %q and %q/%q gave one key", "ab", "c", "a", "bc")
		}
	})

	t.Run("an operator audit row before the send does not move the key", func(t *testing.T) {
		// The key is derived from the GUEST step, as every step-derived identity is (guestStepAt): a send that was in flight when an operator
		// ended the run must carry the same key after the re-replay, which adds an audit row before it. Raw stepCount would not.
		clean := keyOf(t, "run-1", 2, "target-1", "go")
		st := &bothStore{}
		s := sendFrom(t, "run-1", st)
		s.noteOperatorRow(1)
		s.stepCount = 3 // the same guest step as 2, with the audit row at position 1
		s.SignalWorkflow(ctx, nil, "target-1", "go", `{}`)
		if got := onlyCall(t, st.calls).key; got != clean {
			t.Fatalf("key with an audit row = %q, want %q (the key of the same guest step with none)", got, clean)
		}
	})
}

// Arm ii: a store that absorbs a duplicate and does not record a caller gets the key through DeliverSignalIdempotent.
func TestAnInWorkflowSendReachesAnIdempotentOnlyStoreThroughDeliverSignalIdempotent(t *testing.T) {
	st := &idemOnlyStore{}
	s := sendFrom(t, "run-1", st)
	s.stepCount = 2
	if got := s.SignalWorkflow(context.Background(), nil, "target-1", "go", `{}`); got != 0 {
		t.Fatalf("result = %d, want 0", got)
	}
	c := onlyCall(t, st.calls)
	if c.via != "idempotent" || !strings.HasPrefix(c.key, "wfsend\x00run-1\x002\x00") {
		t.Fatalf("send = %+v, want one DeliverSignalIdempotent call with the wfsend key", c)
	}
	if ev := lastEvent(t, s); ev.Response != "" {
		t.Fatalf("recorded outcome %q, want an empty one", ev.Response)
	}

	// A duplicate it reports is a success to the guest.
	st = &idemOnlyStore{keyRecorder: keyRecorder{replay: true}}
	s = sendFrom(t, "run-1", st)
	if got := s.SignalWorkflow(context.Background(), nil, "target-1", "go", `{}`); got != 0 {
		t.Fatalf("a duplicate read as %d, want 0", got)
	}
}

// Arm iii: a store with no way to take a key sends as it always did.
func TestAnInWorkflowSendToAStoreThatCannotAbsorbIsUnkeyed(t *testing.T) {
	ctx := context.Background()

	st := &keyRecorder{}
	s := sendFrom(t, "run-1", st)
	if got := s.SignalWorkflow(ctx, nil, "target-1", "go", `{}`); got != 0 {
		t.Fatalf("result = %d, want 0", got)
	}
	if c := onlyCall(t, st.calls); c.via != "plain" || c.key != "" {
		t.Fatalf("send = %+v, want one plain unkeyed DeliverSignal", c)
	}

	// A store that records a caller and cannot absorb keeps its caller record, with no key: the HTTP handler splits it the same way.
	co := &callerOnlyStore{}
	s = sendFrom(t, "run-1", co)
	if got := s.SignalWorkflow(ctx, nil, "target-1", "go", `{}`); got != 0 {
		t.Fatalf("result = %d, want 0", got)
	}
	if c := onlyCall(t, co.calls); c.via != "caller" || c.key != "" || !strings.Contains(c.caller, "workflow:run-1") {
		t.Fatalf("send = %+v, want one caller-recording call with no key and the sender as caller", c)
	}
}

// A duplicate is a success: the original send succeeded, and the guest is told so, with the empty outcome a delivery records.
func TestADuplicateInWorkflowSendReadsToTheGuestAsSuccess(t *testing.T) {
	st := &bothStore{keyRecorder: keyRecorder{replay: true}}
	s := sendFrom(t, "run-1", st)
	got := s.SignalWorkflow(context.Background(), nil, "target-1", "go", `{}`)
	if got != 0 {
		t.Fatalf("a duplicate send read as %d, want 0", got)
	}
	if ev := lastEvent(t, s); ev.Response != "" || ev.Op != SignalOpSend {
		t.Fatalf("recorded op %q outcome %q, want a send with no outcome", ev.Op, ev.Response)
	}
}

// A ShardedStore implements CallerRecordingStore and SignalIdempotencyStore whatever its shards are, so an in-workflow send through one is keyed. A shard
// that implements neither has nowhere to put the key, and the sharded store refuses ("cannot absorb a duplicate signal") and does not deliver it unkeyed.
// That is the one behaviour change cleat#4136 makes for a non-idempotent shard, and it reads to the guest as a retryable delivery failure (code 3). Every
// real store absorbs (TestEveryRealStoreCanAbsorbADuplicateSignal), so only a hand-built fake shard sees it.
func TestAnInWorkflowSendThroughAShardWithNoWayToTakeAKeyIsRefusedNotSentUnkeyed(t *testing.T) {
	shard := &mockShardStore{}
	ss := callerStoreSharded(t, shard)

	s := sendFrom(t, "run-1", ss)
	s.stepCount = 2
	got := s.SignalWorkflow(context.Background(), nil, "target-1", "go", `{}`)
	if got != errSignalDeliveryFailedInt {
		t.Fatalf("result = %d, want %d (delivery failed): a shard that cannot absorb a keyed send refuses it", got, errSignalDeliveryFailedInt)
	}
	if n := shard.CallCount("DeliverSignal"); n != 0 {
		t.Fatalf("the shard saw %d unkeyed DeliverSignal calls, want 0: the send must be refused, not downgraded to at-least-once", n)
	}
	if ev := lastEvent(t, s); ev.Response != signalOutcomeDeliveryFailed {
		t.Fatalf("recorded outcome %q, want %q", ev.Response, signalOutcomeDeliveryFailed)
	}

	// CONTROL: the same shard with a session that has no run id sends unkeyed, as it always did, so the refusal above is the key and not the shard.
	shard2 := &mockShardStore{}
	s = sendFrom(t, "", callerStoreSharded(t, shard2))
	if got := s.SignalWorkflow(context.Background(), nil, "target-1", "go", `{}`); got != 0 {
		t.Fatalf("a send with no run id read as %d, want 0", got)
	}
	if n := shard2.CallCount("DeliverSignal"); n != 1 {
		t.Fatalf("the shard saw %d DeliverSignal calls, want 1", n)
	}
}
