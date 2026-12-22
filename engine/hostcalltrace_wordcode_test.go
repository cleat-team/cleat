//go:build cgo

package engine

// The component leg's abi_code, pinned in `go test ./engine/` (cleat#5145; raised by the review of PR #5154).
//
// WHY HERE AND NOT ONLY IN THE CONFORMANCE SUITE. `recordWordCode` restores core/component parity on the trace's
// abi_code for the three callbacks that answer a packed status word on SUCCESS. The only guard that exercised it was
// the Python conformance leg, and that leg needs componentize-py: on a host without it the leg is UNMEASURED, which is
// exactly the state the PR that added the fix recorded for its own host. A regression here would then be invisible in
// `go test ./engine/`, so this file asks directly.

import (
	"testing"
	"time"
)

// wordCodeBackend builds a backend over a real execSession with the dispatch trace armed, and returns it with the
// events the trace collects. The session is fresh (no history), which is the state all three success codes answer from.
func wordCodeBackend(t *testing.T, opts ...EngineOption) (*wasmtimeBackend, *[]HostCallTraceEvent) {
	t.Helper()
	clock := time.Now().UnixMilli()
	base := []EngineOption{
		WithWorkflowID("word-code"),
		WithClock(func() int64 { return clock }),
	}
	s := &execSession{
		engine:     NewEngine(nil, nil, append(base, opts...)...),
		workflowID: "word-code",
		nowMs:      clock,
		deferrals:  map[string]string{},
		queryState: map[string]string{},
	}
	trace, events := traceCapture(nil)
	s.hostCallTrace = &hostCallTrace{options: *trace}
	return &wasmtimeBackend{handler: s}, events
}

// dispatchWordCode registers one component callback on a fresh scope, calls it with no arguments, and fails the test if
// it trapped. The trace events are collected by the backend's session.
func dispatchWordCode(t *testing.T, b *wasmtimeBackend, typ cbType, name string) {
	t.Helper()
	scope := &cbScope{}
	defer scope.release()
	cb := scope.register(b, typ, name)
	result := cgotestAllocResult()
	if err := cgotestGoComponentCallback(cb, nil, 0, result); err != nil {
		t.Fatalf("%s trapped: %s", name, componentErrorMessage(err))
	}
}

// The three callbacks that answer a nonzero code on SUCCESS, each through the real dispatcher and the real session step.
// The numbers are the ones the conformance case files expect (`code=1`, `code=256`, `code=2`), so a projection this
// test and the suite disagree about is a failure in one of them rather than a silently different trace.
func TestComponentCallbacksRecordTheirSuccessCode(t *testing.T) {
	t.Run("poll-cancellation", func(t *testing.T) {
		b, events := wordCodeBackend(t, WithSignalStore(&cancelledSignalStore{reason: "stop"}))
		dispatchWordCode(t, b, cbTypePollCancellation, "durable-poll-cancellation")
		e := traceEvent(t, *events, "wit:durable-poll-cancellation")
		if e.ABICode == nil || *e.ABICode != 1 {
			t.Fatalf("abi_code = %v, want 1: the core leg decodes the cancelled bit out of the same word", e.ABICode)
		}
	})

	t.Run("poll-update", func(t *testing.T) {
		b, events := wordCodeBackend(t, WithUpdateStore(&fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}))
		dispatchWordCode(t, b, cbTypePollUpdate, "durable-poll-update")
		e := traceEvent(t, *events, "wit:durable-poll-update")
		if e.ABICode == nil || *e.ABICode != updateFoundFlag {
			t.Fatalf("abi_code = %v, want %d (updateFoundFlag): the core leg decodes the update-found bit", e.ABICode, updateFoundFlag)
		}
	})

	t.Run("side-effect-recorded/no-recorded-value", func(t *testing.T) {
		b, events := wordCodeBackend(t)
		dispatchWordCode(t, b, cbTypeSideEffectRecorded, "side-effect-recorded")
		e := traceEvent(t, *events, "wit:side-effect-recorded")
		if e.ABICode == nil || *e.ABICode != uint32(sideEffectNotRecorded) {
			t.Fatalf("abi_code = %v, want %d (sideEffectNotRecorded)", e.ABICode, sideEffectNotRecorded)
		}
	})
}

