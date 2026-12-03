package engine

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// The history route writes []EventRecord through writeJSON, which redacts every EventRecord it writes and then encodes it with json.NewEncoder. This is that
// path without the HTTP server; the same assertion over the real route lands with the handlers change of cleat#4514.
func eventCallerEgressEncode(t *testing.T, rec EventRecord) (EventRecord, string) {
	t.Helper()
	out := RedactEventRecordsForEgress([]EventRecord{rec})
	if len(out) != 1 {
		t.Fatalf("RedactEventRecordsForEgress returned %d records", len(out))
	}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(out); err != nil {
		t.Fatal(err)
	}
	return out[0], buf.String()
}

// (a) A caller whose keys are in an order a re-encode would change comes out of egress byte for byte.
func TestEventCallerEgressLeavesTheDocumentByteForByte(t *testing.T) {
	const doc = `{"sub":"x","obo":"y"}`
	for _, et := range []EventType{EventTypeUpdateReceived, EventTypeSignalReceived} {
		got, text := eventCallerEgressEncode(t, EventRecord{Step: 1, EventType: et, Caller: doc})
		if got.Caller != doc {
			t.Errorf("%s: Caller after egress = %q, want it byte for byte %q", et, got.Caller, doc)
		}
		if want := `"caller":"{\"sub\":\"x\",\"obo\":\"y\"}"`; !strings.Contains(text, want) {
			t.Errorf("%s: the encoded history lacks %s: %s", et, want, text)
		}
	}
}

// (b) The known-positive: Caller is classified as DATA, so a secret-named key inside it is redacted at egress and "sub" is not.
func TestEventCallerEgressRedactsASecretNamedClaimAndKeepsTheSubject(t *testing.T) {
	const doc = `{"sub":"x","api_key":"k"}`
	// The control: Redact itself rewrites this literal. Without it, a pass below could mean Redact never touches it.
	if Redact(doc) == doc {
		t.Fatalf("control: Redact left %s unchanged, so this test cannot tell data from metadata", doc)
	}
	got, _ := eventCallerEgressEncode(t, EventRecord{Step: 1, EventType: EventTypeUpdateReceived, Caller: doc})
	if got.Caller == doc || strings.Contains(got.Caller, `"k"`) {
		t.Errorf("Caller after egress = %q: the api_key value was not redacted, so Caller is not classified as data", got.Caller)
	}
	if !strings.Contains(got.Caller, `"sub":"x"`) {
		t.Errorf("Caller after egress = %q: the subject was lost", got.Caller)
	}
}
