package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// The envelope's caller key (cleat#4514). These tests pin the four properties
// the wire format needs: an update with no caller writes the bytes it always
// wrote, a fresh delivery carries the request row's caller and records it on
// the event, a replay takes it from the EVENT and never from the row, and it is
// the last key so the Rust SDK's text search cannot meet it first.

// envelopeWithoutCaller is a test-local copy of the envelope as it was before
// this field existed. It is deliberately NOT updateDelivery: an expectation
// built from the production struct moves with it, so dropping `omitempty` would
// leave this test green.
type envelopeWithoutCaller struct {
	Name      string `json:"name"`
	Payload   string `json:"payload"`
	RequestID string `json:"request_id"`
}

func pollBytes(t *testing.T, s *execSession, outMaxLen uint32) ([]byte, uint32, bool) {
	t.Helper()
	buf := make([]byte, 1<<17)
	ctx := ctxWithMem(context.Background(), buf)
	packed := s.DurablePollUpdate(ctx, nil, 0, outMaxLen)
	n := uint32(uint64(packed) >> 32)
	found := uint32(packed)&updateFoundFlag != 0
	return buf[:n], n, found
}

func TestAnUpdateWithNoCallerWritesTheEnvelopeItAlwaysWrote(t *testing.T) {
	upd := UpdateRequestInfo{UpdateName: "add", Payload: `{"n":5}`, PromiseID: "prom-1"}
	s := newUpdateSession(t, &fakeUpdateStore{pending: []UpdateRequestInfo{upd}}, nil)

	got, n, found := pollBytes(t, s, 1<<16)
	if !found {
		t.Fatal("a pending update was not delivered")
	}
	want, err := json.Marshal(envelopeWithoutCaller{
		Name:      upd.UpdateName,
		Payload:   upd.Payload,
		RequestID: updateRequestKey(upd),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("an update with no caller wrote %q, want exactly %q.\n\n"+
			"Every guest built before cleat#4514 relies on this envelope being unchanged.", string(got), string(want))
	}
	if n != uint32(len(want)) {
		t.Errorf("wrote %d bytes, want %d", n, len(want))
	}
}

func TestAStoredJSONNullIsNoCallerEither(t *testing.T) {
	// callerField drops "" and a JSON null, and trims first so a stored
	// ` null ` is dropped too -- matching Python's json.loads, which reads a
	// null as None whatever surrounds it.
	//
	// Both accessors report "no caller" either way, so nothing downstream can
	// tell whether the key was dropped or written as null. That is exactly why
	// this needs an assertion: without it the whole first `if` in callerField,
	// TrimSpace included, can be deleted and every other test stays green.
	for _, tc := range []struct {
		name   string
		caller string
	}{
		{"bare null", "null"},
		{"padded null", " null "},
		{"newlines around null", "\n\tnull\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upd := UpdateRequestInfo{UpdateName: "add", Payload: `{"n":5}`, PromiseID: "prom-1", Caller: tc.caller}
			s := newUpdateSession(t, &fakeUpdateStore{pending: []UpdateRequestInfo{upd}}, nil)

			got, n, found := pollBytes(t, s, 1<<16)
			if !found {
				t.Fatal("a pending update was not delivered")
			}
			want, err := json.Marshal(envelopeWithoutCaller{
				Name:      upd.UpdateName,
				Payload:   upd.Payload,
				RequestID: updateRequestKey(upd),
			})
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Errorf("a stored caller %q wrote %q, want exactly the no-caller envelope %q.\n\n"+
					"A stored null is no caller: writing `\"caller\":null` hands the guest a caller key "+
					"that both accessors then report as none.", tc.caller, string(got), string(want))
			}
			if n != uint32(len(want)) {
				t.Errorf("wrote %d bytes, want %d", n, len(want))
			}
		})
	}
}

