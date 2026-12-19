//go:build chaos

package chaos

import "testing"

// Every script guest claims the same operation vocabulary, and the benchmark's five rows drive only some of it: NO row sends
// side_effect, on any guest. An op that is documented, compiled and never run is a mechanism wired to nothing — the guest would go on
// claiming it through a rename or a broken host call and nothing would notice.
//
// This runs each op ONCE through a real worker, the recording service and a real database, and asserts the effects the service
// RECEIVED, in order. It runs for whichever guest CLEAT_CHAOS_GUEST selects, so it covers the Go guest in the ordinary chaos sweep and the
// Python and C# guests when they are asked for, rather than only in the one session that happened to look.
//
// The signal wait and the sleep both park a fresh run and resume it, so a run that reached the end took the durable path instead of
// returning early. The await_signal case sends no signal on purpose: it must take the MISS branch, which is an effect the service sees.
func TestChaosEveryScriptGuestRunsTheBenchmarkOpsItClaims(t *testing.T) {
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
			o := execute(t, e, scenario{"opcheck_" + c.name, c.ops, nil}, nil)
			if o.Status != "done" {
				t.Fatalf("guest %s: the run did not finish: status %q, error %q, result %q\n--- worker log (tail) ---\n%s",
					guestLanguage(), o.Status, o.ErrMsg, o.Result, tail(o.Log, 2000))
			}
			if got := seqOf(o.Requests); got != c.want {
				t.Errorf("guest %s: the service received %q, want %q: the %s op did not perform the effect it claims", guestLanguage(), got, c.want, c.name)
			}
		})
	}
}
