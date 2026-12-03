//go:build cgo

package engine

// cleat#4539, the spike's item 4: the hazard in a design that makes a poll cross "any [plugin_call found:false, await_signals] pairs" at the end of a history.
//
// A guest that polls, then makes its OWN PluginCall claim and its OWN AwaitSignals leaves the rows the loop in wait_for_event.go also writes. If the two
// histories are the same, a hook that crosses such pairs cannot tell the guest's own call from the loop's. Part 1 records both histories with a real guest
// (testdata/updatewaitforevent, {"mode":"own"} against the default WaitForEvent) and compares them field by field, with reflect, so a field added to
// EventRecord later is compared too. Part 2 measures what an update does today in each shape.
//
// The entry's input is not recorded in either history (READ: no EventRecord field holds it, and the execute path records no row of its own), so the
// mode string cannot be what a field comparison would show.

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// uwfeFieldDiffs lists the EventRecord fields on which two rows differ, by name, ignoring none.
func uwfeFieldDiffs(a, b EventRecord) []string {
	var out []string
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	for i := 0; i < va.NumField(); i++ {
		if !reflect.DeepEqual(va.Field(i).Interface(), vb.Field(i).Interface()) {
			out = append(out, va.Type().Field(i).Name)
		}
	}
	return out
}

// uwfeChain is computeEventChecksum chained over a history, the content hash the store keeps per row.
func uwfeChain(h []EventRecord) []string {
	prev := ""
	out := make([]string, len(h))
	for i, r := range h {
		prev = computeEventChecksum(r, prev)
		out[i] = prev
	}
	return out
}

func TestAGuestsOwnClaimAndAwaitWriteTheRowsTheWaitForEventLoopWrites(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)

	fresh := func(mode string) []EventRecord {
		w := uwfeNewWorld(t, wasm, rt, wt, mode)
		wk, _ := w.segment(0)
		if len(wk.Rows) == 0 || wk.Done {
			t.Fatalf("PRECONDITION FAILED: mode %q: the fresh segment appended %v, done=%v", mode, wk.Rows, wk.Done)
		}
		return w.hist
	}
	loop, own := fresh(""), fresh("own")

	t.Logf("WaitForEvent rows: %s", uwfeRowTypes(loop))
	t.Logf("own-call rows:     %s", uwfeRowTypes(own))
	if len(loop) != len(own) {
		t.Fatalf("the two histories have %d and %d rows: %s versus %s. They are distinguishable by length alone", len(loop), len(own), uwfeRowTypes(loop), uwfeRowTypes(own))
	}
	var distinguishing []string
	for i := range loop {
		// TimestampMs is the wall clock at the moment each segment recorded the row, so it is expected to differ and says nothing about the shapes.
		a, b := loop[i], own[i]
		a.TimestampMs, b.TimestampMs = 0, 0
		if d := uwfeFieldDiffs(a, b); len(d) > 0 {
			distinguishing = append(distinguishing, "row "+string(loop[i].EventType)+" #"+fmt.Sprint(i)+": "+strings.Join(d, ","))
		}
	}
	stripTS := func(h []EventRecord) []EventRecord {
		out := make([]EventRecord, len(h))
		copy(out, h)
		for i := range out {
			out[i].TimestampMs = 0
		}
		return out
	}
	lc, oc := uwfeChain(stripTS(loop)), uwfeChain(stripTS(own))
	t.Logf("per-row content-hash chain, WaitForEvent: %v", lc)
	t.Logf("per-row content-hash chain, own calls:    %v", oc)
	if len(distinguishing) > 0 || !reflect.DeepEqual(lc, oc) {
		t.Errorf("a field tells the two shapes apart: %v (chains equal: %v). Rows, WaitForEvent: %+v; own: %+v. Name the field and say why a hook could use it (cleat#4539 item 4)", distinguishing, reflect.DeepEqual(lc, oc), loop, own)
	}
}

// Part 2: where a poll sits, measured. Both shapes now deliver ({"", true}, {"own", true}): the spike measured {"", false} on develop (the loop's only poll sat in
// front of the first claim row, which it answers nothing on without consuming it), and cleat#4539 part 1 inverted that row, as the pin said a fix must. The loop
// delivers because the host returns "an update is pending" at the wake, and the SDK's poll then lands on the await row (check I, wait_for_event_interrupt.go).
// The guest's OWN claim and await still deliver through the SDK's AwaitSignals dispatch point. An update is created once each shape has suspended, and the run is woken at V=2000.
func TestAnUpdateCreatedWhileAGuestsOwnClaimAndAwaitAreSuspendedIsDeliveredAndSoIsOneWhileWaitForEventIs(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
	for _, tc := range []struct {
		mode          string
		wantDelivered bool
	}{
		{"", true},    // the loop: check I hands the SDK's poll the await row (READ: wait_for_event_interrupt.go; MEASURED by this test). It was false on develop before cleat#4539.
		{"own", true}, // the SDK's AwaitSignals dispatch point puts a poll in front of the last row, a wait row (READ: cleat/runtime_signals.go; MEASURED by this test)
	} {
		name := "waitforevent"
		if tc.mode == "own" {
			name = "own"
		}
		t.Run(name, func(t *testing.T) {
			w := uwfeNewWorld(t, wasm, rt, wt, tc.mode)
			w.segment(0)
			w.us.pending = append(w.us.pending, UpdateRequestInfo{RequestID: "r-4539", UpdateName: "bump", Payload: `{}`, PromiseID: "p-4539"})
			wk, _ := w.segment(2000)
			delivered := len(w.us.resolved) > 0
			t.Logf("shape %s: update created at +0ms, woken at +2000ms: delivered=%v, appended %v, claim calls %d, history %s", name, delivered, wk.Rows, wk.Claims, uwfeRowTypes(w.hist))
			if delivered != tc.wantDelivered {
				t.Errorf("shape %s: delivered=%v, want %v. appended %v", name, delivered, tc.wantDelivered, wk.Rows)
			}
		})
	}
}