func TestAFreshDeliveryCarriesTheRequestRowsCallerAndRecordsItOnTheEvent(t *testing.T) {
	upd := UpdateRequestInfo{UpdateName: "approve", Payload: `{}`, PromiseID: "prom-1", Caller: `{"sub":"key:abc"}`}
	s := newUpdateSession(t, &fakeUpdateStore{pending: []UpdateRequestInfo{upd}}, nil)

	b, _, found := pollBytes(t, s, 1<<16)
	if !found {
		t.Fatal("a pending update was not delivered")
	}
	var d updateDelivery
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("decoding the delivery %q: %v", b, err)
	}
	if string(d.Caller) != upd.Caller {
		t.Errorf("the envelope carries caller %q, want the request row's %q", d.Caller, upd.Caller)
	}
	if len(s.history) != 1 {
		t.Fatalf("recorded %d events, want 1", len(s.history))
	}
	if s.history[0].Caller != upd.Caller {
		t.Errorf("the recorded event carries caller %q, want the request row's %q -- "+
			"the event copy is what a replay reads", s.history[0].Caller, upd.Caller)
	}
}

func TestAReplayTakesTheCallerFromTheEventAndNeverFromTheRow(t *testing.T) {
	const fromEvent = `{"sub":"key:from-event"}`
	const fromRow = `{"sub":"key:from-row"}`

	// The store row says one thing and history says another. If replay read the
	// row, the guest would see from-row.
	store := &fakeUpdateStore{pending: []UpdateRequestInfo{
		{UpdateName: "add", Payload: `{}`, PromiseID: "prom-1", Caller: fromRow},
	}}
	history := []EventRecord{{
		Step:              0,
		EventType:         EventTypeUpdateReceived,
		UpdateHandlerName: "add",
		UpdatePayload:     `{}`,
		UpdateRequestID:   "u3:3:add14:upd-add-1prom-1",
		Caller:            fromEvent,
	}}
	s := newUpdateSession(t, store, history)

	b, _, found := pollBytes(t, s, 1<<16)
	if !found {
		t.Fatal("replay did not deliver the recorded update")
	}
	var d updateDelivery
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("decoding the delivery %q: %v", b, err)
	}
	if string(d.Caller) != fromEvent {
		t.Errorf("the replayed envelope carries caller %q, want the event's %q.\n\n"+
			"The store row holds %q. Reading it on replay would deliver a caller the original run "+
			"never saw -- and the row can be edited or settled by then.", d.Caller, fromEvent, fromRow)
	}
}

func TestTheCallerIsTheLastKeyOfTheDeliveredEnvelope(t *testing.T) {
	// The caller document deliberately contains text that looks like the other
	// fields, because that is what makes the ORDER load-bearing for a decoder
	// that searches the text (crates/cleat-sdk/src/updates.rs,
	// json_string_field): put this document first and its "name" is read as the
	// envelope's.
	upd := UpdateRequestInfo{
		UpdateName: "add", Payload: `{"n":5}`, PromiseID: "prom-1",
		Caller: `{"sub":"key:abc","name":"WRONG","request_id":"WRONG"}`,
	}
	s := newUpdateSession(t, &fakeUpdateStore{pending: []UpdateRequestInfo{upd}}, nil)
	b, _, found := pollBytes(t, s, 1<<16)
	if !found {
		t.Fatal("a pending update was not delivered")
	}

	callerAt := strings.Index(string(b), `"caller":`)
	if callerAt < 0 {
		t.Fatalf("the envelope carries no caller key: %s", b)
	}
	// The FIRST occurrence of each key: the caller document deliberately repeats
	// "name" and "request_id" inside itself, and those are the point of the test,
	// not the envelope's own keys.
	for _, key := range []string{`"name":`, `"payload":`, `"request_id":`} {
		if at := strings.Index(string(b), key); at > callerAt {
			t.Errorf("key %s appears after %q at byte %d in the envelope.\n\n"+
				"caller must be LAST: the Rust SDK finds a field by searching the text for its key, "+
				"so a caller document that comes first can be read as the envelope.", key, `"caller":`, at)
		}
	}
}

