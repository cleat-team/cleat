package engine

import (
	"sync/atomic"
	"testing"
)

// cleat#5050 review round 1: the path digest must separate two prefixes that differ only in a recorded RESULT that compaction preserves (a Fetch response,
// a SideEffect value, a lock outcome), because a guest can branch on it and reach two distinct waits with identical claim arguments at the same index.

func pathTakeAt(t *testing.T, owedPrefix, successorPrefix []EventRecord) (taken bool) {
	t.Helper()
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D - 1000)
	e := waitTestEntry(D)
	visible := 0
	for i := range owedPrefix {
		if !isOperatorAuditRow(&owedPrefix[i]) {
			visible++
		}
	}
	e.PathLen, e.PathSHA256 = visible, waitPathDigest(owedPrefix)
	hist := append([]EventRecord{waitTestSeed(t, e)}, successorPrefix...)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, hist)
	s.stepCount = len(hist) // the frontier is past the recorded prefix
	w := s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, 900_000, 0)
	return w.bounded
}

func TestACarriedDeadlineIsNotTakenAfterADifferentRecordedResult(t *testing.T) {
	fetch := func(resp string) []EventRecord {
		return []EventRecord{{Step: 1, EventType: EventTypeFetch, FetchMethod: "GET", FetchURL: "https://x/route", FetchResponse: resp}}
	}
	side := func(v string) []EventRecord {
		return []EventRecord{{Step: 1, EventType: EventTypeSideEffect, SideEffectResult: v}}
	}
	lock := func(n int) []EventRecord {
		return []EventRecord{{Step: 1, EventType: EventTypeAcquireLock, LockKey: "k", LockAcquired: n}}
	}
	for _, tc := range []struct {
		name       string
		owed, succ []EventRecord
		wantTaken  bool
	}{
		{"the same fetch result is the same path", fetch(`{"route":"a"}`), fetch(`{"route":"a"}`), true},
		{"a different fetch result is a different path", fetch(`{"route":"a"}`), fetch(`{"route":"b"}`), false},
		{"the same side effect is the same path", side("1"), side("1"), true},
		{"a different side effect is a different path", side("1"), side("2"), false},
		{"a different lock outcome is a different path", lock(1), lock(0), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pathTakeAt(t, tc.owed, tc.succ); got != tc.wantTaken {
				t.Fatalf("taken = %v, want %v", got, tc.wantTaken)
			}
		})
	}
}

// The unchanged-below-the-cap row, unseeded: a wait whose own window ends before the cap neither continues the run as new nor owes anything, and it
// records no carried stamp.
func TestAShortUnseededWaitOwesNothingAndRecordsNoStamp(t *testing.T) {
	var clock atomic.Int64
	clock.Store(1_000_000)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, nil)
	waitOnce(s, 50)
	if s.autoContinueAsNewTriggered {
		t.Fatal("a wait below the event cap triggered a continuation")
	}
	for _, r := range s.history {
		if r.EventType == EventTypeContinueAsNew || r.WaitDeadlineMs != 0 {
			t.Fatalf("an unseeded short wait recorded %+v", r)
		}
	}
}

// T8 support: once the seed is consumed the session's frontier is step 1, which is where the child-start-first row writes.
func TestASeededSuccessorsFrontierIsStepOne(t *testing.T) {
	var clock atomic.Int64
	clock.Store(1_000_000)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, waitTestEntry(1_900_000_000_000))})
	if s.stepCount != 1 {
		t.Fatalf("stepCount after the seed = %d, want 1", s.stepCount)
	}
}
