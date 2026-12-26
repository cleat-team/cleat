//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// awaitAllWat is a hand-built guest whose step 1.1 forwards the id list given to `cleat_await_all_children`. The list arrives as the module's
// argument, so one module serves the exact forwarder and every wrong-list control: the guest forwards what it is told to, and the runner's
// handle_in comparison is what disagrees (design section 5.4). It brackets its steps through cleat_log at the scaffold's own paths, and the
// await sits inside 1.1's bracket, which is where the h arm's X is.
func awaitAllWat(nonce, runIDsJSON string) string {
	b := &watBuilder{nonce: nonce}
	svc, svcN := b.str("svc")
	older, olderN := b.str("older")
	newer, newerN := b.str("newer_before")
	after, afterN := b.str("after")
	ids, idsN := b.str(runIDsJSON)
	service := func(op, n int) string {
		return fmt.Sprintf("(drop (call $call (i32.const %d) (i32.const %d) (i32.const %d) (i32.const %d) (i32.const 0) (i32.const 0) (i32.const 4096) (i32.const 64)))", svc, svcN, op, n)
	}
	lines := []string{
		b.log("open/0"),
		fmt.Sprintf("(drop (call $defer (i32.const %d) (i32.const %d) (i32.const 4096) (i32.const 64)))", older, olderN),
		b.log("close/0"),
		b.log("open/1"),
		fmt.Sprintf("(drop (call $defer (i32.const %d) (i32.const %d) (i32.const 4096) (i32.const 64)))", newer, newerN),
		b.log("close/1"),
		b.log("open/2"), service(after, afterN), b.log("close/2"),
		b.log("return"),
		b.log("open/1.0"), service(older, olderN), b.log("close/1.0"),
		b.log("open/1.1"),
		fmt.Sprintf("(drop (call $await (i32.const %d) (i32.const %d) (i32.const 4096) (i32.const 64)))", ids, idsN),
		b.log("close/1.1"),
		b.log("open/0.0"), service(older, olderN), b.log("close/0.0"),
		"(i64.const 0)",
	}
	return fmt.Sprintf(`(module
  (import "env" "cleat_call" (func $call (param i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
  (import "env" "cleat_defer" (func $defer (param i32 i32 i32 i32) (result i64)))
  (import "env" "cleat_await_all_children" (func $await (param i32 i32 i32 i32) (result i64)))
  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
  (memory (export "memory") 1)
%s  (func (export "run") (param i32 i32 i32 i32) (result i64)
    %s))`, b.data.String(), strings.Join(lines, "\n    "))
}

// hScript is the h scaffold's script around a list-taking X, in the scaffold's own numbering: the runner labels the tokens, so the guest only
// has to log the brackets the scaffold's paths name.
func hScript() []guard.Step {
	x := guard.Step{Op: "await_all_children", Args: map[string]json.RawMessage{"run_ids": json.RawMessage(`[{"$handle":"c1"},{"$handle":"c2"}]`)}}
	script, err := ScaffoldScript("h", x)
	if err != nil {
		panic(err)
	}
	return script
}

