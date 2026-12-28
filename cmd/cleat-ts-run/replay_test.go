package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// None of these tests needs a guest: the tape, the caller and the fetcher are plain Go. Each one that touches the
// package variable resets it in t.Cleanup, and none runs in parallel (activeTape is a global).

func neverLive(t *testing.T) func() (string, error) {
	t.Helper()
	return func() (string, error) {
		t.Fatal("the live call ran, but a recorded answer should have served it")
		return "", nil
	}
}

func liveAnswer(resp string, calls *int) func() (string, error) {
	return func() (string, error) { *calls++; return resp, nil }
}

// G1
func TestANilTapeCallsLive(t *testing.T) {
	var tape *replayTape
	calls := 0
	got, err := tape.do("DurableCall", "k", liveAnswer("live", &calls))
	if got != "live" || err != nil || calls != 1 {
		t.Fatalf("got %q, %v after %d live calls; want live, nil, 1", got, err, calls)
	}
	if recs, n := tape.freeze(); recs != nil || n != 0 {
		t.Fatalf("a nil tape froze to %v, %d", recs, n)
	}
}

// G2
func TestRecordingAppendsFunctionKeyAndResponseAndRecordsAnErrorAsText(t *testing.T) {
	tape := newRecordingTape()
	calls := 0
	if _, err := tape.do("DurableCall", "DurableCall|a|b|{}", liveAnswer(`{"ok":1}`, &calls)); err != nil {
		t.Fatal(err)
	}
	_, err := tape.do("DurableCall", "DurableCall|c|d|{}", func() (string, error) { return "", errors.New("declined") })
	if err == nil || err.Error() != "declined" {
		t.Fatalf("a recording must pass the live error through; got %v", err)
	}
	recs, _ := tape.freeze()
	if len(recs) != 2 || recs[0].Function != "DurableCall" || recs[0].Key != "DurableCall|a|b|{}" || recs[0].Response != `{"ok":1}` || recs[0].Error != nil {
		t.Fatalf("first record wrong: %+v", recs)
	}
	if recs[1].Error == nil || *recs[1].Error != "declined" {
		t.Fatalf("the error was not recorded as text: %+v", recs[1])
	}
}

// G3
func TestAHitReturnsTheRecordAndNeverRunsLive(t *testing.T) {
	errText := "declined"
	tape := newReplayTape([]hostCallRecord{
		{Function: "DurableCall", Key: "k1", Response: "recorded"},
		{Function: "DurableCall", Key: "k2", Error: &errText},
	})
	if got, err := tape.do("DurableCall", "k1", neverLive(t)); got != "recorded" || err != nil {
		t.Fatalf("hit returned %q, %v", got, err)
	}
	if _, err := tape.do("DurableCall", "k2", neverLive(t)); err == nil || err.Error() != "declined" {
		t.Fatalf("a recorded error must replay as an error with the same text, got %v", err)
	}
	if _, n := tape.freeze(); n != 0 {
		t.Fatalf("hits counted %d divergences", n)
	}
}

// G4
func TestAMissCountsOneAndCallsLive(t *testing.T) {
	tape := newReplayTape([]hostCallRecord{{Function: "DurableCall", Key: "k1", Response: "recorded"}})
	calls := 0
	got, _ := tape.do("DurableCall", "other", liveAnswer("live", &calls))
	// The same key under another FUNCTION is a miss too: Go matches on both.
	tape.do("Fetch", "k1", liveAnswer("live", &calls))
	if got != "live" || calls != 2 {
		t.Fatalf("a miss must run live: got %q after %d calls", got, calls)
	}
	if _, n := tape.freeze(); n != 2 {
		t.Fatalf("divergence = %d, want 2", n)
	}
}

// G5
func TestTwoIdenticalHitsAreNotADivergence(t *testing.T) {
	tape := newReplayTape([]hostCallRecord{{Function: "DurableCall", Key: "k", Response: "r"}})
	for i := 0; i < 2; i++ {
		if got, _ := tape.do("DurableCall", "k", neverLive(t)); got != "r" {
			t.Fatalf("call %d returned %q", i, got)
		}
	}
	if _, n := tape.freeze(); n != 0 {
		t.Fatalf("a record is not consumed; divergence = %d", n)
	}
}

