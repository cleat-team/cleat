//go:build cgo

package runner

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

func decodeString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("%s is not a JSON string: %v", raw, err)
	}
	return s
}

// TestFillSizes: at is exactly n bytes, over is n+1, and the -json forms are the same sizes written as a JSON string document (the quotes count),
// so a cron's input, which the engine parses as JSON, is still at or over the limit and still valid.
func TestFillSizes(t *testing.T) {
	for _, tc := range []struct {
		fill string
		size int
		json bool
	}{{"at", 100, false}, {"over", 101, false}, {"at-json", 100, true}, {"over-json", 101, true}} {
		got, err := expandFills(json.RawMessage(`{"$fill":"`+tc.fill+`"}`), 100)
		if err != nil {
			t.Fatalf("%s: %v", tc.fill, err)
		}
		s := decodeString(t, got)
		if len(s) != tc.size {
			t.Errorf("%s: %d bytes, want %d", tc.fill, len(s), tc.size)
		}
		var doc string
		if isJSON := json.Unmarshal([]byte(s), &doc) == nil; isJSON != tc.json {
			t.Errorf("%s: parses as a JSON string = %v, want %v", tc.fill, isJSON, tc.json)
		}
	}
}

// TestFillLeavesOtherBranchesAlone: a branch with no directive comes back byte for byte (the arguments carry guest numbers a re-marshal would round),
// and a directive nested in an array or an object is replaced in place.
func TestFillLeavesOtherBranchesAlone(t *testing.T) {
	const untouched = `{"n": 9223372036854775807,  "s":"x"}`
	got, err := expandFills(json.RawMessage(untouched), 8)
	if err != nil || string(got) != untouched {
		t.Fatalf("a branch with no $fill changed: %s %v", got, err)
	}
	got, err = expandFills(json.RawMessage(`{"a":[1,{"$fill":"at"}],"big":18446744073709551615}`), 3)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		A   []json.RawMessage `json:"a"`
		Big json.Number       `json:"big"`
	}
	d := json.NewDecoder(strings.NewReader(string(got)))
	d.UseNumber()
	if err := d.Decode(&out); err != nil {
		t.Fatal(err)
	}
	if decodeString(t, out.A[1]) != "aaa" || out.Big.String() != "18446744073709551615" {
		t.Errorf("nested fill or sibling number wrong: %s", got)
	}
}

// TestFillRefusesAMalformedDirective: a `$fill` beside another key, or naming no size the runner has, is a case error by name and never an argument.
func TestFillRefusesAMalformedDirective(t *testing.T) {
	for _, raw := range []string{`{"$fill":"at","x":1}`, `{"$fill":"under"}`, `{"$fill":7}`} {
		if _, err := expandFills(json.RawMessage(raw), 4); err == nil {
			t.Errorf("%s was accepted", raw)
		}
	}
}

// TestFillJSONNeedsTwoBytes: a `-json` fill is a JSON string document, so its quotes alone are 2 bytes. A limit of 1 used to reach strings.Repeat with
// a count of -1 and panic inside the run; it is an error that names the fill.
func TestFillJSONNeedsTwoBytes(t *testing.T) {
	for _, fill := range []string{"at-json", "over-json"} {
		got, err := expandFills(json.RawMessage(`{"$fill":"`+fill+`"}`), 1)
		if fill == "at-json" && (err == nil || !strings.Contains(err.Error(), "cannot make a JSON string of 1 bytes")) {
			t.Errorf("at-json at 1 byte = %s, %v; want the named error", got, err)
		}
		if fill == "over-json" && err != nil {
			t.Errorf("over-json at 1 byte is 2 bytes, the empty JSON string, and must expand: %v", err)
		}
	}
}

