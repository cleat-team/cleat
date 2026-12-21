//go:build cgo

package runner

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

func stepArgs(t *testing.T, raw string) guard.Step {
	t.Helper()
	var args map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		t.Fatal(err)
	}
	return guard.Step{Op: "op", Args: args}
}

// TestSubstituteHandlesInList: a `$handle` inside a JSON array argument is substituted in place, in order, with the shape of the argument kept.
// await-all-children and await-any-child take exactly this shape (a JSON array of run ids), so a whole-value match would leave the literal object
// for the guest to read as an id.
func TestSubstituteHandlesInList(t *testing.T) {
	seeds := map[string]bool{"c1": true, "c2": true}
	steps := []guard.Step{stepArgs(t, `{"ids":["x",{"$handle":"c1"},{"$handle":"c2"}]}`)}
	out, handles, err := substituteHandles(steps, "case/a", seeds)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	if err := json.Unmarshal(out[0].Args["ids"], &ids); err != nil {
		t.Fatalf("the substituted argument is not a string list: %v (%s)", err, out[0].Args["ids"])
	}
	want := []string{"x", SeedID("case/a", "c1"), SeedID("case/a", "c2")}
	if len(ids) != len(want) || ids[0] != want[0] || ids[1] != want[1] || ids[2] != want[2] {
		t.Errorf("ids = %v, want %v", ids, want)
	}
	if got := handles["0"]; len(got) != 2 || got[0] != "c1" || got[1] != "c2" {
		t.Errorf("handle names = %v, want [c1 c2] in order", got)
	}
}

// TestSubstituteNestedObject: a reference in a field of an object argument is substituted, and the object's other fields survive.
func TestSubstituteNestedObject(t *testing.T) {
	steps := []guard.Step{stepArgs(t, `{"opts":{"target":{"$handle":"c1"},"n":3}}`)}
	out, _, err := substituteHandles(steps, "case/b", map[string]bool{"c1": true})
	if err != nil {
		t.Fatal(err)
	}
	var opts struct {
		Target string `json:"target"`
		N      int    `json:"n"`
	}
	if err := json.Unmarshal(out[0].Args["opts"], &opts); err != nil {
		t.Fatal(err)
	}
	if opts.Target != SeedID("case/b", "c1") || opts.N != 3 {
		t.Errorf("opts = %+v", opts)
	}
}

// TestSubstituteBytesPreserved: an argument with no reference is byte-identical after substitution, so a number the guest reads is the number the
// case stated. 2^63-1 and a u64 above it are the two values a decode-to-any re-marshal changes (float64 cannot hold either), and S4c's timeout
// cases state both.
func TestSubstituteBytesPreserved(t *testing.T) {
	for _, raw := range []string{
		`{"timeout_ms":9223372036854775807}`,
		`{"timeout_ms":18446744073709551615}`,
		`{"ids":["a","b"],"n":1.5e300}`,
		`{"text":"a string with {\"$handle\":\"c1\"} in it"}`,
	} {
		steps := []guard.Step{stepArgs(t, raw)}
		out, _, err := substituteHandles(steps, "case/c", map[string]bool{"c1": true})
		if err != nil {
			t.Fatal(err)
		}
		for k, want := range steps[0].Args {
			if got := string(out[0].Args[k]); got != string(want) {
				t.Errorf("%s: %s became %s, want the bytes unchanged", raw, want, got)
			}
		}
	}
}

// TestSubstituteUnknown: `$unknown` becomes an id no seed owns, so an await on it suspends for the reason the case is about rather than because
// the id is missing. A `$unknown` whose derived id collides with a declared seed is a case error: the await would find the seed and the case would
// measure the wrong thing.
func TestSubstituteUnknown(t *testing.T) {
	steps := []guard.Step{stepArgs(t, `{"id":{"$unknown":"x"}}`)}
	out, _, err := substituteHandles(steps, "case/d", map[string]bool{"c1": true})
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := json.Unmarshal(out[0].Args["id"], &id); err != nil {
		t.Fatal(err)
	}
	if id != SeedID("case/d", "unknown-x") {
		t.Errorf("$unknown = %q, want the derived id %q", id, SeedID("case/d", "unknown-x"))
	}
	if _, _, err := substituteHandles(steps, "case/d", map[string]bool{"unknown-x": true}); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Errorf("a colliding $unknown: %v", err)
	}
}

// TestSubstituteRefusesMalformedReference: a reference key beside another field, or with a value that is not a single nonempty string, is a case
// error by name — never a silently ignored argument.
func TestSubstituteRefusesMalformedReference(t *testing.T) {
	for name, raw := range map[string]string{
		"two keys":     `{"id":{"$handle":"c1","x":1}}`,
		"empty name":   `{"id":{"$handle":""}}`,
		"not a string": `{"id":{"$handle":1}}`,
	} {
		if _, _, err := substituteHandles([]guard.Step{stepArgs(t, raw)}, "case/e", map[string]bool{"c1": true}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := substituteHandles([]guard.Step{stepArgs(t, `{"id":{"$handle":"nope"}}`)}, "case/e", nil); err == nil || !strings.Contains(err.Error(), "names no seed") {
		t.Errorf("an unseeded $handle: %v", err)
	}
}

// TestSubstituteRefusesTwoHandleArguments: a step naming handles in two argument values has no defined order for handle_in to compare against (the
// engine reads one handle or one list per dispatch), so the walk refuses it by name.
func TestSubstituteRefusesTwoHandleArguments(t *testing.T) {
	steps := []guard.Step{stepArgs(t, `{"a":{"$handle":"c1"},"b":{"$handle":"c2"}}`)}
	_, _, err := substituteHandles(steps, "case/g", map[string]bool{"c1": true, "c2": true})
	if err == nil || !strings.Contains(err.Error(), "no defined order") {
		t.Errorf("two handle arguments: %v", err)
	}
}

// TestSubstituteFromIsTheGuests: `$from` is left for the guest, which resolves it from its own outcome list at call time. The runner substitutes
// it nowhere.
func TestSubstituteFromIsTheGuests(t *testing.T) {
	steps := []guard.Step{stepArgs(t, `{"id":{"$from":"0"}}`)}
	out, handles, err := substituteHandles(steps, "case/f", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out[0].Args["id"]); got != `{"$from":"0"}` {
		t.Errorf("$from = %s, want the reference left for the guest", got)
	}
	if len(handles) != 0 {
		t.Errorf("$from was recorded as a handle: %v", handles)
	}
}
