package engine

// cleat#5059. A compaction state that an earlier build truncated (its oldest events dropped past DefaultMaxCompactedEvents) cannot be replayed: the first calls' results exist
// nowhere. validateReplayHistory refuses it by name before any guest code runs; a state that was never truncated replays exactly as it always did; and CompactWorkflowHistory no
// longer writes a truncated state. None of this needs a DSN.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

// legacyTruncatedState is the state a build before cleat#5059 wrote for a run compacted past the cap: rows[:n-5] extracted in one pass, so DefaultMaxCompactedEvents events
// stay in the state and the rest (T = n-5-cap) are dropped. Its retained tail is rows[n-5:].
func legacyTruncatedState(t *testing.T, n int) (cs *CompactionState, rows []EventRecord) {
	t.Helper()
	rows = denseEvents(n, 0)
	cs, err := extractCompactionStateFrom(nil, rows[:n-5])
	if err != nil {
		t.Fatal(err)
	}
	if got, want := truncatedCompactedEvents(cs), n-5-DefaultMaxCompactedEvents; got != want || want <= 0 {
		t.Fatalf("PRECONDITION: the legacy state dropped %d events, want %d (> 0): the case would measure nothing", got, want)
	}
	return cs, rows
}

// writeTruncatedStateAsBeforeCleat5059 writes, through the real store, the state and the retained rows a build before cleat#5059 left for a run whose rows were all appended
// first and compacted in one pass at keepStep.
func writeTruncatedStateAsBeforeCleat5059(ctx context.Context, t *testing.T, store WorkflowStore, workflowID string, rows []EventRecord, keepStep int) *CompactionState {
	t.Helper()
	cs, err := extractCompactionStateFrom(nil, rows[:keepStep])
	if err != nil {
		t.Fatalf("extractCompactionStateFrom: %v", err)
	}
	if truncatedCompactedEvents(cs) == 0 {
		t.Fatal("PRECONDITION: the pass did not truncate, so it is not the state this helper stands for")
	}
	state, err := json.Marshal(cs)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CompactHistory(ctx, workflowID, state, keepStep, keepStep); err != nil {
		t.Fatalf("CompactHistory: %v", err)
	}
	return cs
}

// U1-U4: validateReplayHistory.
func TestValidateReplayHistoryRefusesATruncatedStateByName(t *testing.T) {
	t.Run("U1 untruncated and dense is accepted", func(t *testing.T) {
		if err := validateReplayHistory(denseEvents(5, 0), nil); err != nil {
			t.Fatalf("a dense history was refused: %v", err)
		}
		if err := validateReplayHistory(denseEvents(5, 0), &CompactionState{CompactedStep: 3}); err != nil {
			t.Fatalf("a dense history under an untruncated state was refused: %v", err)
		}
	})
	t.Run("U2 untruncated with a hole gives the density error, byte for byte", func(t *testing.T) {
		h := denseEvents(5, 0)
		h[3].Step = 7
		want := validateReplayStepDensity(h)
		got := validateReplayHistory(h, &CompactionState{CompactedStep: 2})
		if want == nil || got == nil || got.Error() != want.Error() || errors.Is(got, errReplayHistoryTruncated) {
			t.Fatalf("got %v, want the density error %v", got, want)
		}
	})
	cs, rows := legacyTruncatedState(t, DefaultMaxCompactedEvents+20)
	const dropped = 15
	tail := rows[len(rows)-5:]
	t.Run("U3 truncated and dense from T is refused by name", func(t *testing.T) {
		err := validateReplayHistory(buildFullHistoryFromCompaction(tail, cs), cs)
		if !errors.Is(err, errReplayHistoryTruncated) {
			t.Fatalf("got %v, want errReplayHistoryTruncated", err)
		}
		for _, want := range []string{fmt.Sprint(dropped), "steps 0..14", "starts at step 15"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal %q does not say %q", err, want)
			}
		}
	})
	t.Run("U4 truncated with another gap is a density error expecting step 15+i", func(t *testing.T) {
		h := buildFullHistoryFromCompaction(tail[:4], cs) // the last tail row is gone: no gap
		if err := validateReplayHistory(h, cs); !errors.Is(err, errReplayHistoryTruncated) {
			t.Fatalf("a shorter tail is still a truncated history: %v", err)
		}
		gapped := buildFullHistoryFromCompaction(append(append([]EventRecord{}, tail[:2]...), tail[3:]...), cs)
		err := validateReplayHistory(gapped, cs)
		if err == nil || errors.Is(err, errReplayHistoryTruncated) {
			t.Fatalf("a gap inside the retained tail returned %v, want a density error", err)
		}
		i := DefaultMaxCompactedEvents + 2 // the first record after the gap
		if want := fmt.Sprintf("event %d of %d carries step %d:", i, len(gapped), gapped[i].Step); !strings.Contains(err.Error(), want) ||
			!strings.Contains(err.Error(), fmt.Sprintf("where step %d's is expected", dropped+i)) {
			t.Fatalf("the density error %q does not name index %d expecting step %d", err, i, dropped+i)
		}
	})
}

