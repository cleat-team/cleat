package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4946 slice 3c. The claim-time capability backstop's BRANCHES, asserted directly against the extracted method (the plugin precedent
// has no such branch to inline-then-test). Three properties the integration test cannot pin cheaply:
//
//   - an unmeasured required set SKIPS the check and admits the run (design §9.10) -- a component is the explicit case the contract asks
//     for, not a fallout of the unparseable one;
//   - the reset write is skipped when the claim already read a 0, and runs otherwise, including on the unmeasured path;
//   - a miss against the worker's OWN served set releases (or, at the bound, fails) the run.
//
// The reason values are taken from requiredCallIDsFor over real bytes first: a stub reason would let the branch test pass even if the
// derivation never produced one.

// preflightStore records what the pre-flight did: counted releases and cleared counters. It implements engine.CapabilityCheckReleaser.
type preflightStore struct {
	*mockStore
	releases int
	clears   int
}

func (s *preflightStore) ReleaseForCapabilityCheck(context.Context, string, string, int64, time.Time) error {
	s.releases++
	return nil
}

func (s *preflightStore) ClearCapabilityCheckReleases(context.Context, string, string, int64) error {
	s.clears++
	return nil
}

func preflightFixture(t *testing.T) (*Worker, *preflightStore, *[]releaseRecord) {
	t.Helper()
	var plain []releaseRecord
	ms := &mockStore{releaseWorkflowFn: func(_ context.Context, id, workerID string, gen int64, next time.Time) error {
		plain = append(plain, releaseRecord{id, workerID, gen, next})
		return nil
	}}
	w := newTestWorker(ms)
	ps := &preflightStore{mockStore: ms}
	w.store = ps
	w.unservableBackoff = 30 * time.Second
	return w, ps, &plain
}

func capabilityRun(count *int64) *engine.WorkflowInstance {
	return &engine.WorkflowInstance{
		ID: "wf-cap", DefName: "cap-def", DefVersion: 1, Generation: 3,
		Status: "running", AssignedTo: "test-worker",
		CapabilityCheckReleases: count,
	}
}

// stubDerivation replaces the per-blob derivation seam for one test and restores it (a test can then assert call frequency too).
func stubDerivation(t *testing.T, f func([]byte) ([]string, string)) {
	t.Helper()
	orig := deriveRequiredCallIDs
	deriveRequiredCallIDs = f
	t.Cleanup(func() { deriveRequiredCallIDs = orig })
}

