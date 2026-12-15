package engine

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// cleat#5050. The seed, the claim stamp and the path digest all survive compaction, and a seed's strict parse is the one recogniser.

// T9b: for every event type pathFieldsByType names, the field set the digest reads survives compaction's extract and expand, so the digest of an
// expanded history equals the digest of the live one. A field the digest read and compaction dropped would make a compacted successor miss its carry.
func TestThePathDigestIsTheSameAfterACompactionRoundTrip(t *testing.T) {
	var hist []EventRecord
	for et, fields := range pathFieldsByType {
		if _, ok := eventTypeToCode[et]; !ok {
			t.Errorf("event type %q is in pathFieldsByType and has no compaction code", et)
			continue
		}
		rec := EventRecord{Step: len(hist), EventType: et, TimestampMs: 1_700_000_000_000}
		v := reflect.ValueOf(&rec).Elem()
		for _, f := range fields {
			fv := v.FieldByName(f)
			if !fv.IsValid() {
				t.Fatalf("pathFieldsByType names %s.%s, which is not an EventRecord field", et, f)
			}
			if !setProbeValue(fv) {
				t.Fatalf("cannot probe field %s of %s (kind %s): extend the probe", f, et, fv.Kind())
			}
		}
		hist = append(hist, rec)
	}
	for i := range hist {
		hist[i].Step = i
	}
	cs, err := extractCompactionStateFrom(nil, hist)
	if err != nil {
		t.Fatalf("extractCompactionStateFrom: %v", err)
	}
	expanded := buildFullHistoryFromCompaction(nil, cs)
	if len(expanded) != len(hist) {
		t.Fatalf("expanded %d records from %d", len(expanded), len(hist))
	}
	for i := range hist {
		if got, want := string(pathRecordOf(&expanded[i])), string(pathRecordOf(&hist[i])); got != want {
			t.Errorf("%s: the path projection changed across compaction:\n  live     %s\n  expanded %s", hist[i].EventType, want, got)
		}
	}
	if waitPathDigest(expanded) != waitPathDigest(hist) {
		t.Error("the digest of the expanded history differs from the live one")
	}
}

// T12 / T12b: a stamped claim keeps its stamp through compaction, and an intact seed is still recognised after the expansion drops its Service and Op.
func TestACompactedSeededRunStillCarriesItsSeedAndItsStamp(t *testing.T) {
	const D = int64(1_900_000_000_000)
	seed := waitTestSeed(t, waitTestEntry(D))
	claim := pluginClaimRecord(1, `{"found":false}`)
	claim.WaitDeadlineMs = D
	hist := []EventRecord{seed, claim}
	cs, err := extractCompactionStateFrom(nil, hist)
	if err != nil {
		t.Fatalf("extractCompactionStateFrom: %v", err)
	}
	expanded := buildFullHistoryFromCompaction(nil, cs)
	if waits := carriedWaitsFrom(expanded); len(waits) != 1 || waits[0].DeadlineMs != D {
		t.Fatalf("the expanded history's seed = %+v (first row %+v), want the owed entry", waits, expanded[0])
	}
	if expanded[0].Service != "" || expanded[0].Op != "" {
		t.Logf("note: the expansion kept Service/Op (%q/%q); recognition does not read them either way", expanded[0].Service, expanded[0].Op)
	}
	if expanded[1].WaitDeadlineMs != D {
		t.Fatalf("the claim's stamp = %d after compaction, want %d", expanded[1].WaitDeadlineMs, D)
	}
	// Both executors bind the seed from the expansion.
	s := &execSession{engine: NewEngine(nil, &mockCaller{})}
	s.bindCarriedWaits(expanded)
	if len(s.rolloverWaits) != 1 || s.seedRows != 1 || s.engine.quotaExemptRows.Load() != 1 {
		t.Fatalf("bound %d waits, seedRows %d, exempt %d", len(s.rolloverWaits), s.seedRows, s.engine.quotaExemptRows.Load())
	}
	// An unseeded history binds nothing and resets the exemption.
	s.bindCarriedWaits([]EventRecord{claim})
	if s.rolloverWaits != nil || s.seedRows != 0 || s.engine.quotaExemptRows.Load() != 0 {
		t.Fatal("an unseeded history left the seed bookkeeping set")
	}
}