// TestScaffoldWrongHandle: an unseeded id reaches `handle_in` at X's path, so D2.continue's evidence is absent and the departure names the
// expected list, the observed one and the index they diverge at. The forwarder of the seeded id passes — the control that keeps the fixture
// from passing on a comparison that looks at nothing.
func TestScaffoldWrongHandle(t *testing.T) {
	ctx := context.Background()
	tree := loadTree(t)
	c := guard.Case{ID: "h/wrong-handle", Host: guard.Host{SeedValues: map[string]json.RawMessage{
		"child:c1": json.RawMessage(`{"state":"running"}`),
		"child:c2": json.RawMessage(`{"state":"running"}`),
	}}}
	steps, handles, err := substituteHandles(hScript(), c.ID, map[string]bool{"c1": true, "c2": true})
	if err != nil {
		t.Fatal(err)
	}
	c1 := SeedID(c.ID, "c1")
	wrong := SeedID(c.ID, "unknown-x") // an id no seed owns: the `$unknown` shape, handed to the guest directly
	run := func(nonce, list string) observation {
		t.Helper()
		out, err := Run(ctx, mustWat(t, awaitAllWat(nonce, list)), Input{Nonce: nonce, Extra: []engine.EngineOption{engine.WithDeferPhase()}})
		if err != nil {
			t.Fatal(err)
		}
		return observation{tokens: guard.BuildTokens(tree, "go", flatten(steps), out.Raw), obs: out}
	}
	// The wrong handle: the guest forwards an id no seed owns where the case names c1, and the departure names index 0.
	bad := run("wh-bad", `["`+wrong+`", "`+SeedID(c.ID, "c2")+`"]`)
	deps := checkHandleIn(c.ID, bad, handles)
	if len(deps) != 1 || deps[0].Assertion != "handle_in@1.1" {
		t.Fatalf("the wrong handle: %v", deps)
	}
	var dep struct {
		Want  []string `json:"want"`
		Got   []string `json:"got"`
		Index int      `json:"index"`
	}
	if err := json.Unmarshal(deps[0].Observed, &dep); err != nil {
		t.Fatalf("the departure's observed: %v (%s)", err, deps[0].Observed)
	}
	if !slices.Equal(dep.Want, []string{c1, SeedID(c.ID, "c2")}) || dep.Index != 0 {
		t.Errorf("the departure names want %v index %d, want the seeded list at index 0", dep.Want, dep.Index)
	}
	// The clean twin: the seeded ids in the case's order pass.
	good := run("wh-good", `["`+c1+`", "`+SeedID(c.ID, "c2")+`"]`)
	if got := checkHandleIn(c.ID, good, handles); len(got) != 0 {
		t.Errorf("the exact forwarder: %v", got)
	}
}

// TestScaffoldWrongListMember: `[c1,c1]`, `[c1]` and `[c2,c1]` each fail at the index (or length) they diverge at, and the exact forwarder
// passes. Each list is its own run, because a list comparison that only ever saw one wrong shape could not tell a repeat from a reorder.
func TestScaffoldWrongListMember(t *testing.T) {
	ctx := context.Background()
	tree := loadTree(t)
	c := guard.Case{ID: "h/wrong-list", Host: guard.Host{SeedValues: map[string]json.RawMessage{
		"child:c1": json.RawMessage(`{"state":"running"}`),
		"child:c2": json.RawMessage(`{"state":"running"}`),
	}}}
	steps, handles, err := substituteHandles(hScript(), c.ID, map[string]bool{"c1": true, "c2": true})
	if err != nil {
		t.Fatal(err)
	}
	c1, c2 := SeedID(c.ID, "c1"), SeedID(c.ID, "c2")
	for _, tc := range []struct {
		name  string
		list  []string
		index int // -1 means the exact forwarder
	}{
		{"repeat", []string{c1, c1}, 1},
		{"short", []string{c1}, 1},
		{"reorder", []string{c2, c1}, 0},
		{"exact", []string{c1, c2}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nonce := "wl-" + strings.ReplaceAll(tc.name, " ", "-")
			raw, _ := json.Marshal(tc.list)
			out, err := Run(ctx, mustWat(t, awaitAllWat(nonce, string(raw))), Input{Nonce: nonce, Extra: []engine.EngineOption{engine.WithDeferPhase()}})
			if err != nil {
				t.Fatal(err)
			}
			o := observation{tokens: guard.BuildTokens(tree, "go", flatten(steps), out.Raw), obs: out}
			deps := checkHandleIn(c.ID, o, handles)
			if tc.index < 0 {
				if len(deps) != 0 {
					t.Fatalf("the exact forwarder: %v", deps)
				}
				return
			}
			if len(deps) != 1 {
				t.Fatalf("got %v, want one handle_in@1.1 departure", deps)
			}
			var dep struct {
				Index int `json:"index"`
			}
			if err := json.Unmarshal(deps[0].Observed, &dep); err != nil {
				t.Fatal(err)
			}
			if dep.Index != tc.index {
				t.Errorf("the departure names index %d, want %d", dep.Index, tc.index)
			}
		})
	}
}