// TestExpandCaseReachesEveryPlace: the directive is expanded in the places a case may carry one (step arguments, the replay variant's, the raw
// host.service block BEFORE parseHost's strict decoder would refuse it as an unknown field, wake, want.answer and want.history), and a case with no
// limit is untouched.
func TestExpandCaseReachesEveryPlace(t *testing.T) {
	c := guard.Case{
		Limit: &guard.Limit{Of: guard.LimitPayload, Bytes: 5},
		Steps: []guard.Step{{Op: "call", Args: map[string]json.RawMessage{"request": json.RawMessage(`{"$fill":"over"}`)}}},
		Host: guard.Host{
			Service:   json.RawMessage(`{"svc/x":{"$fill":"at"}}`),
			Plugin:    json.RawMessage(`{"conformance/sized":{"$fill":"over"}}`),
			Fetch:     json.RawMessage(`{"GET http://h/a":{"status":200,"headers":{},"body":{"$fill":"over"}}}`),
			Schedules: json.RawMessage(`{"cron-a":{"workflow_name":"w","cron_expr":"* * * * *","input":{"$fill":"at-json"}}}`),
		},
		Replay: &guard.Replay{Steps: []guard.Step{{Op: "call", Args: map[string]json.RawMessage{"request": json.RawMessage(`{"$fill":"at"}`)}}}},
		Want: guard.Want{
			History: []map[string]json.RawMessage{{"n": json.RawMessage(`0`), "request": json.RawMessage(`{"$fill":"at"}`)}},
			Answer:  map[string]json.RawMessage{"echo": json.RawMessage(`{"$fill":"at"}`)},
		},
		Wake: map[string]json.RawMessage{"payload": json.RawMessage(`{"$fill":"over"}`)},
	}
	out, err := expandCase(c)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeString(t, out.Steps[0].Args["request"]); got != "aaaaaa" {
		t.Errorf("step argument = %q", got)
	}
	if got := decodeString(t, out.Replay.Steps[0].Args["request"]); got != "aaaaa" {
		t.Errorf("replay step argument = %q", got)
	}
	parsed, err := parseHost(out.Host)
	if err != nil {
		t.Fatal(err)
	}
	if got := parsed.PluginAnswers["conformance/sized"].Response; got != "aaaaaa" {
		t.Errorf("host.plugin answer = %q", got)
	}
	if got := parsed.FetchAnswers["GET http://h/a"].Response; !strings.Contains(got, `"body":"aaaaaa"`) {
		t.Errorf("host.fetch answer = %s: the fill nested in body was not expanded", got)
	}
	if got := parsed.Schedules["cron-a"].Input; got != `"aaa"` {
		t.Errorf("host.schedules input = %q, want the JSON string document of 5 bytes", got)
	}
	if got := decodeString(t, out.Want.History[0]["request"]); got != "aaaaa" {
		t.Errorf("want.history = %q", got)
	}
	if got := decodeString(t, out.Want.Answer["echo"]); got != "aaaaa" {
		t.Errorf("want.answer = %q", got)
	}
	if got := decodeString(t, out.Wake["payload"]); got != "aaaaaa" {
		t.Errorf("wake = %q", got)
	}
	if _, err := parseHost(out.Host); err != nil {
		t.Errorf("the expanded host block no longer parses: %v", err)
	}
	if _, err := parseHost(c.Host); err == nil {
		t.Error("parseHost accepted the unexpanded directive: the strict decoder is what makes expanding BEFORE it necessary, so this control means the order no longer matters")
	}
	if string(c.Steps[0].Args["request"]) != `{"$fill":"over"}` {
		t.Error("expandCase edited the case it was given")
	}
	plain := guard.Case{Steps: []guard.Step{{Op: "call", Args: map[string]json.RawMessage{"request": json.RawMessage(`{"$fill":"over"}`)}}}}
	if kept, err := expandCase(plain); err != nil || string(kept.Steps[0].Args["request"]) != `{"$fill":"over"}` {
		t.Errorf("a case with no limit was expanded: %v %v", kept.Steps, err)
	}
}

// TestSetLimitRestores: each ceiling is set for the run and put back by the returned function, including when the run panics, and an unknown limit
// names itself and changes nothing. The panic row is the one a leaked low limit would hide behind: it would refuse every later case in the process.
func TestSetLimitRestores(t *testing.T) {
	for _, tc := range []struct {
		of   string
		ptr  *uint32
		want uint32
	}{{guard.LimitPayload, &engine.MaxWasmStringLen, engine.DefaultMaxWasmStringLen}, {guard.LimitResponse, &engine.MaxHostCallResponseBytes, engine.DefaultMaxHostCallResponseBytes}} {
		before := *tc.ptr
		restore, err := setLimit(&guard.Limit{Of: tc.of, Bytes: 7})
		if err != nil {
			t.Fatal(err)
		}
		if *tc.ptr != 7 {
			t.Errorf("%s: the ceiling is %d inside the run, want 7", tc.of, *tc.ptr)
		}
		restore()
		if *tc.ptr != before || before != tc.want {
			t.Errorf("%s: %d after restore (was %d), want the default %d", tc.of, *tc.ptr, before, tc.want)
		}
		func() {
			defer func() { _ = recover() }()
			r, _ := setLimit(&guard.Limit{Of: tc.of, Bytes: 7})
			defer r()
			panic("the run panicked")
		}()
		if *tc.ptr != before {
			t.Errorf("%s: a panicking run left the ceiling at %d", tc.of, *tc.ptr)
		}
	}
	restore, err := setLimit(&guard.Limit{Of: "bogus", Bytes: 7})
	defer restore()
	if err == nil || !strings.Contains(err.Error(), "bogus") || engine.MaxWasmStringLen != engine.DefaultMaxWasmStringLen {
		t.Errorf("an unknown limit: err=%v, payload ceiling %d", err, engine.MaxWasmStringLen)
	}
}

