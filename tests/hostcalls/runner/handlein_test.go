//go:build cgo

package runner

import (
	"encoding/json"
	"slices"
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
		// The contract's literal wrong-member control (design :1363): the binding forwards `[c1, c1]` where `[c1, c2]` was expected, so the
		// difference is at index 1. It detects a repeat, which a set comparison would not; the unseeded-member row below is the other shape.
		{"a repeated member", []string{c1, c1}},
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
	// The wrong-member control names the expected list, the observed one and the index they diverge at — the index is what a reader acts on, and
	// the expected list is what saves them re-deriving it from the case file. Both are in the departure's `observed` JSON.
	got := checkHandleIn(caseID, dispatchWith("0", []string{c1, SeedID(caseID, "c3")}), handles)
	if len(got) != 1 {
		t.Fatalf("the wrong-member control: %v, want one departure", got)
	}
	var dep struct {
		Want  []string `json:"want"`
		Got   []string `json:"got"`
		Index int      `json:"index"`
	}
	if err := json.Unmarshal(got[0].Observed, &dep); err != nil {
		t.Fatalf("the departure's observed is not the recorded shape: %v (%s)", err, got[0].Observed)
	}
	if !slices.Equal(dep.Want, []string{c1, c2}) {
		t.Errorf("the departure's want = %v, want [%s %s]", dep.Want, c1, c2)
	}
	if !slices.Equal(dep.Got, []string{c1, SeedID(caseID, "c3")}) {
		t.Errorf("the departure's got = %v, want the observed list", dep.Got)
	}
	if dep.Index != 1 {
		t.Errorf("the departure names index %d, want 1: the two lists agree at slot 0", dep.Index)
	}
	// A length-only mismatch (a prefix) names the shorter list's length, which is the slot the wanted list ran past the observed one.
	short := checkHandleIn(caseID, dispatchWith("0", []string{c1}), handles)
	if len(short) != 1 {
		t.Fatalf("the shorter-list control: %v", short)
	}
	var sd struct {
		Index int `json:"index"`
	}
	if err := json.Unmarshal(short[0].Observed, &sd); err != nil {
		t.Fatal(err)
	}
	if sd.Index != 1 {
		t.Errorf("the shorter list names index %d, want 1: the observed list has one member", sd.Index)
	}
}
