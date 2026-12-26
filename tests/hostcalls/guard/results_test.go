package guard

import (
	"bytes"
	"encoding/json"
	"testing"
)

func sampleResults() (Results, Header, []Tuple) {
	header := Header{Invocation: "run-1", HeadSHA: "abc", SDK: "go", Schema: ResultsSchema, CasesDigest: "d1"}
	expected := []Tuple{{"go", "durable-log", "log/a", "fresh"}, {"go", "durable-log", "log/a", "replay"}}
	return Results{Header: header, Tuples: []TupleResult{
		{Tuple: expected[1], Status: StatusPass, Steps: []StepResult{{Path: "0", Op: "log", Outcome: OK}}},
		{Tuple: expected[0], Status: StatusPass},
	}}, header, expected
}

func TestResultsAreDeterministic(t *testing.T) {
	r, _, _ := sampleResults()
	a, err := r.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	reversed := Results{Header: r.Header, Tuples: []TupleResult{r.Tuples[1], r.Tuples[0]}}
	b, _ := reversed.Canonical()
	if !bytes.Equal(a, b) {
		t.Errorf("tuple order changed the bytes:\n%s\n%s", a, b)
	}
	if bytes.Index(a, []byte(`"fresh"`)) > bytes.Index(a, []byte(`"replay"`)) {
		t.Errorf("tuples are not in canonical order:\n%s", a)
	}
	back, err := ParseResults(a)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := back.Canonical()
	if !bytes.Equal(a, again) {
		t.Errorf("round trip changed the bytes:\n%s\n%s", a, again)
	}
	if _, err := ParseResults([]byte(`{"header":{},"tuples":[],"extra":1}`)); err == nil {
		t.Error("an unknown field was accepted")
	}
}

func TestFreshness(t *testing.T) {
	r, header, expected := sampleResults()
	assertViolations(t, Fresh(r, header, expected))
	for _, tc := range []struct {
		name string
		edit func(*Results, *Header, *[]Tuple)
		want string
	}{
		{"another invocation", func(_ *Results, h *Header, _ *[]Tuple) { h.Invocation = "run-2" }, `stale results: invocation "run-1", this run is "run-2"`},
		{"another head", func(_ *Results, h *Header, _ *[]Tuple) { h.HeadSHA = "def" }, `stale results: head_sha "abc"`},
		{"another sdk", func(_ *Results, h *Header, _ *[]Tuple) { h.SDK = "python" }, `results are for sdk "go", want "python"`},
		{"cases digest changed", func(_ *Results, h *Header, _ *[]Tuple) { h.CasesDigest = "d2" }, "cases_digest d1 does not match this tree's d2"},
		{"partial", func(r *Results, _ *Header, _ *[]Tuple) { r.Header.Partial = true }, "partial results: the run was filtered with -run"},
		{"another schema", func(r *Results, _ *Header, _ *[]Tuple) { r.Header.Schema = 2 }, "results schema 2, want 1"},
		{"missing tuple", func(r *Results, _ *Header, _ *[]Tuple) { r.Tuples = r.Tuples[:1] }, "tuple go/durable-log/log/a/fresh missing from the artifact"},
		{"extra tuple", func(r *Results, _ *Header, e *[]Tuple) { *e = (*e)[:1] }, "tuple go/durable-log/log/a/replay is in the artifact and not in the expected set"},
		{"duplicate tuple", func(r *Results, _ *Header, _ *[]Tuple) { r.Tuples = append(r.Tuples, r.Tuples[0]) }, "tuple go/durable-log/log/a/replay recorded 2 times"},
		{"no terminal status", func(r *Results, _ *Header, _ *[]Tuple) { r.Tuples[0].Status = "running" }, `has status "running", not a terminal status`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, header, expected := sampleResults()
			tc.edit(&r, &header, &expected)
			assertViolations(t, Fresh(r, header, expected), tc.want)
		})
	}
}

// A wrong schema does not hide the other findings: every one is returned.
func TestFreshnessReturnsEveryFinding(t *testing.T) {
	r, header, expected := sampleResults()
	r.Header.Schema, r.Header.Invocation, r.Header.HeadSHA = 2, "run-0", "zzz"
	assertViolations(t, Fresh(r, header, expected), "results schema 2, want 1", `stale results: invocation "run-0"`, `stale results: head_sha "zzz"`)
}

func TestCasesDigestCoversPathAndBytes(t *testing.T) {
	a := CasesDigest(map[string][]byte{"a.json": []byte("xy"), "b.json": []byte("z")})
	if a != CasesDigest(map[string][]byte{"b.json": []byte("z"), "a.json": []byte("xy")}) {
		t.Error("the digest depends on map order")
	}
	for name, files := range map[string]map[string][]byte{
		"bytes moved between files": {"a.json": []byte("x"), "b.json": []byte("yz")},
		"renamed":                   {"a.json": []byte("xy"), "c.json": []byte("z")},
		"edited":                    {"a.json": []byte("xy"), "b.json": []byte("Z")},
	} {
		if CasesDigest(files) == a {
			t.Errorf("%s did not change the digest", name)
		}
	}
}

func TestCanonicalJSONSortsKeys(t *testing.T) {
	a, _ := canonicalJSON(json.RawMessage(`{"b":1, "a":{"y":2,"x":[1,2]}}`))
	b, _ := canonicalJSON(json.RawMessage(`{"a":{"x":[1,2],"y":2},"b":1}`))
	if a != b || a != `{"a":{"x":[1,2],"y":2},"b":1}` {
		t.Errorf("canonical forms %s, %s", a, b)
	}
}