// A failed poll-update keeps the call-failure's code 0 on the trace (cleat#5145 review; the successor of mutant M4, which
// left recordWordCode unguarded and after setResultCallOutcome). abi_code for a component is the code of the returned
// call-failure on a refusal, and the word's low byte there is an errCode, not a call-error code: recording the word would
// overwrite the 0 with 1. The host produces no failed poll-update word, so pollUpdateStep.Fresh is swapped for this one
// test to answer the same word the "a host refusal" row of TestDispatchPollUpdateMapsEachPackedWordToItsOwnCase uses
// (packSimpleResult(1, 6)); it records the update_received the spec requires and returns that word.
func TestFailedPollUpdateKeepsTheCallFailureCodeZeroOnTheTrace(t *testing.T) {
	saved := pollUpdateStep.Fresh
	defer func() { pollUpdateStep.Fresh = saved }()
	pollUpdateStep.Fresh = func(c *stepCtx) int64 {
		c.Record(EventRecord{
			Step:              c.s.stepCount,
			EventType:         EventTypeUpdateReceived,
			UpdateHandlerName: "h",
			UpdatePayload:     "{}",
			UpdateRequestID:   "u3:1:h1:p",
		})
		return packSimpleResult(1, 6)
	}
	b, events := wordCodeBackend(t, WithUpdateStore(&fakeUpdateStore{}))
	dispatchWordCode(t, b, cbTypePollUpdate, "durable-poll-update")
	e := traceEvent(t, *events, "wit:durable-poll-update")
	if e.ABICode == nil || *e.ABICode != 0 || !e.FlagSources.ABICode {
		var got any = "nil"
		if e.ABICode != nil {
			got = *e.ABICode
		}
		t.Fatalf("abi_code = %v, flag_sources.abi_code = %v, want 0 and true: a refusal's abi_code is the call-failure's code 0, not the word's errCode", got, e.FlagSources.ABICode)
	}
}

// The stop sentinel is not a code, and the core leg is the authority for that: it records `stop` and returns BEFORE its
// own setCode for exactly this word (engine/wasmtime_hostbudget.go). Recording it here would put code=2147483648 beside
// `refused` on every d0 tuple whose call answers the sentinel through one of these callbacks (poll-update's was a recorded
// departure until cleat#5145 typed it).
//
// The known-positive is in the test: the unguarded setter DOES record the same value, so the assertion above is about
// the guard rather than about a field nothing writes.
func TestRecordWordCodeSkipsTheStopSentinel(t *testing.T) {
	var off *hostCallDispatch
	off.recordWordCode(7) // tracing off: must not panic

	d := &hostCallDispatch{}
	d.recordWordCode(uint64(callSuspendSentinel))
	if d.ABICode != nil {
		t.Fatalf("recordWordCode recorded %d for the stop sentinel; the core wrapper records `stop` and no code for that word", *d.ABICode)
	}
	d.setCode(uint32(callSuspendSentinel))
	if d.ABICode == nil || *d.ABICode != uint32(callSuspendSentinel) {
		t.Fatal("the unguarded setter did not record the sentinel, so the check above proves nothing")
	}

	// Ordinary words keep their low 32 bits, exactly as layoutSimple decodes them.
	for _, word := range []uint64{0, 1, 0x0100, 1<<32 | 3, 0xFFFF_FFFF_0000_0002} {
		d := &hostCallDispatch{}
		d.recordWordCode(word)
		if d.ABICode == nil || *d.ABICode != uint32(word) {
			t.Fatalf("recordWordCode(%#x) = %v, want its low 32 bits %#x", word, d.ABICode, uint32(word))
		}
	}
}