// TestLimitCasesRunThroughTheEngineAndRestore: the at and over cases of one call run on the real engine through RunTuple, pass, and leave both ceilings
// at their defaults. The two share one limit and differ by one byte, so the pair is the boundary measured from both sides; a limit that was never
// set would pass `at` and ALSO accept `over`, which the over case's refusal would then fail.
func TestLimitCasesRunThroughTheEngineAndRestore(t *testing.T) {
	tree := loadTree(t)
	for _, id := range []string{"call/payload-at", "call/payload-over"} {
		got := runOne(t, tree, guard.Tuple{SDK: "go", Call: "durable-call", Case: id, Mode: "fresh"})
		if got.Status != guard.StatusPass {
			t.Errorf("%s: %s %q %v", id, got.Status, got.Reason, got.Failed)
		}
		if engine.MaxWasmStringLen != engine.DefaultMaxWasmStringLen || engine.MaxHostCallResponseBytes != engine.DefaultMaxHostCallResponseBytes {
			t.Fatalf("%s left a ceiling set: %d, %d", id, engine.MaxWasmStringLen, engine.MaxHostCallResponseBytes)
		}
	}
	// The L.response.over cases whose answer a host block sizes (host.plugin, an earlier cron_create's input), run on the Go leg: each must raise, and the
	// ceiling it set comes back. fetch/response-over is the exception, asserted below: the Go leg has no fetch arm.
	for _, rc := range []struct{ call, id string }{
		{"durable-call", "call/response-over-64k"},
		{"plugin-call", "plugin/response-over"},
		{"plugin-call-streaming", "stream/response-over"},
		{"durable-list-crons", "list/response-over"},
	} {
		got := runOne(t, tree, guard.Tuple{SDK: "go", Call: rc.call, Case: rc.id, Mode: "fresh"})
		if got.Status != guard.StatusPass {
			t.Errorf("%s: %s %q %v", rc.id, got.Status, got.Reason, got.Failed)
		}
		if engine.MaxWasmStringLen != engine.DefaultMaxWasmStringLen || engine.MaxHostCallResponseBytes != engine.DefaultMaxHostCallResponseBytes {
			t.Fatalf("%s left a ceiling set: %d, %d", rc.id, engine.MaxWasmStringLen, engine.MaxHostCallResponseBytes)
		}
	}
	got := runOne(t, tree, guard.Tuple{SDK: "go", Call: "fetch", Case: "fetch/response-over", Mode: "fresh"})
	if got.Status != guard.StatusUnsupported || !strings.Contains(got.Reason, "core:cleat_fetch") {
		t.Errorf("fetch/response-over on go: %s %q, want unsupported (the Go leg has no fetch arm, so the case is measured on the SDKs that have one)", got.Status, got.Reason)
	}
	// A limit the runner cannot set is UNMEASURED by name, and it has set nothing.
	bad := editCase(t, tree, "durable-call", "call/payload-over", func(c *guard.Case) { c.Limit = &guard.Limit{Of: "bogus", Bytes: c.Limit.Bytes} })
	got = runOne(t, bad, guard.Tuple{SDK: "go", Call: "durable-call", Case: "call/payload-over", Mode: "fresh"})
	if got.Status != guard.StatusUnmeasured || !strings.Contains(got.Reason, "bogus") || engine.MaxWasmStringLen != engine.DefaultMaxWasmStringLen {
		t.Errorf("an unknown limit.of: %s %q, payload ceiling %d", got.Status, got.Reason, engine.MaxWasmStringLen)
	}
}
