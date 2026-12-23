package engine

// A contended set_scope inside a defer drain answers the stop word (cleat#5191). Before it, the call armed the suspension and returned the previous
// scope, an ordinary word, and a drain is exempt from the refusal of the NEXT call (suspendedAlready), so a guest drain ran its later cleanup bodies
// past a scope another workflow held. Outside a drain the next call is refused, so the ordinary word stayed (E2 holds it). The gate reads the
// drain BEFORE the suspension is armed, because a continue-as-new drain is exempt only while its suspension is still the continue-as-new (E1).

import (
	"context"
	"testing"
	"time"
)

const contendedScopeReason = "virtual object scope vo:order:o1 held by another workflow"

// contendedScopeSession is a session whose store reports vo:order:o1 as held by another workflow. replay=true is the arrival at the replay
// frontier (an empty history); history, when given, is what the replay reads first.
func contendedScopeSession(replay bool, history []EventRecord) *execSession {
	s := &execSession{
		engine: NewEngine(nil, nil, WithWorkflowID("contended-scope"), WithConcurrencyKeyStore(&acquireNotAcquiredStore{})), workflowID: "contended-scope",
		nowMs: time.Now().UnixMilli(), deferrals: map[string]string{}, queryState: map[string]string{}, isReplay: replay, history: history,
	}
	return s
}

// assertContendedScopeRefused is what every contended call leaves behind, whatever word it answered: one recorded attempt carrying the error,
// the exact suspension, and no scope held.
func assertContendedScopeRefused(t *testing.T, s *execSession, wantEvents int) {
	t.Helper()
	if len(s.history) != wantEvents {
		t.Fatalf("%d event(s) recorded, want %d", len(s.history), wantEvents)
	}
	if ev := s.history[len(s.history)-1]; ev.EventType != EventTypeScopeAcquired || ev.ScopeKey != "vo:order:o1" || ev.Err == "" {
		t.Fatalf("the last recorded event is %+v, want a scope_acquired for vo:order:o1 carrying the error", ev)
	}
	if s.suspendErr == nil || s.suspendErr.Reason != contendedScopeReason || !s.suspendErr.Until.Equal(time.UnixMilli(s.nowMs).Add(5*time.Second)) {
		t.Fatalf("suspension %+v, want reason %q and Until nowMs+5s", s.suspendErr, contendedScopeReason)
	}
	if s.scopeSet || len(s.heldScopes) != 0 {
		t.Fatalf("scopeSet %v, held %v: a scope the host refused was recorded as held", s.scopeSet, s.heldScopes)
	}
	if len(s.stepViolations) != 0 {
		t.Fatalf("a spec reported itself in violation: %v", s.stepViolations)
	}
}

func TestAContendedSetScopeAnswersTheStopWordInADeferDrain(t *testing.T) {
	ctx := context.Background()
	for _, replay := range []bool{false, true} {
		arrival := map[bool]string{false: "fresh", true: "at the replay frontier"}[replay]
		for _, d := range []struct {
			name  string
			setup func(s *execSession)
		}{
			{"the host's drain", func(s *execSession) { s.inDeferDrain = true }},
			{"a guest drain that began unsuspended", func(s *execSession) { s.SetDeferPhase(ctx, true) }},
			// The case the order matters for: the drain is exempt only while the suspension is the continue-as-new, and the call replaces it.
			{"a guest drain after a continue-as-new", func(s *execSession) {
				s.suspendErr = &SuspendError{Reason: "continue_as_new"}
				s.SetDeferPhase(ctx, true)
			}},
		} {
			t.Run(arrival+", "+d.name, func(t *testing.T) {
				s := contendedScopeSession(replay, nil)
				d.setup(s)
				if got := s.SetScope(ctx, nil, "order", "o1", 0, 0); got != callSuspendSentinel {
					t.Fatalf("answered %#x, want the suspend sentinel %#x", got, callSuspendSentinel)
				}
				assertContendedScopeRefused(t, s, 1)
			})
		}
	}
}

// The control: the same contended call outside a drain answers the ordinary word (errCode 0, the previous scope's length), and the next call is
// refused by suspendedAlready. A drain that is not exempt (one begun after a wait suspension) never reaches the contended branch at all.
func TestAContendedSetScopeOutsideADeferDrainStillAnswersTheOrdinaryWord(t *testing.T) {
	ctx := context.Background()
	for _, replay := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "at the replay frontier"}[replay], func(t *testing.T) {
			s := contendedScopeSession(replay, nil)
			if got := s.SetScope(ctx, nil, "order", "o1", 0, 0); got != packSimpleResult(0, 0) {
				t.Fatalf("answered %#x, want the ordinary word %#x", got, packSimpleResult(0, 0))
			}
			assertContendedScopeRefused(t, s, 1)
			// The next call is the one that is refused.
			if got := s.SetScope(ctx, nil, "order", "o2", 0, 0); got != callSuspendSentinel || len(s.history) != 1 {
				t.Fatalf("the next call answered %#x with %d event(s), want the refusal and no new event", got, len(s.history))
			}
		})
	}
	t.Run("a drain begun after a wait suspension is refused before the contended branch", func(t *testing.T) {
		s := contendedScopeSession(false, nil)
		first := &SuspendError{Reason: "waiting"}
		s.suspendErr = first
		s.SetDeferPhase(ctx, true)
		if got := s.SetScope(ctx, nil, "order", "o1", 0, 0); got != callSuspendSentinel || len(s.history) != 0 || s.suspendErr != first {
			t.Fatalf("answered %#x with %d event(s) and suspension %+v, want the sentinel from the refusal alone", got, len(s.history), s.suspendErr)
		}
	})
}

// A replay of a recorded failed attempt whose store is still contended stops the drain again, and records a second attempt.
func TestAReplayIntoAStillContendedScopeInADeferDrainStopsAgain(t *testing.T) {
	ctx := context.Background()
	s := contendedScopeSession(true, []EventRecord{scopeRec(0, "vo:order:o1", "scope held by another workflow")})
	s.SetDeferPhase(ctx, true)
	if got := s.SetScope(ctx, nil, "order", "o1", 0, 0); got != callSuspendSentinel {
		t.Fatalf("answered %#x, want the suspend sentinel %#x", got, callSuspendSentinel)
	}
	assertContendedScopeRefused(t, s, 2)
}
