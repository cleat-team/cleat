//go:build chaos

package chaos

import (
	"bytes"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// Every row that deploys through deploy(t, env.db, env.wasm, ...) runs the guest CLEAT_CHAOS_GUEST names, because build() makes env.wasm from it. That is a claim about
// the BYTES a row deploys, and it was being read off the env var; this reads the bytes. A WebAssembly binary starts \0asm then a 4-byte version/layer word: a core module is
// 01 00 00 00 and a component is 0d 00 01 00. So a "Python" row that was quietly running the Go core module (or the reverse) fails here instead of passing for the wrong guest
// (it was written for the kill-while-held row, which deploys env.wasm: a report that its Python arm always ran the Go guest was wrong, measured, and what settles such a question
// is the binary, not the log's silence about Python).
//
// For a C# guest the version word is necessary and NOT sufficient: an UNSTAMPED C# component has exactly the same component header and is detected as Python
// (wasm/metadata.go's DetectLanguage falls through to the component header), so a C# row could run a component nobody can attribute to a language. The stamp is what
// makes it csharp, so it is read here too — and the negative control below is the case that proves the assertion can disagree: the same bytes with the language
// stripped must NOT be detected as csharp. Without it this test would pass on a component whose stamp happens to say csharp for a reason other than the build's.
func TestChaosTheDeployedScriptGuestIsTheLanguageThatWasAskedFor(t *testing.T) {
	e := newEnv(t)
	if len(e.wasm) < 8 || !bytes.Equal(e.wasm[:4], []byte{0x00, 'a', 's', 'm'}) {
		t.Fatalf("UNMEASURED: env.wasm (%d bytes) is not a WebAssembly binary", len(e.wasm))
	}
	core, component := []byte{0x01, 0, 0, 0}, []byte{0x0d, 0, 0x01, 0}
	got := e.wasm[4:8]
	switch guestLanguage() {
	case "python", "csharp":
		if !bytes.Equal(got, component) {
			t.Errorf("CLEAT_CHAOS_GUEST=%s but the deployed guest's version word is % x, want a component (% x): the row would run the wrong guest", guestLanguage(), got, component)
		}
	default:
		if !bytes.Equal(got, core) {
			t.Errorf("CLEAT_CHAOS_GUEST=%q but the deployed guest's version word is % x, want a core module (% x)", guestLanguage(), got, core)
		}
	}
	if guestLanguage() == "csharp" {
		if got := wasm.DetectLanguage(e.wasm); got != "csharp" {
			t.Errorf("CLEAT_CHAOS_GUEST=csharp but the deployed component is detected as %q: an unstamped C# component is routed and charged as Python, "+
				"so the row would be a C# number about another language", got)
		}
		// The known-positive: the same bytes with no language in the stamp. It must not answer csharp, or the assertion above could not have failed.
		bare, err := wasm.WriteMetadata(e.wasm, &wasm.Metadata{WorkflowName: "chaos_script", WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1})
		if err != nil {
			t.Fatalf("stripping the language from a copy of the guest: %v", err)
		}
		if got := wasm.DetectLanguage(bare); got == "csharp" {
			t.Errorf("the unstamped copy is still detected as csharp (%q): the stamp assertion cannot disagree, so it verifies nothing", got)
		}
	}
	t.Logf("guest=%s version word % x, %d bytes", guestLanguage(), got, len(e.wasm))
}
