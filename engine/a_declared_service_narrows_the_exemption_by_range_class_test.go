package engine

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
)

// cleat#4515 S2b. A services-file entry permits loopback and RFC1918-and-like
// space separately (its `loopback` and `private` fields). The engine half is a
// second exemption hook that is told WHICH class the address fell in, so a
// caller can admit one and refuse the other.
//
// These tests are written at the layer that decides it -- checkAddr, through
// the DialContext entry point -- because that is where the class split lives.
// The worker-level half drives the real production closure against IP literals;
// the two halves are stated separately in the PR rather than claimed as one
// end-to-end test.

// TestTheDeniedRangesCarryTheirClass is derived FROM the table: a range added
// later is classified, or this fails. Without it a new exemptible range would
// silently carry the zero class, and the only way it is reachable from a
// refusal is through a class-carrying entry -- so "unknown" would become an
// operator-facing field name.
func TestTheDeniedRangesCarryTheirClass(t *testing.T) {
	if len(deniedRanges) == 0 {
		t.Fatal("the floor table is empty; this test measured nothing")
	}
	// The exact split, written out rather than inferred, so a range moving
	// between classes is a failure rather than a silently different table.
	loopback := map[string]bool{"127.0.0.0/8": true, "::1/128": true}
	private := map[string]bool{
		"10.0.0.0/8": true, "172.16.0.0/12": true, "192.168.0.0/16": true,
		"100.64.0.0/10": true, "fc00::/7": true,
	}
	exemptible := 0
	for _, d := range deniedRanges {
		name := d.prefix.String()
		if !d.exemptible {
			if d.class != 0 {
				t.Errorf("%s cannot be exempted but carries class %q; no exemption reaches it, "+
					"so no class is ever reported for it", name, d.class)
			}
			if loopback[name] || private[name] {
				t.Errorf("%s is in the expected exemptible set but the table marks it non-exemptible", name)
			}
			continue
		}
		exemptible++
		switch {
		case loopback[name]:
			if d.class != EgressRangeLoopback {
				t.Errorf("%s is a loopback range but carries class %q", name, d.class)
			}
		case private[name]:
			if d.class != EgressRangePrivate {
				t.Errorf("%s is a private range but carries class %q", name, d.class)
			}
		default:
			t.Errorf("%s is exemptible and is in neither expected class; classify it deliberately "+
				"in deniedRanges and in this test", name)
		}
	}
	if exemptible != len(loopback)+len(private) {
		t.Errorf("the table has %d exemptible ranges; the expected split names %d -- one was added "+
			"or removed without a class decision", exemptible, len(loopback)+len(private))
	}
	if got := EgressRangeClass(0).String(); got != "unknown" {
		t.Errorf("the zero class renders %q, want \"unknown\" -- a refusal must never name a field "+
			"an operator cannot set", got)
	}
}