// T12c: undecidedCarry, the deferral's predicate, on its rows.
func TestUndecidedCarryDecidesByTheRecordedVisibleCount(t *testing.T) {
	seedAt := func(pathLen int) EventRecord {
		e := waitTestEntry(1_900_000_000_000)
		e.PathLen = pathLen
		b, _ := json.Marshal(waitDeadlineCarry{V: 1, Waits: []carriedWait{e}})
		return EventRecord{Step: 0, EventType: EventTypeAdminAction, Request: string(b)}
	}
	rows := func(seed EventRecord, n int) []EventRecord {
		out := []EventRecord{seed}
		for i := 1; i <= n; i++ {
			out = append(out, EventRecord{Step: i, EventType: EventTypeCall, Service: "svc", Op: "op"})
		}
		return out
	}
	for _, tc := range []struct {
		name          string
		pathLen, rows int
		undecided     bool
	}{
		{"claim not recorded yet", 10, 10, true}, // 10 visible rows, the claim is the 11th
		{"claim just recorded", 10, 11, false},
		{"well past", 10, 500, false},
		{"path_len 0, first claim not yet recorded", 0, 0, true},
		{"path_len 0, first claim recorded", 0, 1, false},
	} {
		_, visible, got := undecidedCarry(nil, rows(seedAt(tc.pathLen), tc.rows))
		if got != tc.undecided {
			t.Errorf("%s: undecided=%v (visible %d), want %v", tc.name, got, visible, tc.undecided)
		}
	}
	// No seed, a malformed seed and an operator's own audit row never defer.
	if _, _, got := undecidedCarry(nil, []EventRecord{{EventType: EventTypeCall}}); got {
		t.Error("an unseeded run was deferred")
	}
	if _, _, got := undecidedCarry(nil, []EventRecord{{EventType: EventTypeAdminAction, Request: `{"v":1,"waits":[]}`}}); got {
		t.Error("a malformed seed was deferred")
	}
	if _, _, got := undecidedCarry(nil, []EventRecord{{EventType: EventTypeAdminAction, Service: "operator", Op: "force_fail", Err: "x"}}); got {
		t.Error("an operator's audit row was taken for a seed")
	}
	// A state a build before this change truncated has lost its seed: nothing to protect.
	if _, _, got := undecidedCarry(&CompactionState{Summary: &TruncationSummary{TruncatedCount: 3}}, rows(seedAt(10), 5)); got {
		t.Error("a state with a recorded truncation was deferred")
	}
	// A state compacted before: the seed is its first compacted event, and the count includes its events.
	prev, err := extractCompactionStateFrom(nil, rows(seedAt(10), 5))
	if err != nil {
		t.Fatal(err)
	}
	if _, v, got := undecidedCarry(prev, []EventRecord{{Step: 6, EventType: EventTypeCall}}); !got || v != 6 {
		t.Errorf("a compacted seed: undecided=%v visible=%d, want true and 6", got, v)
	}
}