func TestAMalformedCallerDocumentDoesNotStopTheDelivery(t *testing.T) {
	// Caller is an unvalidated string on the request row. json.Marshal of an
	// invalid json.RawMessage fails the WHOLE envelope, which would make the
	// delivery unencodable and the caller's promise never answered.
	upd := UpdateRequestInfo{UpdateName: "add", Payload: `{"n":5}`, PromiseID: "prom-1", Caller: `{not json`}
	s := newUpdateSession(t, &fakeUpdateStore{pending: []UpdateRequestInfo{upd}}, nil)

	b, _, found := pollBytes(t, s, 1<<16)
	if !found {
		t.Fatal("a malformed caller document dropped the delivery")
	}
	if strings.Contains(string(b), `"caller":`) {
		t.Errorf("a document that is not valid JSON reached the envelope: %s", b)
	}
	var d updateDelivery
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("the envelope is not parseable: %v", err)
	}
	if d.Name != "add" || d.Payload != `{"n":5}` {
		t.Errorf("the delivery lost its name or payload: %+v", d)
	}
}

// TestAnEnvelopeOverTheGoGuestBufferIsTruncatedAndUnparsablePinnedPreExistingDefect
// pins a defect that predates this task and is independent of the caller: the
// Go core-module guest's out buffer for cleat_poll_update is a 65536-byte floor
// (wasm/adapter_component.go), and writeUpdateDelivery discards writeResult's
// truncation error, so an envelope that does not fit is cut and the guest is
// told "found" with unparsable bytes. The CALLER moves the threshold by the
// size of its own key and document; it does not cause the defect.
//
// Named as a pinned defect so the follow-up fix knows this assertion is expected
// to change with it (a component guest is unaffected: it has no guest buffer and
// the host grows a 2 MiB one to fit).
func TestAnEnvelopeOverTheGoGuestBufferIsTruncatedAndUnparsablePinnedPreExistingDefect(t *testing.T) {
	const cap = 65536

	base := UpdateRequestInfo{UpdateName: "add", PromiseID: "prom-1"}
	baseEnvelope, err := json.Marshal(envelopeWithoutCaller{
		Name: base.UpdateName, Payload: "", RequestID: updateRequestKey(base),
	})
	if err != nil {
		t.Fatal(err)
	}
	// A payload of ASCII 'a's has nothing to escape, so the envelope grows
	// exactly one byte per payload byte.
	payload := strings.Repeat("a", cap-len(baseEnvelope))
	upd := UpdateRequestInfo{UpdateName: "add", Payload: payload, PromiseID: "prom-1"}

	// Control: with no caller the envelope is exactly cap bytes, so it fits.
	s := newUpdateSession(t, &fakeUpdateStore{pending: []UpdateRequestInfo{upd}}, nil)
	b, n, found := pollBytes(t, s, cap)
	if !found {
		t.Fatal("control: the update was not delivered")
	}
	if n != cap {
		t.Fatalf("control: wrote %d bytes, want the envelope to fill the buffer exactly (%d)", n, cap)
	}
	if err := json.Unmarshal(b, &updateDelivery{}); err != nil {
		t.Fatalf("control: an envelope that fits does not parse: %v", err)
	}

	// The same payload WITH a caller no longer fits: it is truncated at the
	// buffer's end, found is still set, and what the guest has is not JSON.
	upd.Caller = `{"sub":"key:abc"}`
	s = newUpdateSession(t, &fakeUpdateStore{pending: []UpdateRequestInfo{upd}}, nil)
	b, n, found = pollBytes(t, s, cap)
	if !found {
		t.Errorf("a truncated delivery reported found=false: the guest is told there is no update at all")
	}
	if n != cap {
		t.Errorf("wrote %d bytes, want the whole buffer (%d)", n, cap)
	}
	if err := json.Unmarshal(b, &updateDelivery{}); err == nil {
		t.Errorf("a truncated envelope parsed successfully, so this defect is fixed and this "+
			"test should be replaced by one asserting the delivery succeeds: %s", b[len(b)-32:])
	}
}