func TestAnUnmeasuredRequiredSetSkipsTheCapabilityCheck(t *testing.T) {
	// The real reasons first. A component is unmeasured at claim time; an import section that does not parse is unmeasured too.
	component := []byte{0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00}
	if _, reason, _ := requiredCallIDsFor(component); reason == "" {
		t.Fatalf("PRECONDITION FAILED: a component header yielded no unmeasured reason, so the component case below would not exercise the skip branch")
	} else if !strings.Contains(reason, "component") {
		t.Fatalf("PRECONDITION FAILED: the component reason %q does not name a component", reason)
	}
	truncated := append([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}, 0x02, 0x05, 'a', 'b', 'c')
	if _, reason, _ := requiredCallIDsFor(truncated); reason == "" {
		t.Fatalf("PRECONDITION FAILED: a truncated import section yielded no unmeasured reason, so the unparseable case would not exercise the skip branch")
	}

	t.Run("component_is_admitted", func(t *testing.T) {
		w, st, plain := preflightFixture(t)
		n := int64(4)
		stubDerivation(t, func([]byte) ([]string, string) {
			return nil, "component import listing not implemented; required set unknown"
		})
		if handled := w.preflightCapabilityCheck(capabilityRun(&n), time.Now(), component, st); handled {
			t.Fatalf("a component run was handled (released or failed), want admitted: it is exempt until slice 5")
		}
		if st.releases != 0 || len(*plain) != 0 {
			t.Fatalf("a component run was released (%d counted, %d plain), want 0 and 0", st.releases, len(*plain))
		}
		if st.clears != 1 {
			t.Fatalf("the counter clear ran %d time(s) for a non-zero count, want 1: a claim that served the run resets the count whether or not it judged it", st.clears)
		}
	})

	t.Run("unparseable_imports_are_admitted", func(t *testing.T) {
		w, st, plain := preflightFixture(t)
		n := int64(2)
		stubDerivation(t, func([]byte) ([]string, string) { return nil, "the import section did not parse: unexpected EOF" })
		if handled := w.preflightCapabilityCheck(capabilityRun(&n), time.Now(), truncated, st); handled {
			t.Fatalf("a run whose import section did not parse was handled, want admitted (§9.10)")
		}
		if st.releases != 0 || len(*plain) != 0 || st.clears != 1 {
			t.Fatalf("releases=%d plain=%d clears=%d, want 0/0/1", st.releases, len(*plain), st.clears)
		}
	})

	t.Run("a_count_already_zero_is_not_written", func(t *testing.T) {
		w, st, _ := preflightFixture(t)
		n := int64(0)
		stubDerivation(t, func([]byte) ([]string, string) { return nil, "" })
		if handled := w.preflightCapabilityCheck(capabilityRun(&n), time.Now(), component, st); handled {
			t.Fatalf("a run needing nothing was handled, want admitted")
		}
		if st.clears != 0 {
			t.Fatalf("the clear ran %d time(s) when the claim already read 0, want 0: a healthy run must cost no write", st.clears)
		}
	})

	t.Run("a_pass_clears_a_nonzero_count", func(t *testing.T) {
		w, st, _ := preflightFixture(t)
		w.servedCallIDs = map[string]bool{"call.cleat_http_fetch": true}
		n := int64(7)
		stubDerivation(t, func([]byte) ([]string, string) { return []string{"call.cleat_http_fetch"}, "" })
		if handled := w.preflightCapabilityCheck(capabilityRun(&n), time.Now(), component, st); handled {
			t.Fatalf("a run this worker serves was handled, want admitted")
		}
		if st.clears != 1 || st.releases != 0 {
			t.Fatalf("clears=%d releases=%d, want 1 and 0", st.clears, st.releases)
		}
	})

	t.Run("a_miss_releases_and_does_not_clear", func(t *testing.T) {
		w, st, _ := preflightFixture(t)
		w.servedCallIDs = map[string]bool{"call.cleat_http_fetch": true} // serves one of two
		n := int64(2)
		stubDerivation(t, func([]byte) ([]string, string) {
			return []string{"call.cleat_http_fetch", "call.cleat_poll_work"}, ""
		})
		if handled := w.preflightCapabilityCheck(capabilityRun(&n), time.Now(), component, st); !handled {
			t.Fatalf("a run whose required set this worker does not serve was not handled, want released")
		}
		if st.releases != 1 {
			t.Fatalf("counted releases = %d, want 1", st.releases)
		}
		if st.clears != 0 {
			t.Fatalf("the clear ran on a released run, want 0: a release is not a passing claim")
		}
	})
}

func TestTheRequiredSetIsDerivedOncePerBlob(t *testing.T) {
	w, _, _ := preflightFixture(t)
	key := wasmCacheKey("tenant-a", "cap-def", 1)
	// THE SAME SLICE the cache holds: loadWASM returns the blob's own bytes, which is the identity the cache method relies on.
	data := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x00}
	w.wasmCache.put(key, data)

	calls := 0
	stubDerivation(t, func([]byte) ([]string, string) {
		calls++
		return []string{"call.cleat_http_fetch"}, ""
	})

	first, reason := w.wasmCache.requiredCallIDs(key, data)
	second, secondReason := w.wasmCache.requiredCallIDs(key, data)
	if calls != 1 {
		t.Fatalf("the derivation ran %d time(s) for one blob claimed twice, want 1: the required set is computed once per loaded module", calls)
	}
	if len(first) != 1 || first[0] != "call.cleat_http_fetch" || reason != "" || secondReason != "" {
		t.Fatalf("requiredCallIDs returned (%v, %q) and (%v, %q), want the same single id and no reason twice", first, reason, second, secondReason)
	}

	// A different slice holding different bytes under the same key (a concurrent force-replace) must NOT be answered from the blob's
	// derivation; it is derived from the bytes in hand. The content differs here so the identity check cannot be confused with equality.
	replacement := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x01}
	stubDerivation(t, func(b []byte) ([]string, string) {
		calls++
		if b[8] == 0x01 {
			return []string{"call.cleat_poll_work"}, ""
		}
		return []string{"call.cleat_http_fetch"}, ""
	})
	got, _ := w.wasmCache.requiredCallIDs(key, replacement)
	if len(got) != 1 || got[0] != "call.cleat_poll_work" {
		t.Fatalf("requiredCallIDs over replaced bytes returned %v, want the replacement's own required set: a stale blob derivation would judge the run by a module it is not holding", got)
	}
}
