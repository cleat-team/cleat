package typescript

// cleat#5211 and cleat#5213: the host's text beside each decoded value, and the id `defer` resolves with. Every test reads the text the
// guest was handed against what the STORE held, so a member that re-encoded its decoded value (`JSON.stringify`, `String`) is told apart
// from one that kept the host's bytes: the stores below hold text whose canonical re-encoding differs (a space after the colon).
//
// The cron row of #5211 (`listCrons().inputText`) is not here: the in-process engine has no workflow store (typescript_schedules_test.go),
// so no schedule can be listed. The hostcalls leg's `list-crons` cases measure it against a real one.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

const hostTextEntries = "host_text_defer,host_text_signal,host_text_promise,host_text_children,host_text_scope,host_text_scope_refused"

func buildHostText(t *testing.T) []byte {
	t.Helper()
	root := needToolchain(t)
	src := "tests/typescript/testdata/workflows/host_text.ts"
	res := build(t, root, src, hostTextEntries)
	if res.exit != 0 {
		t.Fatalf("building %s failed (exit %d):\n%s", src, res.exit, res.output)
	}
	wasm, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	return wasm
}

func runHostText(t *testing.T, wasm []byte, entry string, extra ...engine.EngineOption) (string, []engine.EventRecord) {
	t.Helper()
	e, closeRT := newEngineWith(t, extra...)
	defer closeRT()
	raw, history, susp, _, _, err := e.Execute(context.Background(), wasm, entry, json.RawMessage(`{}`))
	if err != nil || susp != nil {
		t.Fatalf("%s: susp=%v err=%v", entry, susp, err)
	}
	return raw, history
}

// pair reads a [decoded, text] pair from a decoded result: the text is what the host held, the decoded value is the SDK's own form of it.
func pair(t *testing.T, v any) (decoded any, text string) {
	t.Helper()
	p, ok := v.([]any)
	if !ok || len(p) != 2 {
		t.Fatalf("want a [decoded, text] pair, got %#v", v)
	}
	s, ok := p[1].(string)
	if !ok {
		t.Fatalf("the text half of %#v is not a string", p)
	}
	return p[0], s
}

func TestTypeScriptDeferResolvesWithTheHostsId(t *testing.T) {
	wasm := buildHostText(t)
	raw, history := runHostText(t, wasm, "host_text_defer")
	var got struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	// The host mints `defer-<step>`; the first call of the run is step 0. The registration event is the host's record of the same step.
	if got.ID != "defer-0" {
		t.Errorf("ctx.defer resolved with %q, want the host's id %q", got.ID, "defer-0")
	}
	if n := len(eventsOfType(history, engine.EventTypeDefer)); n != 1 {
		t.Errorf("the history holds %d defer events, want 1", n)
	}
}