// The code is recorded AFTER the result is written, not before.
//
// That ordering is the [NIT] the review raised: the first version recorded the word before dispatchSideEffectRecorded's
// switch, so the `default:` branch's setResultCallOutcome overwrote it with its own 0 (code 0, unclassified) and the
// comment claiming parity would have been false on that branch. The core leg decodes the status byte there too, so the
// recording has to win.
//
// UNMEASURED END TO END, and stated rather than implied. The `default:` branch needs a handler word whose status byte is
// neither 0 nor sideEffectNotRecorded, and through an *execSession the only way to produce one is a failed write into the
// guest's buffer — which the component path's growable response buffer (engine/response_buffer.go) makes impossible. So
// no component dispatch can reach it today, no case file exercises it, and a regression in the ordering cannot be
// observed by running a guest. The property is pinned where it lives, on the dispatch object, and the pre-fix order is
// the known-positive that shows the assertion is about the order and not about a field that happens to hold 1.
func TestRecordingAfterTheResultKeepsTheStatusCode(t *testing.T) {
	after := &hostCallDispatch{}
	after.setCode(0)        // setResultCallOutcome's failed branch runs first
	after.recordWordCode(1) // dispatchSideEffectRecorded records the word afterwards
	if after.ABICode == nil || *after.ABICode != 1 {
		t.Fatalf("abi_code = %v, want 1: recording after the result is written is what keeps the status byte", after.ABICode)
	}

	before := &hostCallDispatch{}
	before.recordWordCode(1) // the pre-fix placement, before the switch
	before.setCode(0)        // setResultCallOutcome's failed branch overwrites it
	if before.ABICode == nil || *before.ABICode != 0 {
		t.Fatal("the pre-fix order did not overwrite the code, so the assertion above proves nothing about ordering")
	}
}

// The classifier's `code` flag (engine/hostcalltrace_sources.go), which is what makes a callback that records a
// success code report `flag_sources.abi_code`. It was added with recordWordCode and had no test: the flag is descriptive
// metadata today (the runner consults Refused/Stop/Suspends, and abi_code only through a default-true fallback), so a
// regression in it changes no verdict and would be found by nothing.
//
// Two fixtures, one difference: the only edit is the recordWordCode call. That is the known-negative and known-positive
// of the flag itself rather than of two unrelated callbacks.
func TestClassifierSeesARecordedSuccessCode(t *testing.T) {
	const wit = `package fixture;
interface callbacks {
    coded: func() -> string;
    uncoded: func() -> string;
}
world fixture-world {
    export run: func() -> u32;
}`
	source := func(dispatchBody string) []byte {
		return []byte(`package engine

var witTypeMap = map[string]map[string]cbType{
	"fixtures": {
		"coded":   cbCoded,
		"uncoded": cbUncoded,
	},
}

func goComponentCallback() error {
	switch entry.typ {
	case cbCoded:
		return entry.backend.dispatchCoded()
	case cbUncoded:
		return entry.backend.dispatchUncoded()
	}
	return nil
}

func (b *wasmtimeBackend) dispatchCoded() error {
	` + dispatchBody + `
	return nil
}

func (b *wasmtimeBackend) dispatchUncoded() error {
	setResultString(results, nresults, "", b.traceDispatch())
	return nil
}
`)
	}
	classify := func(t *testing.T, body string) map[string]HostCallFlagSources {
		t.Helper()
		sources, _, err := ClassifyHostCallTraceSourcesForTest(
			map[string][]byte{"fixture.go": source(body)}, []byte(wit), nil)
		if err != nil {
			t.Fatal(err)
		}
		return sources
	}

	withCode := classify(t, `trace := b.traceDispatch()
	trace.recordWordCode(uint64(packed))
	setResultString(results, nresults, "", trace)`)
	if !withCode["wit:coded"].ABICode {
		t.Fatalf("abi_code = false for a callback that calls recordWordCode: %+v", withCode["wit:coded"])
	}
	// It is an abi_code source and never a stop source: the word's low bits are a code, not a sentinel.
	if withCode["wit:coded"].Stop {
		t.Fatalf("a recordWordCode callback was classified as a stop source: %+v", withCode["wit:coded"])
	}
	// Known-positive for the fixture itself: without the call the same callback is NOT an abi_code source, so the
	// assertion above is about the call rather than about a flag that is always true.
	withoutCode := classify(t, `setResultString(results, nresults, "", b.traceDispatch())`)
	if withoutCode["wit:coded"].ABICode {
		t.Fatalf("abi_code = true without recordWordCode, so the fixture cannot show the flag: %+v", withoutCode["wit:coded"])
	}
}