// U5: the numbering of the rebuilt history.
func TestTheRebuiltHistoryCarriesTheStepsItsRecordsWereRecordedAt(t *testing.T) {
	cs, rows := legacyTruncatedState(t, DefaultMaxCompactedEvents+20)
	T := truncatedCompactedEvents(cs)
	tail := rows[len(rows)-5:]
	full := buildFullHistoryFromCompaction(tail, cs)
	for i := range cs.Events {
		if full[i].Step != i+T {
			t.Fatalf("prefix record %d carries step %d, want %d", i, full[i].Step, i+T)
		}
	}
	if got := full[len(cs.Events)].Step; got != cs.firstRetainedStep() {
		t.Fatalf("the first retained row carries step %d, the state says %d", got, cs.firstRetainedStep())
	}
	if err := validateReplayStepDensityFrom(full, T); err != nil {
		t.Fatalf("the rebuilt history is not continuous from step %d: %v", T, err)
	}
	// The untruncated control: the numbering is what it always was.
	plain, err := extractCompactionStateFrom(nil, denseEvents(30, 0))
	if err != nil {
		t.Fatal(err)
	}
	for i, rec := range buildFullHistoryFromCompaction(denseEvents(5, 30), plain) {
		if rec.Step != i {
			t.Fatalf("untruncated record %d carries step %d", i, rec.Step)
		}
	}
}

// C1: CompactWorkflowHistory stops at the cap.
func TestCompactWorkflowHistoryNeverWritesATruncatedState(t *testing.T) {
	ctx := context.Background()
	decode := func(t *testing.T, m *mockCompactStore) *CompactionState {
		t.Helper()
		var cs CompactionState
		if err := json.Unmarshal(m.compactState, &cs); err != nil {
			t.Fatal(err)
		}
		return &cs
	}
	t.Run("a first pass past the cap is clamped to it", func(t *testing.T) {
		m := &mockCompactStore{events: denseEvents(DefaultMaxCompactedEvents+30, 0)}
		if err := CompactWorkflowHistory(ctx, m, "wf", 10, nil); err != nil {
			t.Fatal(err)
		}
		cs := decode(t, m)
		if truncatedCompactedEvents(cs) != 0 || len(cs.Events) != DefaultMaxCompactedEvents || m.keepStep != DefaultMaxCompactedEvents || m.compactStep != DefaultMaxCompactedEvents {
			t.Fatalf("truncated %d, %d events, keepStep %d, column %d; want none, %d, %d, %d", truncatedCompactedEvents(cs), len(cs.Events), m.keepStep, m.compactStep,
				DefaultMaxCompactedEvents, DefaultMaxCompactedEvents, DefaultMaxCompactedEvents)
		}
	})
	t.Run("a state at the cap is refused by name and reads nothing", func(t *testing.T) {
		prev, err := extractCompactionStateFrom(nil, denseEvents(DefaultMaxCompactedEvents, 0))
		if err != nil {
			t.Fatal(err)
		}
		m := &mockCompactStore{events: denseEvents(30, DefaultMaxCompactedEvents), loadCompactionStateResult: prev}
		err = CompactWorkflowHistory(ctx, m, "wf", 10, nil)
		if !errors.Is(err, ErrCompactionAtCap) || !errors.Is(err, ErrCompactionRefused) {
			t.Fatalf("got %v, want both sentinels", err)
		}
		if m.compactCount != 0 || m.loadCount != 0 {
			t.Fatalf("compacted %d time(s) and loaded rows %d time(s), want neither", m.compactCount, m.loadCount)
		}
	})
	t.Run("a state below the cap takes exactly what fits", func(t *testing.T) {
		prev, err := extractCompactionStateFrom(nil, denseEvents(DefaultMaxCompactedEvents-3, 0))
		if err != nil {
			t.Fatal(err)
		}
		m := &mockCompactStore{events: denseEvents(30, DefaultMaxCompactedEvents-3), loadCompactionStateResult: prev}
		if err := CompactWorkflowHistory(ctx, m, "wf", 10, nil); err != nil {
			t.Fatal(err)
		}
		cs := decode(t, m)
		if len(cs.Events) != DefaultMaxCompactedEvents || truncatedCompactedEvents(cs) != 0 || m.keepStep != DefaultMaxCompactedEvents || m.compactStep != m.keepStep {
			t.Fatalf("%d events, truncated %d, keepStep %d, column %d; want %d, none, %d", len(cs.Events), truncatedCompactedEvents(cs), m.keepStep, m.compactStep,
				DefaultMaxCompactedEvents, DefaultMaxCompactedEvents)
		}
	})
	t.Run("a state a build before cleat#5059 truncated still compacts", func(t *testing.T) {
		prev, _ := legacyTruncatedState(t, DefaultMaxCompactedEvents+20)
		m := &mockCompactStore{events: denseEvents(30, prev.firstRetainedStep()), loadCompactionStateResult: prev}
		if err := CompactWorkflowHistory(ctx, m, "wf", 10, nil); err != nil {
			t.Fatal(err)
		}
		if got, was := truncatedCompactedEvents(decode(t, m)), truncatedCompactedEvents(prev); got <= was {
			t.Fatalf("truncated %d after the pass, %d before: the legacy state stopped compacting", got, was)
		}
	})
}

