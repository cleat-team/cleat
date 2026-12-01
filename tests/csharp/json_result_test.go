//go:build cgo

package csharp

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// cleat#4615: JsonResult, evaluated in the guest and through the real engine. The managed unit tests (packages/cleat-csharp/tests/Cleat.Tests/JsonResultTests.cs)
// pin the type's rules on the managed runtime; these run the same code as WebAssembly, where the stack and the string lowering are different.

func rawProbe(t *testing.T, in string) (accepted bool, exception, message string) {
	t.Helper()
	res := runConformanceEntry(t, "e_raw_probe", entryRun{WorkflowID: "wf-raw-probe", Input: in})
	if res.Err != nil || res.Suspended != nil {
		t.Fatalf("e_raw_probe %s: err=%v suspended=%v", in, res.Err, res.Suspended != nil)
	}
	var got struct {
		Accepted  bool   `json:"accepted"`
		Exception string `json:"exception"`
		Message   string `json:"message"`
	}
	if err := json.Unmarshal([]byte(res.Result), &got); err != nil {
		t.Fatalf("e_raw_probe %s: the result is not the object the entry returns: %v\n%s", in, err, res.Result)
	}
	return got.Accepted, got.Exception, got.Message
}

// TestCSharpJsonResultRawMirrorsTheHostsDepthLimitInTheGuest compares the guest's verdict with Go's json.Valid on the SAME text, which is the host's rule
// (engine/updater.go). The boundary cases are the point: 10000 levels is accepted by both and 10001 refused by both. A depth the guest could not parse
// (WebAssembly's stack is not the managed runtime's) would show up here as a refusal where json.Valid accepts.
func TestCSharpJsonResultRawMirrorsTheHostsDepthLimitInTheGuest(t *testing.T) {
	for _, n := range []int{63, 64, 65, 1000, 10000, 10001} {
		text := strings.Repeat("[", n) + strings.Repeat("]", n)
		host := json.Valid([]byte(text))
		accepted, _, _ := rawProbe(t, `{"kind":"depth","n":`+strconv.Itoa(n)+`}`)
		if accepted != host {
			t.Errorf("depth %d: the guest's Raw says accepted=%v, the host's json.Valid says %v", n, accepted, host)
		}
	}
	// Known-positives, so the loop above cannot be agreeing about nothing: the limit is real on both sides, and it is exactly where the host puts it.
	if ok, _, _ := rawProbe(t, `{"kind":"depth","n":10000}`); !ok {
		t.Error("10000 levels must be accepted: it is the host's limit")
	}
	if ok, _, _ := rawProbe(t, `{"kind":"depth","n":10001}`); ok {
		t.Error("10001 levels must be refused: it is past the host's limit")
	}
}

// TestCSharpJsonResultRawRefusesALoneSurrogateInTheGuest: Raw's refusal is one ArgumentException that names the rule, for text no UTF-8 corpus can express.
func TestCSharpJsonResultRawRefusesALoneSurrogateInTheGuest(t *testing.T) {
	for _, kind := range []string{"lone_high", "lone_low"} {
		accepted, exception, message := rawProbe(t, `{"kind":"`+kind+`"}`)
		if accepted || exception != "ArgumentException" || !strings.Contains(message, "not a JSON document") {
			t.Errorf("%s: accepted=%v exception=%q message=%q, want a refusal by ArgumentException naming the rule", kind, accepted, exception, message)
		}
	}
	if accepted, _, message := rawProbe(t, `{"kind":"pair"}`); !accepted {
		t.Errorf("a valid surrogate pair must be accepted: %s", message)
	}
	// The control that Raw is not simply refusing everything: ordinary text still passes, and plain text still fails with the rule.
	if accepted, _, _ := rawProbe(t, `{"kind":"text","text":"{\"a\":1}"}`); !accepted {
		t.Error("a plain JSON object must be accepted")
	}
	if accepted, _, _ := rawProbe(t, `{"kind":"text","text":"done"}`); accepted {
		t.Error("bare text must be refused")
	}
}

// TestCSharpJsonResultWhatTheHostReceivesForALoneSurrogate pins, through the real engine and the real string lowering, what the host is given. MEASURED
// on the string-returning SDK before the change: the host received `22 ef bf bd 22` (U+FFFD) for a lone high and a lone low surrogate, silently. With a
// JsonResult the unchecked path is gone: Raw refuses, and Of writes an ASCII escape that nothing downstream can alter.
func TestCSharpJsonResultWhatTheHostReceivesForALoneSurrogate(t *testing.T) {
	store := newFakeUpdateStore()
	ofLone, _ := store.add("of_lone", "x")
	rawLone, rawLoneProm := store.add("raw_lone", "x")
	ofPair, _ := store.add("of_pair", "x")
	res := runConformanceEntry(t, "e_lone_surrogate_handlers", entryRun{WorkflowID: "wf-lone", Options: withUpdates(store)})
	if res.Err != nil || res.Suspended != nil {
		t.Fatalf("the entry: err=%v suspended=%v", res.Err, res.Suspended != nil)
	}

	result, errMsg, done := store.outcome(ofLone)
	if !done || errMsg != "" {
		t.Fatalf("of_lone: done=%v error=%q", done, errMsg)
	}
	if result != "\"a\\uFFFDb\"" {
		t.Errorf("of_lone reached the host as %q, want the ASCII escape \"a\\uFFFDb\"", result)
	}
	for i := 0; i < len(result); i++ {
		if result[i] >= 0x80 {
			t.Errorf("of_lone reached the host with a non-ASCII byte %#x at %d: %q", result[i], i, result)
		}
	}
	if !json.Valid([]byte(result)) {
		t.Errorf("of_lone is not a JSON document by the host's rule: %q", result)
	}

	result, errMsg, done = store.outcome(rawLone)
	if !done || result != "" || !strings.Contains(errMsg, "not a JSON document") {
		t.Errorf("raw_lone: done=%v result=%q error=%q, want a rejection naming the rule and no result", done, result, errMsg)
	}
	if _, ok := store.rejected[rawLoneProm]; !ok {
		t.Errorf("raw_lone: the caller's promise %s was not rejected (resolved=%v rejected=%v)", rawLoneProm, store.resolved, store.rejected)
	}

	result, errMsg, done = store.outcome(ofPair)
	if !done || errMsg != "" || !json.Valid([]byte(result)) {
		t.Errorf("of_pair: done=%v result=%q error=%q, want a valid document", done, result, errMsg)
	}
	var decoded string
	if err := json.Unmarshal([]byte(result), &decoded); err != nil || decoded != "\U0001F600" {
		t.Errorf("of_pair decodes to %q (err %v), want the character the pair spells", decoded, err)
	}
}
