package engine

import (
	"context"
	"testing"
	"time"
)

// Replay left a cleared scope in heldScopes, so end-of-segment cleanup
// released a concurrency key the workflow had explicitly given up.
//
// SetScope has a fresh path and a replay path. Clearing a scope
// (objectType == "" && instanceKey == "") does two things on the fresh path,
// via ClearScope: it releases the key on the concurrency-key store, and it
// splices the key out of s.heldScopes. The replay path zeroed the four scope
// fields inline and did neither -- correctly skipping the release, which is a
// side effect that already happened, but also skipping the bookkeeping, which
// every replay of that step owes.
//
// The leftover entry is not inert. releaseHeldScopes runs at the end of every
// execution and releases everything in the slice. Virtual objects use these
// keys to serialise access to one object instance, so once another workflow
// has acquired vo:<type>:<key> in the interval, this workflow's cleanup
// releases *that* workflow's lock, and two workflows are inside the same
// virtual object at once.
//
// Measured 2026-09-01, the same workflow driven both ways:
//
//	FRESH  after acquire+clear: heldScopes=[]string(nil)          scopeSet=false
//	REPLAY after acquire:       heldScopes=[]string{"vo:cart:c1"} scopeSet=true
//	REPLAY after clear:         heldScopes=[]string{"vo:cart:c1"} scopeSet=false
//
// Same class as IMPROVEMENT-PLAN 3.66: the fresh path mutates Go-side session
// state alongside recordEvent, and the replay branch reproduces the event but
// not the state. Found by auditing every execSession method for that shape
// after 3.66; these are the two instances of it.
//
// From cleat#4704 (2026-12-08) the replay path releases a clear made at the replay frontier, and only a clear behind the frontier skips the
// release. The measured table above is the behaviour before that and is left as it was.

// recordingKeyStore records which concurrency keys were released, so the
// tests can assert the thing that actually matters -- which locks this
// workflow frees -- rather than the length of a slice.
type recordingKeyStore struct{ released []string }

func (r *recordingKeyStore) AcquireConcurrencyKey(ctx context.Context, key, workflowID string, ttl time.Duration) (bool, error) {
	return true, nil
}

func (r *recordingKeyStore) ReleaseConcurrencyKey(ctx context.Context, key, workflowID string) (bool, error) {
	r.released = append(r.released, key)
	return true, nil
}

func scopeSession(t *testing.T) (*execSession, *recordingKeyStore) {
	t.Helper()
	s := newTestExecSession()
	store := &recordingKeyStore{}
	s.engine.concurrencyKeyStore = store
	return s, store
}

// TestReplayDoesNotReleaseAScopeItAlreadyCleared is the regression test.
//
// It asserts on releases rather than on heldScopes, because a release is the
// externally visible act: freeing vo:cart:c1 while another workflow holds it
// is what lets two workflows into the same virtual object.
//
// From cleat#4704 the replay branch is taken only for a clear behind the replay frontier, so the history carries a second record this test
// never consumes, which puts the clear there. A clear at the frontier releases: see
// TestAClearAtTheReplayFrontierReleasesOnceAndCleanupDoesNotReleaseAgain.
func TestReplayDoesNotReleaseAScopeItAlreadyCleared(t *testing.T) {
	ctx := context.Background()

	s, store := scopeSession(t)
	s.isReplay = true
	s.history = []EventRecord{
		{Step: 0, EventType: EventTypeScopeAcquired, ScopeKey: "vo:cart:c1"},
		{Step: 1, EventType: EventTypeScopeAcquired, ScopeKey: "vo:order:o9"},
	}

	s.SetScope(ctx, nil, "cart", "c1", 0, 0)
	if len(s.heldScopes) != 1 {
		t.Fatalf("the replayed acquisition did not record the held scope: %#v\n\n"+
			"Then the clear below has nothing to forget and this test is vacuous.", s.heldScopes)
	}
	if !s.isReplay {
		t.Fatal("the acquisition fell through to the fresh path, so the replay " +
			"clear branch under test never ran")
	}
	if s.stepCount >= len(s.history) {
		t.Fatalf("PRECONDITION: stepCount %d is not behind len(history) %d, so the clear is at the frontier and releases; this test would be vacuous",
			s.stepCount, len(s.history))
	}

	s.SetScope(ctx, nil, "", "", 0, 0)
	s.releaseHeldScopes(ctx)

	if len(store.released) != 0 {
		t.Errorf("replay released %v; it must release nothing.\n\n"+
			"The segment that originally ran this step already released the key "+
			"when the workflow cleared the scope. Releasing it again at the end "+
			"of a replayed segment frees whatever workflow holds that virtual "+
			"object now.", store.released)
	}
	if s.scopeSet {
		t.Error("scope is still set after clearing it on the replay path")
	}
}

