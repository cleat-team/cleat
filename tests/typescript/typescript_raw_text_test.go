package typescript

// rawText (cleat#5241, cleat#5218): the way a member that JSON-encodes its argument sends a text as given. Every test here reads what
// reached the HOST (the recorded request, the stored promise text, the recorded cron input), not what the SDK says it sent, because
// the defect was a change to the bytes between the two.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

const rawTextEntries = "raw_text_send,raw_text_values,raw_text_resolve,raw_text_cron_empty,raw_text_refused,raw_text_retry"

func buildRawText(t *testing.T) []byte {
	t.Helper()
	root := needToolchain(t)
	src := "tests/typescript/testdata/workflows/raw_text.ts"
	res := build(t, root, src, rawTextEntries)
	if res.exit != 0 {
		t.Fatalf("building %s failed (exit %d):\n%s", src, res.exit, res.output)
	}
	wasm, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	return wasm
}

// runRawText executes one entry on an engine with the scripted caller and no workflow store, and requires it not to suspend.
func runRawText(t *testing.T, wasm []byte, entry, input string, extra ...engine.EngineOption) (string, []engine.EventRecord) {
	t.Helper()
	e, closeRT := newCallsEngine(t, newScriptedCaller(), extra...)
	defer closeRT()
	raw, history, susp, _, _, err := e.Execute(context.Background(), wasm, entry, json.RawMessage(input))
	if err != nil {
		t.Fatalf("%s: running the workflow: %v", entry, err)
	}
	if susp != nil {
		t.Fatalf("%s: the workflow suspended (%s)", entry, susp.Reason)
	}
	return raw, history
}

// TestTypeScriptRawTextAtThePayloadLimitReachesTheHostWhole: a text of exactly the host's limit is accepted as a rawText, and the
// value form of the same text is refused (the two quotes make it limit + 2). That second half pins the value form as unchanged.
func TestTypeScriptRawTextAtThePayloadLimitReachesTheHostWhole(t *testing.T) {
	wasm := buildRawText(t)
	// The limit is a package global that the engine reads when it reads a guest string. The leg lowers it to the case's limit for the
	// same reason: the case is "exactly the limit", and the default (2 MiB) would make the text enormous. Restored on cleanup;
	// this package runs no parallel test, so nothing else reads it meanwhile.
	const limit = 4096
	saved := engine.MaxWasmStringLen
	engine.MaxWasmStringLen = limit
	t.Cleanup(func() { engine.MaxWasmStringLen = saved })

	raw, history := runRawText(t, wasm, "raw_text_send", `{"n":4096,"raw":true}`)
	var got struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("the result is not the object this test expects: %v\n%.400s", err, raw)
	}
	if got.Message != "" {
		t.Fatalf("send(rawText(text of exactly the limit)) was refused: %q", got.Message)
	}
	sends := eventsOfType(history, engine.EventTypeDurableSend)
	if len(sends) != 1 {
		t.Fatalf("the history holds %d durable_send events, want 1", len(sends))
	}
	if want := strings.Repeat("a", limit); sends[0].Request != want {
		t.Errorf("the host recorded a request of %d bytes (%.20q...), want the %d-byte text exactly as given", len(sends[0].Request), sends[0].Request, limit)
	}

	raw, history = runRawText(t, wasm, "raw_text_send", `{"n":4096,"raw":false}`)
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("the result is not the object this test expects: %v\n%.400s", err, raw)
	}
	if got.Message == "" {
		t.Errorf("send of the plain %d-character string was accepted: the value form is JSON-encoded (limit + 2 bytes) and must still be refused", limit)
	}
	if n := len(eventsOfType(history, engine.EventTypeDurableSend)); n != 0 {
		t.Errorf("the refused value-form send left %d durable_send event(s)", n)
	}
}

// TestTypeScriptRawTextIsSentAsIsAndAValueIsStillEncoded: the three requests the host recorded, in order.
func TestTypeScriptRawTextIsSentAsIsAndAValueIsStillEncoded(t *testing.T) {
	wasm := buildRawText(t)
	_, history := runRawText(t, wasm, "raw_text_values", `{}`)
	var got []string
	for _, ev := range eventsOfType(history, engine.EventTypeDurableSend) {
		got = append(got, ev.Request)
	}
	want := []string{`ok`, `"ok"`, `{"a":1}`}
	if strings.Join(got, "|") != strings.Join(want, "|") || len(got) != len(want) {
		t.Errorf("the host recorded the requests %q, want %q: rawText(\"ok\") is `ok`, the string \"ok\" is `\"ok\"`, an object is its JSON", got, want)
	}
}

