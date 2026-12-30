package engine

// cleat#4318: the permanent compaction refusals carry ErrCompactionRefused, and a
// transient failure never does. The worker parks on the sentinel alone.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func denseEvents(n, from int) []EventRecord {
	ev := make([]EventRecord, n)
	for i := range ev {
		ev[i] = EventRecord{Step: from + i, EventType: "call"}
	}
	return ev
}

// Not parallel: the code-no-arm case registers a type in the package-level
// eventTypeToCode map and removes it on cleanup.
func TestEveryPermanentCompactionRefusalCarriesTheSentinel(t *testing.T) {
	check := func(t *testing.T, err error, text string) {
		t.Helper()
		if err == nil {
			t.Fatal("no error, want a refusal")
		}
		if !errors.Is(err, ErrCompactionRefused) {
			t.Fatalf("a permanent refusal does not carry ErrCompactionRefused, so the worker will not park it: %v", err)
		}
		if !strings.Contains(err.Error(), text) {
			t.Fatalf("error %q does not contain %q: this subtest reached a different refusal than the one it names", err, text)
		}
	}

	t.Run("no-code", func(t *testing.T) {
		const typ = EventType("cleat-4318-unmapped")
		_, err := extractCompactionStateFrom(nil, []EventRecord{{Step: 0, EventType: typ}})
		check(t, err, "has no compaction code")

		// Through CompactWorkflowHistory, which returns it by a bare `return err`.
		ev := denseEvents(30, 0)
		ev[0].EventType = typ
		m := &mockCompactStore{events: ev}
		err = CompactWorkflowHistory(context.Background(), m, "wf", 10, nil)
		check(t, err, "has no compaction code")
		if m.compactCount != 0 {
			t.Errorf("CompactHistory ran %d times for a refused compaction", m.compactCount)
		}
	})

	t.Run("code-no-arm", func(t *testing.T) {
		const typ = EventType("cleat-4318-code-without-arm")
		const code = 9999
		for _, c := range eventTypeToCode {
			if c == code {
				t.Fatalf("code %d is already used; pick another", code)
			}
		}
		eventTypeToCode[typ] = code
		t.Cleanup(func() { delete(eventTypeToCode, typ) })
		_, err := extractCompactionStateFrom(nil, []EventRecord{{Step: 0, EventType: typ}})
		check(t, err, "no field-copy arm")
	})

	t.Run("rows-state-mismatch", func(t *testing.T) {
		m := &mockCompactStore{
			events:                    denseEvents(30, 0),
			loadCompactionStateResult: &CompactionState{CompactedStep: 5},
		}
		err := CompactWorkflowHistory(context.Background(), m, "wf", 10, nil)
		check(t, err, "but its compaction state says")
		if m.compactCount != 0 {
			t.Errorf("CompactHistory ran %d times for a refused compaction", m.compactCount)
		}
	})
}

func TestATransientCompactionFailureDoesNotCarryTheSentinel(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name string
		m    *mockCompactStore
		ctx  context.Context
	}{
		{"loadState", &mockCompactStore{events: denseEvents(30, 0), loadCompactionStateErr: errors.New("connection reset")}, context.Background()},
		{"loadStateDecryption", &mockCompactStore{events: denseEvents(30, 0),
			loadCompactionStateErr: fmt.Errorf("load compaction state: %w", ErrPayloadDecryption)}, context.Background()},
		{"loadErr", &mockCompactStore{loadErr: errors.New("connection reset")}, context.Background()},
		{"compactErr", &mockCompactStore{events: denseEvents(30, 0), compactErr: errors.New("store error")}, context.Background()},
		// "deadlock" is retried; the cancelled context stops the retry at the
		// "context cancelled during retry" return.
		{"cancelledDuringRetry", &mockCompactStore{events: denseEvents(30, 0), compactErr: errors.New("deadlock detected")}, cancelled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CompactWorkflowHistory(tc.ctx, tc.m, "wf", 10, nil)
			if err == nil {
				t.Fatal("no error")
			}
			if errors.Is(err, ErrCompactionRefused) {
				t.Fatalf("a transient failure carries ErrCompactionRefused, so the worker would park a healthy run: %v", err)
			}
			if tc.name == "cancelledDuringRetry" && !strings.Contains(err.Error(), "context cancelled during retry") {
				t.Fatalf("did not reach the retry return: %v", err)
			}
			if tc.name == "loadStateDecryption" && !errors.Is(err, ErrPayloadDecryption) {
				t.Fatalf("lost ErrPayloadDecryption, which keeps its own park: %v", err)
			}
		})
	}
}

// The write-side half of the agreement between the candidate query and the
// refusal: compaction records a step in the column and a state whose
// firstRetainedStep is the same number. It says nothing about whether a dialect
// LOADS them back faithfully; the database test beside it does.
func TestTheStepCompactionRecordsIsTheFirstStepItsStateSaysItKeeps(t *testing.T) {
	ctx := context.Background()
	run := func(t *testing.T, prev *CompactionState, events []EventRecord) *CompactionState {
		t.Helper()
		m := &mockCompactStore{events: events, loadCompactionStateResult: prev}
		if err := CompactWorkflowHistory(ctx, m, "wf", 10, nil); err != nil {
			t.Fatalf("compaction refused: %v", err)
		}
		if m.compactCount != 1 {
			t.Fatalf("CompactHistory ran %d times, want 1", m.compactCount)
		}
		var cs CompactionState
		if err := json.Unmarshal(m.compactState, &cs); err != nil {
			t.Fatal(err)
		}
		if got := cs.firstRetainedStep(); got != m.compactStep || got != m.keepStep {
			t.Fatalf("state first retained step %d, column %d, keepStep %d: they must be one number", got, m.compactStep, m.keepStep)
		}
		return &cs
	}

	first := run(t, nil, denseEvents(30, 0))
	run(t, first, denseEvents(30, first.firstRetainedStep()))

	// A first pass past the cap stops at it (cleat#5059): the state is full, not truncated, and the number is still one.
	big := run(t, nil, denseEvents(DefaultMaxCompactedEvents+20+10, 0))
	if truncatedCompactedEvents(big) != 0 || len(big.Events) != DefaultMaxCompactedEvents {
		t.Fatalf("the pass past the cap left %d events with %d truncated, want %d and none", len(big.Events), truncatedCompactedEvents(big), DefaultMaxCompactedEvents)
	}

	// A state a build before cleat#5059 truncated (more than DefaultMaxCompactedEvents compacted events) still compacts, and the number is still one.
	legacy, _ := legacyTruncatedState(t, DefaultMaxCompactedEvents+20)
	run(t, legacy, denseEvents(30, legacy.firstRetainedStep()))
}