// A clear at the replay frontier is new work: it releases once, and end-of-segment cleanup then has nothing left to release. This is the old shape
// of TestReplayDoesNotReleaseAScopeItAlreadyCleared under the rule cleat#4704 set. It shows one release in one session, and that a trailing
// operator audit row does not keep the clear behind the frontier (skipOperatorAuditRows consumes it with the acquisition, replayer.go). It does
// not show that a second release across two segments is a store no-op; that is read from the store's holder match.
func TestAClearAtTheReplayFrontierReleasesOnceAndCleanupDoesNotReleaseAgain(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		history []EventRecord
	}{
		{"history is the acquisition", []EventRecord{{Step: 0, EventType: EventTypeScopeAcquired, ScopeKey: "vo:cart:c1"}}},
		{"an operator audit row follows the acquisition", []EventRecord{
			{Step: 0, EventType: EventTypeScopeAcquired, ScopeKey: "vo:cart:c1"},
			{Step: 1, EventType: EventTypeAdminAction},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, store := scopeSession(t)
			s.isReplay = true
			s.history = tc.history
			s.SetScope(ctx, nil, "cart", "c1", 0, 0)
			if !(s.isReplay && s.stepCount == len(s.history) && len(s.heldScopes) == 1) {
				t.Fatalf("PRECONDITION: want the session replaying at the frontier holding one scope, got isReplay %v, stepCount %d of %d, held %v "+
					"(on the audit-row case that means skipOperatorAuditRows did not consume the row)", s.isReplay, s.stepCount, len(s.history), s.heldScopes)
			}
			s.SetScope(ctx, nil, "", "", 0, 0)
			s.releaseHeldScopes(ctx)
			if len(store.released) != 1 || store.released[0] != "vo:cart:c1" {
				t.Fatalf("released %v, want exactly [vo:cart:c1]: one release from the clear and none from cleanup (cleat#4704)", store.released)
			}
		})
	}
}

// TestFreshClearReleasesExactlyOnce pins the behaviour replay is supposed to
// be reproducing, so "replay releases nothing" cannot become correct by the
// fresh path forgetting to release at all.
func TestFreshClearReleasesExactlyOnce(t *testing.T) {
	ctx := context.Background()
	s, store := scopeSession(t)

	s.SetScope(ctx, nil, "cart", "c1", 0, 0)
	if len(s.heldScopes) != 1 {
		t.Fatalf("fresh acquisition did not record the held scope: %#v", s.heldScopes)
	}

	s.SetScope(ctx, nil, "", "", 0, 0)
	if got := len(store.released); got != 1 {
		t.Fatalf("clearing a scope released %d keys, want 1: %v", got, store.released)
	}
	if store.released[0] != "vo:cart:c1" {
		t.Errorf("released %q, want %q", store.released[0], "vo:cart:c1")
	}

	s.releaseHeldScopes(ctx)
	if got := len(store.released); got != 1 {
		t.Errorf("end-of-segment cleanup released the key a second time: %v\n\n"+
			"ClearScope must forget it as well as release it.", store.released)
	}
}

