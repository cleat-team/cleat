package cleat

import (
	"encoding/json"
	"errors"
	"testing"
)

// UpdateCaller (cleat#4514). No WASM and no database: the update primitives are
// fakes that hand DispatchUpdates the envelopes a script lists, which is enough
// to pin both halves of the contract -- what the running handler sees, and that
// the slot is cleared on every exit from a delivery.

// callerTestHost is a HostCalls whose poll hands out the given envelopes in
// order and whose complete accepts them all.
func callerTestHost(envelopes []string) HostCalls {
	i := 0
	return NewHostCalls(HostCallsOptions{
		PollUpdate: func() (string, bool, error) {
			if i >= len(envelopes) {
				return "", false, nil
			}
			e := envelopes[i]
			i++
			return e, true, nil
		},
		CompleteUpdate: func(requestID, resultJSON, errMsg string) error { return nil },
	})
}

func TestUpdateCallerInsideAHandlerIsTheDeliveredCaller(t *testing.T) {
	h := callerTestHost([]string{`{"name":"approve","payload":"{}","request_id":"r1","caller":{"sub":"key:abc"}}`})
	var subject, document string
	var ok bool
	h.RegisterUpdateHandler("approve", func(string) (JSONResult, error) {
		subject, document, ok = h.UpdateCaller()
		return RawJSON(`{}`)
	}, nil)

	h.DispatchUpdates()

	if !ok || subject != "key:abc" || document != `{"sub":"key:abc"}` {
		t.Errorf("inside the handler UpdateCaller() = (%q, %q, %v), want (\"key:abc\", `{\"sub\":\"key:abc\"}`, true)", subject, document, ok)
	}
}

func TestUpdateCallerOutsideAHandlerIsNone(t *testing.T) {
	// The delivered update carries a caller: without one this assertion passes
	// whether or not the clear runs, so it would not prove the clear.
	h := callerTestHost([]string{`{"name":"approve","payload":"{}","request_id":"r1","caller":{"sub":"key:abc"}}`})
	seen := false
	h.RegisterUpdateHandler("approve", func(string) (JSONResult, error) {
		seen = true
		return RawJSON(`{}`)
	}, nil)

	h.DispatchUpdates()

	if !seen {
		t.Fatal("control: the handler did not run, so this test proves nothing about the cleared state")
	}
	// Read AFTER DispatchUpdates returns: a handler finished, and the state must
	// not survive it.
	if subject, document, ok := h.UpdateCaller(); ok {
		t.Errorf("after the dispatch UpdateCaller() = (%q, %q, true), want none: the caller of an update "+
			"that has finished must not leak into whatever runs next", subject, document)
	}
}

func TestTheSecondOfTwoUpdatesWithoutACallerSeesNone(t *testing.T) {
	// The first update carries a caller, the second does not. Only a CLEAR
	// between deliveries makes the second see none; a caller-less delivery
	// writing a zero would hide the leak instead.
	h := callerTestHost([]string{
		`{"name":"first","payload":"{}","request_id":"r1","caller":{"sub":"key:abc"}}`,
		`{"name":"second","payload":"{}","request_id":"r2"}`,
	})
	var firstSubject string
	var secondSeen bool
	h.RegisterUpdateHandler("first", func(string) (JSONResult, error) {
		firstSubject, _, _ = h.UpdateCaller()
		return RawJSON(`{}`)
	}, nil)
	h.RegisterUpdateHandler("second", func(string) (JSONResult, error) {
		_, _, secondSeen = h.UpdateCaller()
		return RawJSON(`{}`)
	}, nil)

	h.DispatchUpdates()

	if firstSubject != "key:abc" {
		t.Fatalf("control: the first handler saw %q, want key:abc", firstSubject)
	}
	if secondSeen {
		t.Error("the second update, which carried no caller, saw one -- the caller of the previous " +
			"delivery leaked into it. One slot is reused for every delivery, so it must be cleared.")
	}
}

func TestAHandlerThatPanicsStillClearsTheCaller(t *testing.T) {
	h := callerTestHost([]string{`{"name":"boom","payload":"{}","request_id":"r1","caller":{"sub":"key:abc"}}`})
	ran := false
	h.RegisterUpdateHandler("boom", func(string) (JSONResult, error) {
		ran = true
		panic("handler exploded")
	}, nil)

	func() {
		defer func() {
			if recover() == nil {
				t.Error("the handler's panic did not reach the caller of DispatchUpdates")
			}
		}()
		h.DispatchUpdates()
	}()

	if !ran {
		t.Fatal("control: the handler did not run")
	}
	if _, _, ok := h.UpdateCaller(); ok {
		t.Error("a handler that panicked left the caller set: the clear must be deferred, not on the success path")
	}
}

func TestAFailedHandlerStillClearsTheCaller(t *testing.T) {
	h := callerTestHost([]string{`{"name":"fail","payload":"{}","request_id":"r1","caller":{"sub":"key:abc"}}`})
	ran := false
	h.RegisterUpdateHandler("fail", func(string) (JSONResult, error) {
		ran = true
		return JSONResult{}, errors.New("nope")
	}, nil)

	h.DispatchUpdates()

	if !ran {
		t.Fatal("control: the handler did not run")
	}
	if _, _, ok := h.UpdateCaller(); ok {
		t.Error("a handler that returned an error left the caller set: an error is still an exit from the delivery")
	}
}

func TestANonObjectCallerDocumentIsNoCaller(t *testing.T) {
	// Python requires isinstance(caller, dict); Go must agree, or the two
	// accessors documented as twins answer "is there one" differently for the
	// same envelope.
	for _, raw := range []string{``, `null`, `"x"`, `[1]`, `7`, `true`} {
		if st := stateFromCaller(json.RawMessage(raw)); st.ok {
			t.Errorf("stateFromCaller(%q) reports a caller; only a JSON object is one", raw)
		}
	}
	if st := stateFromCaller(json.RawMessage(`{"sub":"key:abc"}`)); !st.ok || st.subject != "key:abc" || st.document != `{"sub":"key:abc"}` {
		t.Errorf("stateFromCaller on an object = %+v, want subject key:abc, the same document, ok", st)
	}
	// An object with no "sub" is still a caller, with an empty subject.
	if st := stateFromCaller(json.RawMessage(`{"later":"field"}`)); !st.ok || st.subject != "" {
		t.Errorf("stateFromCaller on an object without a sub = %+v, want an empty subject and ok", st)
	}
}
