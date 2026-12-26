package engine

import (
	"fmt"
	"strings"
	"testing"
)

// cleat#1381, the table half (no cgo): shape and the lookup rule. The component half is the_wasi_preview2_policy_cgo_test.go.

func TestWasiP2PolicyTableShape(t *testing.T) {
	if len(wasiPreview2Policy) == 0 {
		t.Fatal("the preview 2 table is empty")
	}
	for k, e := range wasiPreview2Policy {
		if !strings.HasPrefix(k, "wasi:") || strings.Count(k, "/") != 1 || strings.Contains(k, "@") {
			t.Errorf("key %q must be wasi:<package>/<interface> with no version", k)
		}
		if strings.HasPrefix(k, "wasi:http/") {
			t.Errorf("%s is in the table: wasi:http is never linked, so it is refused by being UNLISTED, not allowed by a row", k)
		}
		if strings.TrimSpace(e.reason) == "" {
			t.Errorf("%s has no reason: the reason is what says whether an entry is about the interface or about cleat's configuration", k)
		}
		if e.bucket.String() == "unknown" {
			t.Errorf("%s has a bucket with no name", k)
		}
	}
	// Fatal and trappable are one fact stated twice, and the two must agree in both directions.
	for k, fns := range wasiP2TrapFuncs {
		if e, ok := wasiPreview2Policy[k]; !ok || e.bucket != wasiP2Fatal {
			t.Errorf("wasiP2TrapFuncs names %s, which is not a fatal table entry", k)
		}
		if len(fns) == 0 {
			t.Errorf("wasiP2TrapFuncs lists no function for %s", k)
		}
	}
	for k, e := range wasiPreview2Policy {
		if _, ok := wasiP2TrapFuncs[k]; e.bucket == wasiP2Fatal && !ok {
			t.Errorf("%s is fatal but wasiP2TrapFuncs lists nothing to trap: it would be refused by nothing", k)
		}
	}
	// A gated interface is refused only because a fatal root hands out its handles. With no root in its package there is no gate.
	for k, e := range wasiPreview2Policy {
		if e.bucket != wasiP2Gated {
			continue
		}
		pkg := k[:strings.Index(k, "/")]
		root := false
		for fk, fe := range wasiPreview2Policy {
			_, emptied := wasiP2EmptyResults[fk]
			root = root || ((fe.bucket == wasiP2Fatal || emptied) && strings.HasPrefix(fk, pkg+"/"))
		}
		if !root {
			t.Errorf("%s is gated but %s has no fatal root: nothing keeps a guest from reaching it", k, pkg)
		}
	}
}

// v builds a name at run time: this test binary is the one the offered-set guard reads, and a `wasi:x/y@0.x.y` literal in its source would join the
// set that guard derives.
func wasiVer(iface, ver string) string { return iface + "@" + ver }

func TestWasiP2LookupAcceptsOnlyGeneration02(t *testing.T) {
	for _, c := range []struct {
		name  string
		fatal bool
	}{
		{wasiVer("wasi:clocks/monotonic-clock", "0.2.0"), false},
		{wasiVer("wasi:clocks/monotonic-clock", "0.2.6"), false},
		{wasiVer("wasi:clocks/monotonic-clock", "0.2.12"), false},
		{wasiVer("wasi:clocks/monotonic-clock", "0.3.0"), true},
		{wasiVer("wasi:clocks/monotonic-clock", "0.1.0"), true},
		{wasiVer("wasi:clocks/monotonic-clock", "0.2"), true},
		{wasiVer("wasi:clocks/monotonic-clock", "0.2.0-rc"), true},
		{wasiVer("wasi:clocks/monotonic-clock", "1.2.0"), true},
		{"wasi:clocks/monotonic-clock", true},
		{wasiVer("wasi:clocks/monotonic-clock", ""), true},
		{wasiVer("wasi:foo/bar", "0.2.0"), true},
		{wasiVer("wasi:http/types", "0.2.0"), true},
		{wasiVer("wasi:sockets/tcp-create-socket", "0.2.9"), false}, // fatal-on-call, not refused at import
	} {
		if got := wasiP2IsFatal(c.name); got != c.fatal {
			t.Errorf("wasiP2IsFatal(%q) = %v, want %v", c.name, got, c.fatal)
		}
	}
}

func TestWasiP2RefusalNamesEveryRefusedImportAndOnlyWasi(t *testing.T) {
	if err := wasiP2Refusal([]string{wasiVer("wasi:clocks/wall-clock", "0.2.6"), "cleat:host-calls/durable-call", "some:other/thing@9.9.9"}); err != nil {
		t.Fatalf("listed wasi imports plus non-wasi namespaces must pass, got %v", err)
	}
	err := wasiP2Refusal([]string{wasiVer("wasi:http/types", "0.2.6"), wasiVer("wasi:foo/bar", "0.2.0"), wasiVer("wasi:clocks/wall-clock", "0.2.6")})
	if err == nil {
		t.Fatal("unlisted imports were not refused")
	}
	for _, want := range []string{wasiVer("wasi:http/types", "0.2.6"), wasiVer("wasi:foo/bar", "0.2.0")} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %s: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "wall-clock") {
		t.Errorf("the refusal names a listed interface: %v", err)
	}
	if got := fmt.Sprint(wasiP2RefusalMessage("wasi:sockets/tcp-create-socket", "create-tcp-socket")); !strings.Contains(got, "create-tcp-socket") {
		t.Errorf("the trap text does not name the function: %q", got)
	}
}
