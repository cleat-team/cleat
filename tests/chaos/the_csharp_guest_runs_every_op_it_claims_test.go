//go:build chaos

package chaos

import "testing"

// The C# guest CLAIMS four operations in its doc comment and tests/chaos/README.md (call, side_effect, await_signal, sleep), and the
// benchmark's five rows drive only three of them: NO row sends side_effect, so without this test that op is a mechanism wired to nothing —
// it compiles, it is named in the docs, and nothing has ever run it.
//
// It runs the guest the way every other row does (a real worker, the recording service, a real database) and asserts the OUTCOMES, not the
// requests alone: a completed run whose effects arrived in order. The sleep and the signal wait both park a fresh run and resume it, so a
// run that reached the end at all took the durable path rather than returning early.
//
// It only runs under `-tags chaos` with CLEAT_CHAOS_GUEST=csharp (which needs docker and the pinned SDK image, like every other C# row in
// this package); with any other guest it returns without asserting anything. It does NOT skip, so it needs no skip-ledger entry: a test
// that does nothing when it was not asked for is not a skip hiding a missing toolchain.
func TestChaosTheCSharpScriptGuestRunsEveryOpItClaims(t *testing.T) {
	if guestLanguage() != "csharp" {
		return
	}
	e := newEnv(t)
	cases := []struct {
		name string
		ops  []op
		// want is the effects the recording service must have received, in order.
		want string
	}{
		{"call", []op{{Op: "call", Name: "A"}}, "A"},
		{"side_effect", []op{{Op: "side_effect", Name: "S"}}, "S"},
		{"await_signal", []op{
			{Op: "call", Name: "A"},
			{Op: "await_signal", Name: "go", Ms: 400, Hit: "HIT", Miss: "MISS"},
		}, "A MISS"},
		{"sleep", []op{{Op: "call", Name: "A"}, {Op: "sleep", Ms: 300}, {Op: "call", Name: "B"}}, "A B"},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			o := execute(t, e, scenario{"probe_" + c.name, c.ops, nil}, nil)
			if o.Status != "done" {
				t.Fatalf("the run did not finish: status %q, error %q, result %q\n--- worker log (tail) ---\n%s",
					o.Status, o.ErrMsg, o.Result, tail(o.Log, 2000))
			}
			if got := seqOf(o.Requests); got != c.want {
				t.Errorf("the service received %q, want %q: the %s op did not perform the effect it claims", got, c.want, c.name)
			}
		})
	}
}