// G6
func TestLoadReplayRefusesWhatIsNotARecording(t *testing.T) {
	write := func(body string) string {
		p := filepath.Join(t.TempDir(), "replay.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, body := range map[string]string{
		"an object":      `{"function":"DurableCall","key":"k"}`,
		"null":           `null`,
		"empty function": `[{"function":"","key":"k","response":""}]`,
		"empty key":      `[{"function":"DurableCall","key":"","response":""}]`,
		"not json":       `[{`,
	} {
		if _, err := loadReplay(write(body)); err == nil {
			t.Errorf("%s was accepted as a recording", name)
		}
	}
	// The control: the empty array is a valid recording (a workflow that made no call), and is not nil.
	got, err := loadReplay(write(`[]`))
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("[] must load as an empty, non-nil history; got %#v, %v", got, err)
	}
	if _, err := loadReplay(filepath.Join(t.TempDir(), "absent.json")); err == nil {
		t.Error("a missing file was accepted")
	}
}

// G7
func TestTheReplayCallerKeyIsGosDurableCallKey(t *testing.T) {
	tape := newRecordingTape()
	inner := &scriptedCaller{answers: map[string]string{"payments/charge": `{"ok":true}`}}
	c := replayCaller{inner: inner, tape: tape}
	if _, err := c.Call(context.Background(), "payments", "charge", `{"amount": 10}`); err != nil {
		t.Fatal(err)
	}
	recs, _ := tape.freeze()
	// cleat/cleattest/cleattest.go:908: "DurableCall|" + service + "|" + operation + "|" + requestJSON
	if len(recs) != 1 || recs[0].Key != `DurableCall|payments|charge|{"amount": 10}` || recs[0].Function != "DurableCall" {
		t.Fatalf("recorded %+v", recs)
	}
}

// The fetch key is a format recorded into replay files, so it is pinned by a literal here, not by calling fetchKey on
// both sides (which would agree with itself whatever it produced). Go's harness has no fetch family to mirror, so the
// format is this harness's own contract (replay.go).
func TestTheFetchKeyFormatIsPinned(t *testing.T) {
	if got, want := fetchKey("POST", "https://a.test/x", `{"h":"1"}`, `{"b":2}`), `Fetch|POST|https://a.test/x|{"h":"1"}|{"b":2}`; got != want {
		t.Fatalf("fetchKey = %q, want %q", got, want)
	}
	// Each component takes part: changing any one yields a different key.
	base := fetchKey("GET", "https://a.test/", "{}", "")
	for name, other := range map[string]string{
		"method":  fetchKey("POST", "https://a.test/", "{}", ""),
		"url":     fetchKey("GET", "https://b.test/", "{}", ""),
		"headers": fetchKey("GET", "https://a.test/", `{"x":"1"}`, ""),
		"body":    fetchKey("GET", "https://a.test/", "{}", "payload"),
	} {
		if other == base {
			t.Errorf("changing the %s left the key unchanged", name)
		}
	}
}

// A recorded fetch is a hit only when headers and body match as well as method and URL; otherwise it is a divergence
// served live.
func TestAFetchWithOtherHeadersOrBodyIsAMiss(t *testing.T) {
	recorded := hostCallRecord{
		Function: "Fetch", Key: `Fetch|GET|https://a.test/|{"x":"1"}|payload`, Response: `{"status":200,"headers":{},"body":"A"}`,
	}
	cases := map[string][2]string{
		"same":    {`{"x":"1"}`, "payload"},
		"headers": {`{"x":"2"}`, "payload"},
		"body":    {`{"x":"1"}`, "other"},
	}
	for name, c := range cases {
		f := &scriptedFetcher{script: map[string]fetchScript{"GET https://a.test/": {Status: 200, Body: "LIVE"}}}
		activeTape = newReplayTape([]hostCallRecord{recorded})
		got, err := f.Fetch(context.Background(), "GET", "https://a.test/", c[0], c[1])
		_, n := activeTape.freeze()
		activeTape = nil
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		wantHit := name == "same"
		if hit := strings.Contains(got, `"body":"A"`); hit != wantHit {
			t.Errorf("%s: hit=%v, want %v (got %q)", name, hit, wantHit, got)
		}
		wantDiv := 1
		if wantHit {
			wantDiv = 0
		}
		if n != wantDiv {
			t.Errorf("%s: divergence = %d, want %d", name, n, wantDiv)
		}
	}
}

