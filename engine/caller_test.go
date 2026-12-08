package engine

import (
	"encoding/json"
	"testing"
)

// TestCallerStoreDocumentIsOneEscapedSubKey pins Caller.Document: one compact "sub" key, escaped by encoding/json, "" for no subject and for a subject with a NUL byte.
func TestCallerStoreDocumentIsOneEscapedSubKey(t *testing.T) {
	if got, want := (Caller{Subject: "key:abc"}).Document(), `{"sub":"key:abc"}`; got != want {
		t.Errorf("plain subject: Document() = %q, want %q", got, want)
	}
	if got := (Caller{}).Document(); got != "" {
		t.Errorf("empty subject: Document() = %q, want \"\" (no caller)", got)
	}
	if got := (Caller{Subject: "x\x00y"}).Document(); got != "" {
		t.Errorf("NUL subject: Document() = %q, want \"\" (no caller recorded)", got)
	}
	const quoted = `a"b\c`
	var m map[string]string
	if err := json.Unmarshal([]byte((Caller{Subject: quoted}).Document()), &m); err != nil {
		t.Errorf("subject with a quote and a backslash: Document() is not JSON: %v", err)
	} else if len(m) != 1 || m["sub"] != quoted {
		t.Errorf("subject with a quote and a backslash: decoded %v, want exactly {sub: %q}", m, quoted)
	}
	// encoding/json HTML-escapes < as the six characters \u003c; a store compares stored bytes with Document()'s output, so the escaped form is pinned.
	if got, want := (Caller{Subject: "a<b"}).Document(), `{"sub":"a\u003cb"}`; got != want {
		t.Errorf("HTML character: Document() = %q, want %q", got, want)
	}
}
