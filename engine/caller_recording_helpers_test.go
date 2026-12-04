package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

var _ callerStoreReporter = (*testing.T)(nil)

// callerRoundTripStore is the slice of a store the shared round trip needs. It carries the two plain writes as well as the WithCaller ones, so the helper can pin that the plain path records no caller.
type callerRoundTripStore interface {
	CallerRecordingStore
	CreateUpdateRequest(ctx context.Context, workflowID, updateName, payload, promiseID string) error
	DeliverSignal(ctx context.Context, workflowID, signalName, payload string) error
	GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]UpdateRequestInfo, error)
	PollSignal(ctx context.Context, workflowID, signalName string) (SignalDelivery, bool, error)
}

// callerStoreReporter is the part of *testing.T the helper uses, so its known-positive can capture what it reports. *testing.T satisfies it.
type callerStoreReporter interface {
	Helper()
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// callerStoreDoc is the caller document the helper writes: keys that jsonb would reorder, so a dialect child that chose jsonb by mistake goes red.
const callerStoreDoc = `{"sub":"x","obo":"y"}`

// assertCallerRoundTrip writes updates and signals WITH a caller and WITHOUT one on workflowID (a running, non-continued workflow the caller created in ctx's tenant), and asserts:
//   - the request id WithCaller returned is the RequestID GetPendingUpdateRequests reports for that row ("update request id:");
//   - the caller read back equals the string written, byte for byte, because the column is a text type on every dialect ("update caller:", "signal caller:", "keyed signal caller:");
//   - a write with caller "" and a plain write both read back "" ("update no caller:", "signal no caller:");
//   - the receipt's SignalID is non-zero and equals the polled ID, which the audit join depends on ("signal id:", "keyed signal id:");
//   - a second delivery under the same idempotency key is a Replay with SignalID 0 ("keyed signal replay:").
//
// Every payload it writes is the JSON value "x", so SQL Server's isjson CHECK on the payload accepts it and a CHECK failure cannot read like a caller defect. workflowID must be a running,
// non-continued run: a signal to a continued run is forwarded, and its row and ID are on the successor, not on the run this helper polls, which is why the "signal id:" message names workflowID.
// A store that cannot take an idempotency key on the WithCaller path is a defect, not a skip: every real store is a SignalIdempotencyStore.
//
// A failed write or read uses Fatalf, because nothing after it can be checked. Every check uses Errorf, so all of them run on every call, and each message starts with its own tag.
func assertCallerRoundTrip(t callerStoreReporter, ctx context.Context, store callerRoundTripStore, workflowID string) {
	t.Helper()
	const payload = `"x"`
	doc := callerStoreDoc

	// Updates.
	withID, err := store.CreateUpdateRequestWithCaller(ctx, workflowID, "callerStore-u-with", payload, "", doc)
	if err != nil {
		t.Fatalf("CreateUpdateRequestWithCaller(with caller): %v", err)
	}
	_, err = store.CreateUpdateRequestWithCaller(ctx, workflowID, "callerStore-u-empty", payload, "", "")
	if err != nil {
		t.Fatalf("CreateUpdateRequestWithCaller(empty caller): %v", err)
	}
	if err := store.CreateUpdateRequest(ctx, workflowID, "callerStore-u-plain", payload, ""); err != nil {
		t.Fatalf("CreateUpdateRequest: %v", err)
	}
	reqs, err := store.GetPendingUpdateRequests(ctx, workflowID)
	if err != nil {
		t.Fatalf("GetPendingUpdateRequests: %v", err)
	}
	byName := map[string]UpdateRequestInfo{}
	for _, r := range reqs {
		byName[r.UpdateName] = r
	}
	with, empty, plain := byName["callerStore-u-with"], byName["callerStore-u-empty"], byName["callerStore-u-plain"]
	if with.RequestID == "" || empty.RequestID == "" || plain.RequestID == "" {
		t.Fatalf("GetPendingUpdateRequests(%s) returned %d requests and is missing one of the three written", workflowID, len(reqs))
	}
	if withID == "" || withID != with.RequestID {
		t.Errorf("update request id: WithCaller returned %q, GetPendingUpdateRequests reports %q", withID, with.RequestID)
	}
	if with.Caller != doc {
		t.Errorf("update caller: read back %q, wrote %q", with.Caller, doc)
	}
	if empty.Caller != "" || plain.Caller != "" {
		t.Errorf("update no caller: empty-caller row reads %q, plain row reads %q, want both \"\"", empty.Caller, plain.Caller)
	}

	// Signals.
	poll := func(name string) SignalDelivery {
		d, ok, err := store.PollSignal(ctx, workflowID, name)
		if err != nil {
			t.Fatalf("PollSignal(%s): %v", name, err)
		}
		if !ok {
			t.Fatalf("PollSignal(%s): no signal on %s", name, workflowID)
		}
		return d
	}
	rcpt, err := store.DeliverSignalReceiptWithCaller(ctx, workflowID, "callerStore-s-with", payload, "", doc)
	if err != nil {
		t.Fatalf("DeliverSignalReceiptWithCaller(with caller): %v", err)
	}
	if _, err := store.DeliverSignalReceiptWithCaller(ctx, workflowID, "callerStore-s-empty", payload, "", ""); err != nil {
		t.Fatalf("DeliverSignalReceiptWithCaller(empty caller): %v", err)
	}
	if err := store.DeliverSignal(ctx, workflowID, "callerStore-s-plain", payload); err != nil {
		t.Fatalf("DeliverSignal: %v", err)
	}
	sw, se, sp := poll("callerStore-s-with"), poll("callerStore-s-empty"), poll("callerStore-s-plain")
	if sw.Caller != doc {
		t.Errorf("signal caller: read back %q, wrote %q", sw.Caller, doc)
	}
	if rcpt.SignalID == 0 || rcpt.SignalID != sw.ID {
		t.Errorf("signal id: receipt SignalID = %d, PollSignal on %s returned ID %d (both must be equal and non-zero)", rcpt.SignalID, workflowID, sw.ID)
	}
	if se.Caller != "" || sp.Caller != "" {
		t.Errorf("signal no caller: empty-caller row reads %q, plain row reads %q, want both \"\"", se.Caller, sp.Caller)
	}

	// A keyed signal: the keyed path writes the idempotency row and the signal row together, and is its own code path on a real store.
	key := "callerStore-key-" + workflowID
	krc, err := store.DeliverSignalReceiptWithCaller(ctx, workflowID, "callerStore-s-keyed", payload, key, doc)
	if err != nil {
		t.Fatalf("DeliverSignalReceiptWithCaller(keyed): %v", err)
	}
	sk := poll("callerStore-s-keyed")
	if sk.Caller != doc {
		t.Errorf("keyed signal caller: read back %q, wrote %q", sk.Caller, doc)
	}
	if krc.SignalID == 0 || krc.SignalID != sk.ID {
		t.Errorf("keyed signal id: receipt SignalID = %d, PollSignal on %s returned ID %d (both must be equal and non-zero)", krc.SignalID, workflowID, sk.ID)
	}
	again, err := store.DeliverSignalReceiptWithCaller(ctx, workflowID, "callerStore-s-keyed", payload, key, doc)
	if err != nil {
		t.Fatalf("DeliverSignalReceiptWithCaller(keyed, second time): %v", err)
	}
	if !again.Replay || again.SignalID != 0 {
		t.Errorf("keyed signal replay: second delivery under the same key has Replay=%v SignalID=%d, want true and 0", again.Replay, again.SignalID)
	}
}

// callerStoreRecorder captures what the helper reports. Fatalf records and then ends the goroutine it runs on, as testing.T's does.
type callerStoreRecorder struct{ msgs []string }

func (r *callerStoreRecorder) Helper() {}
func (r *callerStoreRecorder) Errorf(format string, args ...any) {
	r.msgs = append(r.msgs, fmt.Sprintf(format, args...))
}
func (r *callerStoreRecorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}

// callerStoreFlaw says how a fake store goes wrong. The zero value is a correct store.
type callerStoreFlaw int

const (
	callerStoreCorrect            callerStoreFlaw = iota
	callerStoreDropsCaller                        // stores "" for every caller
	callerStoreDropsKeyedCaller                   // drops the caller on the keyed path only
	callerStoreReencodes                          // decodes the caller into a map and marshals it again
	callerStoreWrongIDs                           // a request id that is not the row's, and SignalID = polled ID + 1
	callerStoreNullForNoCaller                    // stores "null" when the caller is ""
	callerStoreReplayIsNotAReplay                 // a repeated key reports Replay=false and a SignalID
)

type callerStoreFakeSignal struct {
	id     int64
	name   string
	caller string
}

// callerStoreFakeRoundTrip is a map-backed callerRoundTripStore with one optional flaw.
type callerStoreFakeRoundTrip struct {
	flaw    callerStoreFlaw
	updates []UpdateRequestInfo
	signals []callerStoreFakeSignal
	keys    map[string]bool
}

func (f *callerStoreFakeRoundTrip) stored(caller string, keyed bool) string {
	switch {
	case f.flaw == callerStoreDropsCaller, f.flaw == callerStoreDropsKeyedCaller && keyed:
		return ""
	case f.flaw == callerStoreReencodes && caller != "":
		var m map[string]any
		if err := json.Unmarshal([]byte(caller), &m); err != nil {
			return caller
		}
		b, _ := json.Marshal(m)
		return string(b)
	case f.flaw == callerStoreNullForNoCaller && caller == "":
		return "null"
	}
	return caller
}

func (f *callerStoreFakeRoundTrip) addUpdate(name, caller string) string {
	id := fmt.Sprintf("req-%d", len(f.updates)+1)
	f.updates = append(f.updates, UpdateRequestInfo{RequestID: id, UpdateName: name, Caller: caller})
	if f.flaw == callerStoreWrongIDs {
		return "not-" + id
	}
	return id
}

func (f *callerStoreFakeRoundTrip) CreateUpdateRequestWithCaller(_ context.Context, _, name, _, _, caller string) (string, error) {
	return f.addUpdate(name, f.stored(caller, false)), nil
}

func (f *callerStoreFakeRoundTrip) CreateUpdateRequest(_ context.Context, _, name, _, _ string) error {
	f.addUpdate(name, f.stored("", false))
	return nil
}

func (f *callerStoreFakeRoundTrip) addSignal(name, caller string) int64 {
	id := int64(len(f.signals) + 1)
	f.signals = append(f.signals, callerStoreFakeSignal{id: id, name: name, caller: caller})
	return id
}

func (f *callerStoreFakeRoundTrip) DeliverSignalReceiptWithCaller(_ context.Context, wf, name, _, key, caller string) (SignalReceipt, error) {
	if key != "" {
		if f.keys == nil {
			f.keys = map[string]bool{}
		}
		if f.keys[key] {
			if f.flaw == callerStoreReplayIsNotAReplay {
				return SignalReceipt{DeliveredTo: wf, SignalID: 99}, nil
			}
			return SignalReceipt{Replay: true}, nil
		}
		f.keys[key] = true
	}
	id := f.addSignal(name, f.stored(caller, key != ""))
	if f.flaw == callerStoreWrongIDs {
		id++
	}
	return SignalReceipt{DeliveredTo: wf, SignalID: id}, nil
}

func (f *callerStoreFakeRoundTrip) DeliverSignal(_ context.Context, _, name, _ string) error {
	f.addSignal(name, f.stored("", false))
	return nil
}

func (f *callerStoreFakeRoundTrip) GetPendingUpdateRequests(context.Context, string) ([]UpdateRequestInfo, error) {
	return append([]UpdateRequestInfo(nil), f.updates...), nil
}

func (f *callerStoreFakeRoundTrip) PollSignal(_ context.Context, _, name string) (SignalDelivery, bool, error) {
	for _, s := range f.signals {
		if s.name == name {
			return SignalDelivery{ID: s.id, Payload: "x", Caller: s.caller}, true, nil
		}
	}
	return SignalDelivery{}, false, nil
}

// callerStoreRunHelper runs assertCallerRoundTrip over a fake with the given flaw on its own goroutine (a Fatalf ends only that goroutine) and returns what it reported.
func callerStoreRunHelper(flaw callerStoreFlaw) []string {
	rec := &callerStoreRecorder{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		assertCallerRoundTrip(rec, context.Background(), &callerStoreFakeRoundTrip{flaw: flaw}, "callerStore-wf")
	}()
	<-done
	return rec.msgs
}

// TestCallerStoreRoundTripHelperCanDisagree is the helper's known-positive: a correct fake reports nothing, and each flawed fake reports the tags of exactly the checks that should catch it.
// Without it a deleted check in the helper would leave three dialect children's tests green.
func TestCallerStoreRoundTripHelperCanDisagree(t *testing.T) {
	has := func(msgs []string, tag string) bool {
		for _, m := range msgs {
			if strings.HasPrefix(m, tag+" ") {
				return true
			}
		}
		return false
	}
	if msgs := callerStoreRunHelper(callerStoreCorrect); len(msgs) != 0 {
		t.Fatalf("a correct store was reported as wrong: %q", msgs)
	}
	cases := []struct {
		name string
		flaw callerStoreFlaw
		want []string
		not  []string
	}{
		{"drops the caller", callerStoreDropsCaller, []string{"update caller:", "signal caller:", "keyed signal caller:"}, nil},
		{"drops the caller on the keyed path only", callerStoreDropsKeyedCaller, []string{"keyed signal caller:"}, []string{"update caller:", "signal caller:"}},
		{"re-encodes the document", callerStoreReencodes, []string{"update caller:", "signal caller:", "keyed signal caller:"}, nil},
		{"returns ids that are not the row's", callerStoreWrongIDs, []string{"update request id:", "signal id:", "keyed signal id:"}, []string{"update caller:", "signal caller:"}},
		{"stores null for no caller", callerStoreNullForNoCaller, []string{"update no caller:", "signal no caller:"}, []string{"update caller:", "signal caller:"}},
		{"does not replay a repeated key", callerStoreReplayIsNotAReplay, []string{"keyed signal replay:"}, []string{"keyed signal caller:", "keyed signal id:"}},
	}
	for _, c := range cases {
		msgs := callerStoreRunHelper(c.flaw)
		for _, tag := range c.want {
			if !has(msgs, tag) {
				t.Errorf("store that %s: helper did not report %q; it reported %q", c.name, tag, msgs)
			}
		}
		for _, tag := range c.not {
			if has(msgs, tag) {
				t.Errorf("store that %s: helper reported %q, which belongs to a different flaw; it reported %q", c.name, tag, msgs)
			}
		}
	}
}
