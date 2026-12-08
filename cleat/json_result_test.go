package cleat

import (
	"strings"
	"testing"
)

// cleat#4615. A handler's result is a JSON document by construction.

func TestJSONEncodesAValueOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		in   any
		want string
	}{
		"a string is encoded as a JSON string": {"done", `"done"`},
		"an object":                            {map[string]any{"approved": true}, `{"approved":true}`},
		"a number":                             {42, `42`},
		"nil is the document null":             {nil, `null`},
		"a struct":                             {struct{ N int }{3}, `{"N":3}`},
		"text that looks like JSON is still a string, not a second document": {`{"a":1}`, `"{\"a\":1}"`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := JSON(tc.in)
			if err != nil {
				t.Fatalf("JSON(%v): %v", tc.in, err)
			}
			if got.String() != tc.want {
				t.Errorf("JSON(%v) = %q, want %q", tc.in, got.String(), tc.want)
			}
		})
	}
	if _, err := JSON(make(chan int)); err == nil {
		t.Error("JSON of a channel did not fail")
	}
}

func TestRawJSONChecksAndDoesNotEncodeAgain(t *testing.T) {
	for _, ok := range []string{`{"approved":true}`, `"done"`, `42`, `null`, `[1,2]`, ` {"a" : 1} `} {
		got, err := RawJSON(ok)
		if err != nil || got.String() != ok {
			t.Errorf("RawJSON(%q) = (%q, %v), want it passed through unchanged", ok, got.String(), err)
		}
	}
	for _, bad := range []string{`done`, ``, `{"a":`, `{'a':1}`, `done"`} {
		_, err := RawJSON(bad)
		if err == nil {
			t.Errorf("RawJSON(%q) accepted text that is not a JSON document", bad)
			continue
		}
		if !strings.Contains(err.Error(), "JSON(v)") {
			t.Errorf("RawJSON(%q) = %v: the error does not say what to use instead", bad, err)
		}
	}
	// The pair that must not be confused: the same text through each.
	raw, _ := RawJSON(`"a"`)
	enc, _ := JSON(`"a"`)
	if raw.String() == enc.String() {
		t.Errorf("RawJSON and JSON agree on %q (%q): one of them encodes twice or not at all", `"a"`, raw.String())
	}
}

// The zero value is "no result", which the host resolves with null (engine/updater.go): the same answer as a handler that returns nothing in TypeScript and Python.
func TestTheZeroJSONResultIsNoResult(t *testing.T) {
	var r JSONResult
	if r.String() != "" {
		t.Errorf("the zero JSONResult is %q, want the empty string", r.String())
	}
}