// TestScopeStillHeldIsStillReleased is the control that keeps the fix from
// degenerating into "never release anything".
//
// A workflow that sets a scope and does NOT clear it must still have the key
// freed by end-of-segment cleanup, or every virtual object it touched stays
// locked until the TTL expires.
func TestScopeStillHeldIsStillReleased(t *testing.T) {
	ctx := context.Background()
	s, store := scopeSession(t)

	s.SetScope(ctx, nil, "cart", "c1", 0, 0)
	s.releaseHeldScopes(ctx)

	if len(store.released) != 1 || store.released[0] != "vo:cart:c1" {
		t.Errorf("a scope that was never cleared was not released at end of "+
			"segment: %v", store.released)
	}
}

// TestForgetHeldScopeLeavesOtherScopesAlone is the control for the splice.
//
// A workflow that switches between virtual objects holds several keys over its
// life, and an over-broad forget would silently stop releasing them -- a leak
// that the assertions above would not notice, because they only ever look at
// one key.
func TestForgetHeldScopeLeavesOtherScopesAlone(t *testing.T) {
	s := newTestExecSession()
	s.heldScopes = []string{"vo:cart:c1", "vo:order:o9", "vo:user:u3"}

	s.forgetHeldScope("vo:order:o9")

	want := []string{"vo:cart:c1", "vo:user:u3"}
	if len(s.heldScopes) != len(want) {
		t.Fatalf("heldScopes = %#v, want %#v", s.heldScopes, want)
	}
	for i := range want {
		if s.heldScopes[i] != want[i] {
			t.Errorf("heldScopes[%d] = %q, want %q", i, s.heldScopes[i], want[i])
		}
	}

	// Forgetting an unheld key must be a no-op, not a panic or a truncation:
	// the replay clear branch calls this whenever a scope is set, including in
	// histories where the acquisition was never recorded.
	s.forgetHeldScope("vo:nothing:here")
	if len(s.heldScopes) != 2 {
		t.Errorf("forgetting an unheld key changed the set: %#v", s.heldScopes)
	}
}

// TestReplaySwitchingScopesDoesNotReleaseTheOldKey is the third instance of
// this class, and the one a property test found rather than a person.
//
// Clearing a scope was not the only way to give one up: switching from one
// virtual object to another releases the first key and drops it from the held
// set, all inside attemptScope (freshSetScope, until cleat#4211). The replay branch appended the new key and
// left the old one in place, so end-of-segment cleanup released an object this
// workflow had switched away from -- and once another workflow holds it, that
// is their lock.
//
// Found by TestReplayReproducesFreshSessionState on its first run:
//
//	fresh:  heldScopes=[vo:order:o9]
//	replay: heldScopes=[vo:cart:c1 vo:order:o9]
//
// IMPROVEMENT-PLAN 3.69.
func TestReplaySwitchingScopesDoesNotReleaseTheOldKey(t *testing.T) {
	ctx := context.Background()

	s, store := scopeSession(t)
	s.isReplay = true
	s.history = []EventRecord{
		// Each record names the scope its call takes. They named none until cleat#4211, when a replay began to compare them.
		{Step: 0, EventType: EventTypeScopeAcquired, ScopeKey: "vo:cart:c1"},
		{Step: 1, EventType: EventTypeScopeAcquired, ScopeKey: "vo:order:o9"},
	}

	s.SetScope(ctx, nil, "cart", "c1", 0, 0)
	s.SetScope(ctx, nil, "order", "o9", 0, 0)
	if !s.isReplay {
		t.Fatal("the session left replay, so the branch under test never ran and " +
			"the assertions below are vacuous")
	}

	s.releaseHeldScopes(ctx)

	if len(store.released) != 1 || store.released[0] != "vo:order:o9" {
		t.Errorf("released %v, want exactly [vo:order:o9].\n\n"+
			"vo:cart:c1 was released in the segment that originally switched away "+
			"from it. Releasing it again at the end of a replayed segment frees "+
			"whatever workflow holds that object now.", store.released)
	}
}