// TestAClassAwareExemptionAdmitsOnlyItsOwnClass walks the addresses an operator
// might point a declared service at. For each, the hook is built to admit the
// OTHER class (and then the matching one, as the known-positive), and the
// assertion is on whether a dial happened -- not only on an error string. A
// refusal that still dialled would pass an error-message test and prove
// nothing about whether a request left.
func TestAClassAwareExemptionAdmitsOnlyItsOwnClass(t *testing.T) {
	for _, tc := range []struct {
		addr  string
		class EgressRangeClass
		why   string
	}{
		{"127.0.0.1", EgressRangeLoopback, "loopback v4 -- the worker's own API and admin surface"},
		{"::1", EgressRangeLoopback, "loopback v6"},
		{"::ffff:127.0.0.1", EgressRangeLoopback, "loopback wearing a v6 costume; Unmap runs before the table"},
		{"10.0.0.5", EgressRangePrivate, "RFC1918"},
		{"192.168.1.9", EgressRangePrivate, "RFC1918, the other common shape"},
		{"100.64.0.1", EgressRangePrivate, "CGNAT, which is what a tailnet hands out"},
		{"fc00::1", EgressRangePrivate, "IPv6 unique local"},
	} {
		t.Run("refused_without_"+tc.class.String()+"/"+tc.addr, func(t *testing.T) {
			other := EgressRangeLoopback
			if tc.class == EgressRangeLoopback {
				other = EgressRangePrivate
			}
			dialled := false
			g := classAwareGuard(tc.addr, func(_ string, class EgressRangeClass) bool {
				return class == other
			}, &dialled)
			_, err := g.DialContext(context.Background(), "tcp", "svc.example:80")
			var denied *EgressDeniedError
			if !errors.As(err, &denied) {
				t.Fatalf("%s: got %v, want an EgressDeniedError (%s)", tc.addr, err, tc.why)
			}
			if dialled {
				t.Fatalf("%s: refused AND dialled; the refusal must precede the dial", tc.addr)
			}
			if !strings.Contains(denied.Reason, tc.class.String()) {
				t.Errorf("%s: reason %q does not name the %q field that would admit it; an "+
					"operator who sees only \"refused\" cannot fix it", tc.addr, denied.Reason, tc.class)
			}
			if !strings.Contains(denied.Reason, ": true") {
				t.Errorf("%s: reason %q does not say how to permit it", tc.addr, denied.Reason)
			}
		})
		t.Run("reached_with_"+tc.class.String()+"/"+tc.addr, func(t *testing.T) {
			var dialled bool
			g := classAwareGuard(tc.addr, func(_ string, class EgressRangeClass) bool {
				return class == tc.class
			}, &dialled)
			if _, err := g.DialContext(context.Background(), "tcp", "svc.example:80"); !errors.Is(err, errExemptDialProbe) {
				t.Fatalf("%s: the matching class did not reach the dialer: %v", tc.addr, err)
			}
			if !dialled {
				t.Fatalf("%s: the dial probe never fired, so the known-positive proves nothing", tc.addr)
			}
		})
	}
}

// Every non-exemptible range stays refused even when the class-aware hook says
// yes to every class. This is the property that makes narrowing the exemption
// safe: a declaration can never name its way into the metadata range or any
// other range an operator would never mean.
func TestAClassAwareExemptionCannotReachANonExemptibleRange(t *testing.T) {
	probed := 0
	for _, d := range deniedRanges {
		if d.exemptible {
			continue
		}
		probed++
		// An address inside the prefix, so the table entry is really the one hit.
		addr := firstAddrIn(t, d.prefix)
		t.Run(d.prefix.String(), func(t *testing.T) {
			dialled := false
			g := classAwareGuard(addr, func(string, EgressRangeClass) bool { return true }, &dialled)
			_, err := g.DialContext(context.Background(), "tcp", "svc.example:80")
			var denied *EgressDeniedError
			if !errors.As(err, &denied) {
				t.Fatalf("%s (%s): got %v, want an EgressDeniedError -- the hook must not override "+
					"a non-exemptible range", addr, d.prefix, err)
			}
			if dialled {
				t.Fatalf("%s (%s): dialled; a class-aware exemption overrode the floor", addr, d.prefix)
			}
			if !strings.Contains(denied.Reason, "cannot be exempted") {
				t.Errorf("%s: reason %q does not say the range cannot be exempted even though the "+
					"hook named the host", addr, denied.Reason)
			}
		})
	}
	if probed == 0 {
		t.Fatal("no non-exemptible range was probed; the test measured nothing")
	}
}

// classAwareGuard builds a guard whose only exemption is the class-aware hook,
// resolving every name to addr. Both allowlist layers permit, so what the test
// measures is the floor and the hook, not the allowlists.
func classAwareGuard(addr string, hook func(string, EgressRangeClass) bool, dialled *bool) *EgressGuard {
	return &EgressGuard{
		OperatorAllows:      func(context.Context, string) (bool, error) { return true, nil },
		AllowHost:           func(context.Context, string) (bool, error) { return true, nil },
		PluginHostExemptFor: hook,
		lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(addr)}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			*dialled = true
			return nil, errExemptDialProbe
		},
	}
}

// firstAddrIn returns the NETWORK address of prefix, which is inside it (and is
// the whole prefix for a /128). It is deliberately not the address after it: the
// successor of ::/128 is ::1, which is a DIFFERENT table entry, so the probe
// would be measuring the wrong row.
func firstAddrIn(t *testing.T, p netip.Prefix) string {
	t.Helper()
	if !p.IsValid() {
		t.Fatalf("invalid prefix in deniedRanges: %v", p)
	}
	return p.Masked().Addr().String()
}