// G8
func TestAFetchHitLeavesNoRequestRow(t *testing.T) {
	f := &scriptedFetcher{script: map[string]fetchScript{"GET https://b.test/": {Status: 200, Body: "B"}}}
	activeTape = newReplayTape([]hostCallRecord{{
		Function: "Fetch", Key: `Fetch|GET|https://a.test/|{}|`, Response: `{"status":200,"headers":{},"body":"A"}`,
	}})
	t.Cleanup(func() { activeTape = nil })

	got, err := f.Fetch(context.Background(), "GET", "https://a.test/", "{}", "")
	if err != nil || !strings.Contains(got, `"body":"A"`) {
		t.Fatalf("hit returned %q, %v", got, err)
	}
	if rows := f.requestList(); len(rows) != 0 {
		t.Fatalf("a hit consulted the script: %v", rows)
	}
	got, err = f.Fetch(context.Background(), "GET", "https://b.test/", "{}", "")
	if err != nil || !strings.Contains(got, `"body":"B"`) {
		t.Fatalf("miss returned %q, %v", got, err)
	}
	if rows := f.requestList(); len(rows) != 1 {
		t.Fatalf("a miss must reach the script once: %v", rows)
	}
	if _, n := activeTape.freeze(); n != 1 {
		t.Fatalf("divergence = %d, want 1", n)
	}
}

// G9
func TestCheckReplayFlags(t *testing.T) {
	if err := checkReplayFlags(true, "x"); err == nil {
		t.Error("-record with -replay was accepted")
	}
	if err := checkReplayFlags(true, ""); err != nil {
		t.Errorf("-record alone refused: %v", err)
	}
	if err := checkReplayFlags(false, "x"); err != nil {
		t.Errorf("-replay alone refused: %v", err)
	}
}

// G10
func TestAFrozenTapeNeitherAppendsNorCounts(t *testing.T) {
	rec := newRecordingTape()
	rec.do("DurableCall", "a", func() (string, error) { return "1", nil })
	before, _ := rec.freeze()
	rec.do("DurableCall", "late", func() (string, error) { return "2", nil }) // a goroutine finishing after Execute
	after, _ := rec.freeze()
	if len(before) != 1 || len(after) != 1 {
		t.Fatalf("snapshot changed after freeze: %d then %d", len(before), len(after))
	}

	rep := newReplayTape(nil)
	rep.freeze()
	calls := 0
	rep.do("DurableCall", "unrecorded", liveAnswer("x", &calls))
	if _, n := rep.freeze(); n != 0 || calls != 1 {
		t.Fatalf("after freeze a replay miss counted %d and ran live %d times; want 0 and 1", n, calls)
	}
}

// G11: a fetch refused for want of a Fetcher is an event, never a recording (and never a replay hit).
func TestCheckFetchAttemptedSeesARefusedFetch(t *testing.T) {
	refused := []engine.EventRecord{{EventType: engine.EventTypeCall}, {EventType: engine.EventTypeFetch, FetchMethod: "GET", FetchURL: "https://a.test/"}}
	err := checkFetchAttempted(refused, false)
	if err == nil || !strings.Contains(err.Error(), "GET https://a.test/") {
		t.Fatalf("a fetch with no script was not refused, or does not name the request: %v", err)
	}
	if err := checkFetchAttempted(refused, true); err != nil {
		t.Errorf("with a fetch script the fetch is recorded, so this is no finding: %v", err)
	}
	if err := checkFetchAttempted([]engine.EventRecord{{EventType: engine.EventTypeCall}}, false); err != nil {
		t.Errorf("no fetch happened, yet: %v", err)
	}
}

// G13: a recording that saw nothing is `[]`, never `null`.
func TestAnEmptyRecordingFreezesNonNil(t *testing.T) {
	recs, n := newRecordingTape().freeze()
	if recs == nil || len(recs) != 0 || n != 0 {
		t.Fatalf("an empty recording froze to %#v, %d; want a non-nil empty slice", recs, n)
	}
}

func TestHasScript(t *testing.T) {
	if !hasScript([]string{"locks=a.json", "fetch=b.json"}, "fetch") {
		t.Error("fetch=b.json not found")
	}
	if hasScript([]string{"fetchy=a.json", "fetch"}, "fetch") {
		t.Error("a name that merely starts with fetch matched")
	}
}