// T7: the strict parse, the builder and the seed row it makes.
func TestTheSeedParseIsStrictAndTheBuilderReadsNothing(t *testing.T) {
	good := waitTestEntry(1_900_000_000_000)
	ok := func(c waitDeadlineCarry) bool {
		b, _ := json.Marshal(c)
		_, parsed := parseWaitDeadlineCarry(string(b))
		return parsed
	}
	if !ok(waitDeadlineCarry{V: 1, Waits: []carriedWait{good}}) {
		t.Fatal("a valid carry does not parse")
	}
	bad := good
	bad.DeadlineMs = 0
	if ok(waitDeadlineCarry{V: 1, Waits: []carriedWait{bad}}) {
		t.Error("deadline_ms 0 parsed")
	}
	bad = good
	bad.PathSHA256 = "short"
	if ok(waitDeadlineCarry{V: 1, Waits: []carriedWait{bad}}) {
		t.Error("a short hash parsed")
	}
	bad = good
	bad.PathLen = maxCarriedPathLen + 1
	if ok(waitDeadlineCarry{V: 1, Waits: []carriedWait{bad}}) {
		t.Error("path_len above the bound parsed")
	}
	bad.PathLen = maxCarriedPathLen
	if !ok(waitDeadlineCarry{V: 1, Waits: []carriedWait{bad}}) {
		t.Error("path_len at the bound did not parse")
	}
	bad.PathLen = -1
	if ok(waitDeadlineCarry{V: 1, Waits: []carriedWait{bad}}) {
		t.Error("a negative path_len parsed")
	}
	if ok(waitDeadlineCarry{V: 2, Waits: []carriedWait{good}}) || ok(waitDeadlineCarry{V: 1}) {
		t.Error("a wrong version or an empty list parsed")
	}
	many := waitDeadlineCarry{V: 1}
	for i := 0; i <= maxCarriedWaits; i++ {
		many.Waits = append(many.Waits, good)
	}
	if ok(many) {
		t.Errorf("%d entries parsed", len(many.Waits))
	}
	if _, parsed := parseWaitDeadlineCarry(`{"v":1,"waits":[],"extra":1}`); parsed {
		t.Error("an unknown field parsed")
	}
	if _, parsed := parseWaitDeadlineCarry(`{"v":1,"waits":[]} trailing`); parsed {
		t.Error("trailing data parsed")
	}

	// The builder: an explicit continuation (nothing owed) and a missing record return no row; an unparseable owed list returns no row.
	if got := continueAsNewSeed(t.Context(), nil, "P", []EventRecord{{EventType: EventTypeContinueAsNew, NewInput: "{}"}}); got != nil {
		t.Errorf("an explicit continuation was given a seed: %+v", got)
	}
	if got := continueAsNewSeed(t.Context(), nil, "P", nil); got != nil {
		t.Errorf("no continuation record, yet a seed: %+v", got)
	}
	if got := continueAsNewSeed(t.Context(), nil, "P", []EventRecord{{EventType: EventTypeContinueAsNew, WaitDeadlinesOwed: "not json"}}); got != nil {
		t.Errorf("an unparseable owed list was given a seed: %+v", got)
	}
	// The LAST continuation wins, and the seed row is an audit row at step 0 whose request is the owed list verbatim.
	b, _ := json.Marshal(waitDeadlineCarry{V: 1, Waits: []carriedWait{good}})
	row := continueAsNewSeed(t.Context(), nil, "P", []EventRecord{
		{EventType: EventTypeContinueAsNew, WaitDeadlinesOwed: "stale"},
		{EventType: EventTypeContinueAsNew, WaitDeadlinesOwed: string(b)},
		{EventType: EventTypeDefer},
	})
	if len(row) != 1 || row[0].Step != 0 || row[0].EventType != EventTypeAdminAction || row[0].Request != string(b) || !strings.Contains(row[0].Err, "cleat#5050") {
		t.Fatalf("seed = %+v", row)
	}
	// The record from the context is used only when the segment has none.
	ctx := WithContinuationRecordFrom(t.Context(), []EventRecord{{EventType: EventTypeContinueAsNew, WaitDeadlinesOwed: string(b)}})
	if got := continueAsNewSeed(ctx, nil, "P", nil); len(got) != 1 {
		t.Errorf("the crash-window record in the context gave %d rows", len(got))
	}
	if got := continueAsNewSeed(ctx, nil, "P", []EventRecord{{EventType: EventTypeContinueAsNew}}); got != nil {
		t.Errorf("the context's record overrode the segment's own explicit continuation: %+v", got)
	}
}

// T11: a seeded run's clock is the clock it would have without the seed; an unseeded run with a leading operator row is anchored as before.
func TestASeedDoesNotMoveASuccessorsClock(t *testing.T) {
	e := NewEngine(nil, &mockCaller{})
	seed := waitTestSeed(t, waitTestEntry(1_900_000_000_000))
	seed.TimestampMs = 1_000
	call := EventRecord{Step: 1, EventType: EventTypeCall, Service: "svc", Op: "op", TimestampMs: 5_000}
	if got := e.seedNowMs([]EventRecord{seed, call}); got != 5_000 {
		t.Errorf("a seeded run anchors at %d, want its first real record's 5000", got)
	}
	// With nothing after the seed the clock is the real one, as for a run with an empty history.
	if got := e.seedNowMs([]EventRecord{seed}); got == 1_000 {
		t.Error("a successor holding only its seed anchored at the predecessor's timestamp")
	}
	// An operator's audit row at step 0 anchors exactly as before (cleat#4535).
	audit := EventRecord{Step: 0, EventType: EventTypeAdminAction, Service: "operator", Op: "re_replay", TimestampMs: 1_000}
	if got := e.seedNowMs([]EventRecord{audit, {Step: 1, EventType: EventTypeCall, TimestampMs: 5_000}}); got != 1_000 {
		t.Errorf("an unseeded run's leading audit row anchors at %d, want 1000 as before", got)
	}
}
