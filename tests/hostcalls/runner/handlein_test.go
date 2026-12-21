//go:build cgo

package runner

import (
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// dispatchWith builds an observation whose step path `path` holds one dispatch carrying handles, which is the trace shape checkHandleIn reads.
func dispatchWith(path string, handles []string) observation {
	return observation{tokens: guard.TokenResult{Inside: map[string][]guard.Dispatch{
		path: {{Kind: "dispatch", Identity: "core:cleat_await_all_children", HandleIn: handles}},
	}}}
}

// TestHandleInOrderAndLength: the list a handle-taking call received must equal the seeded-id list of the step's `$handle` names, in order and
// with its length. A wrong member fails at its index, a shorter list fails, and a reordering fails — each is the design's named difference and
// none of them is a set comparison.
func TestHandleInOrderAndLength(t *testing.T) {
	caseID := "case/h"
	handles := map[string][]string{"0": {"c1", "c2"}}
	c1, c2 := SeedID(caseID, "c1"), SeedID(caseID, "c2")

	if got := checkHandleIn(caseID, dispatchWith("0", []string{c1, c2}), handles); len(got) != 0 {
		t.Fatalf("the exact list: %v", got)
	}
	for _, tc := range []struct {
		name string
		got  []string
	}{
		{"a wrong member", []string{c1, SeedID(caseID, "c3")}},
		{"a reordering", []string{c2, c1}},
		{"a shorter list", []string{c1}},
		{"a longer list", []string{c1, c2, c1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := checkHandleIn(caseID, dispatchWith("0", tc.got), handles)
			if len(got) != 1 || got[0].Assertion != "handle_in@0" {
				t.Fatalf("got %v, want one handle_in@0 departure", got)
			}
		})
	}
	// A step that names no handle is not compared, and a dispatch that recorded no handle is not either: a call whose parameter is not a handle
	// has none.
	if got := checkHandleIn(caseID, dispatchWith("0", []string{c1, c2}), map[string][]string{}); len(got) != 0 {
		t.Errorf("a step with no handles: %v", got)
	}
	if got := checkHandleIn(caseID, dispatchWith("0", nil), handles); len(got) != 0 {
		t.Errorf("a dispatch with no HandleIn: %v", got)
	}
	// The wrong-member control names the index it differed at, which is what a reader acts on.
	got := checkHandleIn(caseID, dispatchWith("0", []string{c1, SeedID(caseID, "c3")}), handles)
	if len(got) != 1 || !strings.Contains(string(got[0].Observed), c1) {
		t.Errorf("the departure does not carry the observed list: %v", got)
	}
}