// E1/E2: the real entries, wasmtime and wazero, refuse a truncated state before any host call and still replay an untruncated one.
func TestAReplayOfATruncatedStateIsRefusedBeforeAnyGuestCall(t *testing.T) {
	ctx := context.Background()
	wasmBytes, err := os.ReadFile(buildFixtureWasm(t, "minimal-wf"))
	if err != nil {
		t.Fatal(err)
	}
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Close(ctx) })
	wt, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { wt.Close(ctx) })
	_, full, _, _, _, err := NewEngine(rt, &mockCaller{}, WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-full")).Execute(ctx, wasmBytes, "SimpleWorkflowShort", json.RawMessage(`{}`))
	if err != nil || len(full) != 10 {
		t.Fatalf("setup: %d records, err=%v", len(full), err)
	}
	engines := map[string]func(c *mockCaller, cs *CompactionState) *Engine{
		"wasmtime": func(c *mockCaller, cs *CompactionState) *Engine {
			return NewEngine(rt, c, WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-e1"), WithCompactionState(cs))
		},
		"wazero": func(c *mockCaller, cs *CompactionState) *Engine {
			return NewEngine(rt, c, WithWorkflowID("wf-e1"), WithCompactionState(cs))
		},
	}
	seed := waitTestSeed(t, waitTestEntry(1_900_000_000_000))
	for _, seeded := range []bool{false, true} {
		rows := append([]EventRecord{}, full...)
		if seeded {
			// A seed is the run's step 0, and the compaction that truncated the state dropped it with the rest of the front.
			rows = append([]EventRecord{seed}, rows...)
			for i := range rows {
				rows[i].Step = i
			}
		}
		prev, err := extractCompactionStateFrom(nil, rows[:6])
		if err != nil {
			t.Fatal(err)
		}
		// What a build before cleat#5059 would have written had the first two events been past the cap.
		legacy := *prev
		legacy.Events = prev.Events[2:]
		legacy.CompactedStep = prev.CompactedStep - 2
		legacy.Summary = &TruncationSummary{TruncatedCount: 2}
		for name, newEngine := range engines {
			t.Run(fmt.Sprintf("%s/seeded=%v", name, seeded), func(t *testing.T) {
				caller := &mockCaller{}
				_, _, _, _, _, err := newEngine(caller, &legacy).Replay(ctx, wasmBytes, "SimpleWorkflowShort", json.RawMessage(`{}`), rows[6:])
				if !errors.Is(err, errReplayHistoryTruncated) || !strings.Contains(err.Error(), "replay refused") {
					t.Fatalf("a truncated state replayed with err=%v, want a refusal by name", err)
				}
				if len(caller.calls) != 0 {
					t.Fatalf("the refused replay made %d host call(s)", len(caller.calls))
				}
				// E2, the control: the same rows compacted without truncation replay. On wasmtime only: this fixture is a core module the wazero dev runtime cannot
				// enter, and what the wazero arm is for is the refusal above.
				if name != "wasmtime" {
					return
				}
				if _, _, _, _, _, err := newEngine(&mockCaller{}, prev).Replay(ctx, wasmBytes, "SimpleWorkflowShort", json.RawMessage(`{}`), rows[6:]); err != nil {
					t.Fatalf("the untruncated state did not replay: %v", err)
				}
			})
		}
	}
}

// TestAReplayOfATruncatedStateIsRefusedBeforeATrappingStart pins the ordering in executeCompiled deterministically (cleat#5288). The guest's _start traps at once, so
// starting it before the replay refusals turns the answer into "host: init module: host: _start failed"; validating first (the current order) answers with the
// truncated-state refusal every time, with or without -race. Without this test only the scheduled -race job caught a revert, and only about a third of the time.
func TestAReplayOfATruncatedStateIsRefusedBeforeATrappingStart(t *testing.T) {
	ctx := context.Background()
	cs, rows := legacyTruncatedState(t, DefaultMaxCompactedEvents+20)
	tail := rows[len(rows)-5:]
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Close(ctx) })
	eng := NewEngine(rt, &mockCaller{}, WithWorkflowID("wf-5288-trapping-start"), WithCompactionState(cs))
	_, _, _, _, _, err = eng.Replay(ctx, wasmStartTraps(), "SimpleWorkflowShort", json.RawMessage(`{}`), tail)
	if err == nil {
		t.Fatal("a truncated state replayed against a trapping _start with no error")
	}
	if strings.Contains(err.Error(), "init module") || strings.Contains(err.Error(), "_start failed") {
		t.Fatalf("the guest was started before the truncated-state refusal: %v", err)
	}
	if !errors.Is(err, errReplayHistoryTruncated) || !strings.Contains(err.Error(), "replay refused") {
		t.Fatalf("a truncated state replayed against a trapping _start returned %v, want the refusal by name", err)
	}
}