func TestTypeScriptWaitForSignalCarriesThePayloadTextAsTheHostStoredIt(t *testing.T) {
	wasm := buildHostText(t)
	// A space after each colon and comma: JSON.stringify of the decoded object would drop both.
	const stored = `{"ok": true, "n": [1, 2]}`
	raw, _ := runHostText(t, wasm, "host_text_signal", engine.WithSignalStore(newMemSignalsE2E(map[string][]string{"go": {stored}})))
	var got struct {
		Payload     map[string]any `json:"payload"`
		PayloadText string         `json:"payloadText"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.PayloadText != stored {
		t.Errorf("payloadText = %q, want the stored text %q byte for byte", got.PayloadText, stored)
	}
	if got.Payload["ok"] != true {
		t.Errorf("payload = %v, want the decoded object: the decoded field must be unchanged", got.Payload)
	}
}

func TestTypeScriptAwaitPromiseCarriesTheValueTextAsTheStoreHoldsIt(t *testing.T) {
	wasm := buildHostText(t)
	raw, _ := runHostText(t, wasm, "host_text_promise", engine.WithPromiseStore(newMemPromises()))
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		key     string
		decoded any
		text    string
	}{
		// resolvePromise("v1") stores the JSON string with its quotes; the decoded value is the string without them.
		{"quoted", "v1", `"v1"`},
		// rawText("ok") stores `ok`, which is not JSON: the decoded value falls back to the text, and the text is `ok`.
		{"raw", "ok", `ok`},
		// The store resolves "answered" with `{"greeting":"pong"}`.
		{"answered", map[string]any{"greeting": "pong"}, `{"greeting":"pong"}`},
	} {
		decoded, text := pair(t, got[c.key])
		if text != c.text {
			t.Errorf("%s: valueText = %q, want the stored text %q", c.key, text, c.text)
		}
		if a, b := toJSON(decoded), toJSON(c.decoded); a != b {
			t.Errorf("%s: value = %s, want %s: the decoded field must be unchanged", c.key, a, b)
		}
	}
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestTypeScriptChildResultsCarryTheStoresTextThroughAwaitAllAwaitAnyAndPollChild(t *testing.T) {
	wasm := buildHostText(t)
	script := map[string]engine.ChildOutcome{
		// A space after the colon: the canonical re-encoding of the decoded value would not have it.
		"alpha": {Completed: true, Result: `{"v": 1}`},
		"beta":  {Completed: true, Result: `{"v": 2}`},
	}
	raw, _ := runHostText(t, wasm, "host_text_children", engine.WithChildWorkflowStore(newMemChildren(script)))
	var got struct {
		Polled any   `json:"polled"`
		All    []any `json:"all"`
		Any    any   `json:"any"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	check := func(label string, v any, wantText string) {
		decoded, text := pair(t, v)
		if text != wantText {
			t.Errorf("%s: valueText = %q, want the store's text %q", label, text, wantText)
		}
		if m, _ := decoded.(map[string]any); m["v"] == nil {
			t.Errorf("%s: value = %v, want the decoded object: the decoded field must be unchanged", label, decoded)
		}
	}
	check("pollChild", got.Polled, `{"v": 1}`)
	if len(got.All) != 2 {
		t.Fatalf("awaitAll answered %d outcomes, want 2", len(got.All))
	}
	check("awaitAll[0]", got.All[0], `{"v": 1}`)
	check("awaitAll[1]", got.All[1], `{"v": 2}`)
	// awaitAny([beta]): one child, so the winner does not depend on which of two finished children the host reports first.
	check("awaitAny", got.Any, `{"v": 2}`)
}

func TestTypeScriptSetScopeCarriesTheHostsTextForThePreviousScope(t *testing.T) {
	wasm := buildHostText(t)
	raw, _ := runHostText(t, wasm, "host_text_scope", engine.WithConcurrencyKeyStore(acquiringKeys{grant: true}))
	type prev struct {
		ObjectType  string `json:"objectType"`
		InstanceKey string `json:"instanceKey"`
		Text        string `json:"text"`
	}
	var got struct {
		First  prev `json:"first"`
		Second prev `json:"second"`
		Third  prev `json:"third"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	// The first answer is the empty scope, the second the first call's, the third the second's.
	for i, c := range []struct{ got, want prev }{
		{got.First, prev{"", "", ""}},
		{got.Second, prev{"order", "o-1", "vo:order:o-1:"}},
		{got.Third, prev{"order", "a-b", "vo:order:a-b:"}},
	} {
		if c.got != c.want {
			t.Errorf("setScope call %d resolved %+v, want %+v", i+1, c.got, c.want)
		}
	}
}

// cleat#5250: a name the host refuses (a `:`, or one longer than it accepts) used to reject with 64 KiB of NUL characters, because the
// host writes no text for a refused argument and the SDK read its whole zeroed answer buffer as the previous scope. It now rejects with
// a message that names the call and the rule, a long key is clipped in it, and the scope held before it still holds.
func TestTypeScriptSetScopeRefusesANameTheHostRefuses(t *testing.T) {
	wasm := buildHostText(t)
	raw, history := runHostText(t, wasm, "host_text_scope_refused", engine.WithConcurrencyKeyStore(acquiringKeys{grant: true}))
	var got struct {
		Refused []string `json:"refused"`
		Scope   struct {
			ObjectType  string `json:"objectType"`
			InstanceKey string `json:"instanceKey"`
		} `json:"scope"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Refused) != 3 {
		t.Fatalf("want 3 refusal messages, got %d: %q", len(got.Refused), got.Refused)
	}
	for i, msg := range got.Refused {
		if !strings.Contains(msg, "the host refused setScope") || !strings.Contains(msg, "contain only ASCII letters") {
			t.Errorf("refusal %d = %.200q, want the call and the rule named", i, msg)
		}
		if strings.ContainsRune(msg, 0) {
			t.Errorf("refusal %d carries a NUL character (%d bytes)", i, len(msg))
		}
	}
	// The long key is clipped to its first 80 characters, quoted, then a `…`: the message must not grow with the argument. Pin the clipped
	// key itself rather than the message length, so rewording the fixed text cannot redden this.
	if want := `"a:` + strings.Repeat("b", 78) + `"…`; !strings.Contains(got.Refused[2], want) {
		t.Errorf("the long refusal does not echo the key as its first 80 characters and a …: %.300q", got.Refused[2])
	}
	if strings.Contains(got.Refused[2], strings.Repeat("b", 79)) {
		t.Errorf("the long refusal carries more than 78 of the key's b characters: %d bytes", len(got.Refused[2]))
	}
	if got.Scope.ObjectType != "order" || got.Scope.InstanceKey != "o-1" {
		t.Errorf("getScope() after the refusals = %+v, want order/o-1: a refusal takes no scope", got.Scope)
	}
	if n := len(eventsOfType(history, engine.EventTypeScopeAcquired)); n != 1 {
		t.Errorf("the history holds %d scope_acquired events, want 1 (only the accepted call)", n)
	}
}