// TestTypeScriptResolvePromiseWithRawTextStoresTheText: the store holds `ok` for a rawText and `"ok"` for the same string as a value.
func TestTypeScriptResolvePromiseWithRawTextStoresTheText(t *testing.T) {
	wasm := buildRawText(t)
	store := newMemPromises()
	raw, _ := runRawText(t, wasm, "raw_text_resolve", `{}`, engine.WithPromiseStore(store))
	var ids struct {
		Raw   string `json:"raw"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		t.Fatalf("the result is not the object this test expects: %v\n%.400s", err, raw)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if got := store.byID[ids.Raw]; got.status != "resolved" || got.result != "ok" {
		t.Errorf("resolvePromise(rawText(\"ok\")) left the promise %+v, want resolved with the text `ok`", got)
	}
	if got := store.byID[ids.Value]; got.status != "resolved" || got.result != `"ok"` {
		t.Errorf("resolvePromise(\"ok\") left the promise %+v, want resolved with the JSON string `\"ok\"`", got)
	}
}

// TestTypeScriptRawTextEmptyCronInputSendsNoBytes: `rawText("")` reaches the host empty, which the host reads as no input, and the
// value "" is the two-byte JSON string. The event is recorded before the (no store) refusal, so it shows what the host was given.
func TestTypeScriptRawTextEmptyCronInputSendsNoBytes(t *testing.T) {
	wasm := buildRawText(t)
	_, history := runRawText(t, wasm, "raw_text_cron_empty", `{}`)
	var got []string
	for _, ev := range eventsOfType(history, engine.EventTypeScheduleCron) {
		got = append(got, ev.CronInput)
	}
	want := []string{``, `""`}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("the host recorded the cron inputs %q, want %q", got, want)
	}
}

// TestTypeScriptRawTextOutsideAnAcceptingArgumentIsRefused: a rawText where the member does not accept one, or nested in a value, and
// a text that is not a string, each throw a TypeError that names rawText, and nothing reaches the host.
func TestTypeScriptRawTextOutsideAnAcceptingArgumentIsRefused(t *testing.T) {
	wasm := buildRawText(t)
	raw, history := runRawText(t, wasm, "raw_text_refused", `{}`)
	var got map[string]string
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("the result is not the object this test expects: %v\n%.400s", err, raw)
	}
	for _, k := range []string{"call", "nested", "notAString"} {
		if !strings.HasPrefix(got[k], "TypeError: ") || !strings.Contains(got[k], "rawText") {
			t.Errorf("%s threw %q, want a TypeError naming rawText", k, got[k])
		}
	}
	for _, typ := range []engine.EventType{engine.EventTypeCall, engine.EventTypeDurableSend} {
		if n := len(eventsOfType(history, typ)); n != 0 {
			t.Errorf("a refused rawText left %d %s event(s): nothing may reach the host", n, typ)
		}
	}
}

// TestTypeScriptRawTextThroughCallRetryIsNotReSerialised: the retry binding parses and rewrites a value's request, so a raw text that is
// not JSON used to be refused there, and raw JSON would have come back with its keys sorted. The host must see the text as given, and
// the plain value must keep the bytes the binding has always recorded (sorted keys).
func TestTypeScriptRawTextThroughCallRetryIsNotReSerialised(t *testing.T) {
	wasm := buildRawText(t)
	_, history := runRawText(t, wasm, "raw_text_retry", `{}`)
	var got []string
	for _, ev := range eventsOfType(history, engine.EventTypeCall) {
		got = append(got, ev.Request)
	}
	want := []string{`not json {`, `{"b":1,"a":2}`, `{"a":2,"b":1}`}
	if len(got) != len(want) || strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("the host recorded the requests %q, want %q: a rawText is sent as given, a value is still re-serialised with sorted keys", got, want)
	}
}
