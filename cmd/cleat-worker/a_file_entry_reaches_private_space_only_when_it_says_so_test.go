package main

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4515 S2b. A services-file entry reaches loopback and RFC1918-and-like
// space only when it says `loopback: true` / `private: true`; both default
// false. The --service-endpoints flag keeps the class-blind exemption, which is
// the compatibility exception pinned at the bottom.
//
// HOSTILE-INPUT DISCIPLINE: every refusal below asserts ZERO requests arrived at
// a counting server, and every refusal has a known-positive beside it so the
// zero is the guard's doing and not a broken fixture. The "public-looking name
// resolving to a refused range" half is a separate ENGINE test (see
// engine/a_declared_service_narrows_the_exemption_by_range_class_test.go): the
// worker package cannot inject a resolver into engine.EgressGuard, and an
// httptest server binds loopback only. The two halves are stated separately
// rather than claimed as one end-to-end test. The PRIVATE class is not left to
// that split: TestAFileEntryOnAPrivateAddressIsRefusedUnlessItSaysPrivate drives
// an IP-literal private address through the production closure end to end, so
// both classes have a composed case as well as the engine's table coverage.

func fileEntryCaller(t *testing.T, d serviceDecl) (*dbServiceCaller, *countingServer) {
	t.Helper()
	srv := newCountingServer(t, okHandler)
	d.base = srv.URL
	if d.grants == "" {
		d.grants = serviceGrantsOpen
	}
	return &dbServiceCaller{serviceEndpoints: map[string]serviceDecl{"rent": d}}, srv
}

func TestAFileEntryOnLoopbackIsRefusedUnlessItSaysLoopback(t *testing.T) {
	t.Run("loopback false, zero requests, names the field", func(t *testing.T) {
		c, srv := fileEntryCaller(t, serviceDecl{})
		_, err := c.Call(context.Background(), "rent", "op", `{}`)
		if err == nil {
			t.Fatal("a file entry with loopback: false reached a loopback service")
		}
		if srv.count() != 0 {
			t.Fatalf("%d request(s) arrived at the counting server; the refusal must precede the dial", srv.count())
		}
		if !strings.Contains(err.Error(), "loopback") || !strings.Contains(err.Error(), ": true") {
			t.Errorf("refusal %q does not name the loopback field that would admit the host", err)
		}
		// The service path wraps every client.Do error as transient, so a
		// dial-time refusal is retryable. That is pre-existing (the metadata
		// refusal has it today) and deliberately not changed here -- the
		// assertion pins it as a fact rather than leaving it silent.
		if !retryabilityOf(err) {
			t.Errorf("the service-path dial refusal was expected to stay transient (its "+
				"pre-existing classification); err = %v", err)
		}
	})
	t.Run("refused even with private true -- the classes are separate", func(t *testing.T) {
		c, srv := fileEntryCaller(t, serviceDecl{private: true})
		_, err := c.Call(context.Background(), "rent", "op", `{}`)
		if err == nil {
			t.Fatal("private: true admitted a LOOPBACK destination")
		}
		if srv.count() != 0 {
			t.Fatalf("%d request(s) arrived; a loopback destination must be refused "+
				"whatever the private field says", srv.count())
		}
		if !strings.Contains(err.Error(), "loopback") {
			t.Errorf("refusal %q does not name loopback", err)
		}
	})
	t.Run("known-positive: loopback true arrives", func(t *testing.T) {
		c, srv := fileEntryCaller(t, serviceDecl{loopback: true})
		if _, err := c.Call(context.Background(), "rent", "op", `{}`); err != nil {
			t.Fatalf("a file entry with loopback: true was refused: %v", err)
		}
		if srv.count() != 1 {
			t.Fatalf("count %d, want 1 -- the known-positive did not arrive, so the refusals "+
				"above prove nothing", srv.count())
		}
	})
}

// TestAllThreeCallersNarrowTheFileEntryExemption wires the guard at the three
// call sites. Without one refusal row per caller, a partially reverted call site
// is invisible: the path-template tests drive all three callers but only through
// cases a class-blind guard would permit, and the plugins AST guard accepts both
// spellings.
func TestAllThreeCallersNarrowTheFileEntryExemption(t *testing.T) {
	ctx := context.Background()

	t.Run("Call", func(t *testing.T) {
		c, srv := fileEntryCaller(t, serviceDecl{})
		if _, err := c.Call(ctx, "rent", "op", `{}`); err == nil {
			t.Fatal("Call reached a loopback service for a file entry with loopback: false")
		}
		if srv.count() != 0 {
			t.Fatalf("Call: %d request(s) arrived, want 0", srv.count())
		}
	})

	t.Run("ResolveCall", func(t *testing.T) {
		srv := newCountingServer(t, okHandler)
		c := &dbServiceCaller{
			serviceEndpoints: map[string]serviceDecl{
				"rent": {base: srv.URL, grants: serviceGrantsOpen, operations: []string{"LookupOp"}},
			},
			ambiguityLookup: map[string]ambiguityLookupEntry{
				"rent.op": {Service: "rent", Operation: "op", LookupOperation: "LookupOp"},
			},
		}
		_, outcome, err := c.ResolveCall(ctx, "rent", "op", "k")
		if outcome != engine.AmbiguityCannotSay || err == nil {
			t.Fatalf("ResolveCall: outcome %v, err %v; want AmbiguityCannotSay with a dial error", outcome, err)
		}
		if srv.count() != 0 {
			t.Fatalf("ResolveCall: %d request(s) arrived, want 0", srv.count())
		}
		if !strings.Contains(err.Error(), "loopback") {
			t.Errorf("ResolveCall: refusal %q does not name loopback", err)
		}
	})

	t.Run("ReplayUnderOriginalKey", func(t *testing.T) {
		srv := newCountingServer(t, okHandler)
		c := &dbServiceCaller{
			serviceEndpoints: map[string]serviceDecl{
				"rent": {base: srv.URL, grants: serviceGrantsOpen, operations: []string{"op"}},
			},
			idempotencyKeyOps: map[string]bool{"rent.op": true},
		}
		_, outcome, err := c.ReplayUnderOriginalKey(ctx, "rent", "op", `{}`, "k")
		if outcome != engine.IdempotencyReplayCannotSay || err == nil {
			t.Fatalf("replay: outcome %v, err %v; want IdempotencyReplayCannotSay with a dial error", outcome, err)
		}
		if srv.count() != 0 {
			t.Fatalf("replay: %d request(s) arrived, want 0", srv.count())
		}
		if !strings.Contains(err.Error(), "loopback") {
			t.Errorf("replay: refusal %q does not name loopback", err)
		}
	})
}

// TestAFileEntryOnAPrivateAddressIsRefusedUnlessItSaysPrivate is the
// private-class row of the hostile list, composed END TO END through the
// production closure inside checkAddr. The engine table test drives the hook
// synthetically and the dial tests above bind only loopback and metadata, so
// without this the private class was covered at neither layer except by direct
// construction pins -- and the composition is exactly what a later edit to
// either half could break.
//
// An IP-LITERAL base is what makes this need no resolver: DialContext checks an
// address literal before the lookup, so the probe on the exported Dial seam is
// reached only when the floor permitted the address.
func TestAFileEntryOnAPrivateAddressIsRefusedUnlessItSaysPrivate(t *testing.T) {
	const addr = "10.0.0.5:80"

	// probe replaces the Dial seam so the test can tell "the floor refused" from
	// "the request went out". There is no server at the address; the injected
	// error is what proves the dial was actually reached.
	probe := func(calls *int) func(context.Context, string, string) (net.Conn, error) {
		return func(context.Context, string, string) (net.Conn, error) {
			*calls++
			return nil, errors.New("dial probe fired")
		}
	}

	t.Run("private false: refused, names private, zero dials", func(t *testing.T) {
		c := &dbServiceCaller{}
		g := c.declaredServiceEgressGuard(context.Background(), serviceDecl{base: "http://10.0.0.5:80"})
		var calls int
		g.Dial = probe(&calls)
		_, err := g.DialContext(context.Background(), "tcp", addr)
		if err == nil {
			t.Fatal("a file entry with private: false reached 10.0.0.5")
		}
		var denied *engine.EgressDeniedError
		if !errors.As(err, &denied) {
			t.Fatalf("err = %v, want an *engine.EgressDeniedError from the floor", err)
		}
		if !strings.Contains(err.Error(), "private") {
			t.Errorf("refusal %q does not name the private field that would admit the host", err)
		}
		if calls != 0 {
			t.Fatalf("the dial probe fired %d time(s); the refusal must precede the dial", calls)
		}
	})

	t.Run("known-positive: private true reaches the dial", func(t *testing.T) {
		c := &dbServiceCaller{}
		g := c.declaredServiceEgressGuard(context.Background(), serviceDecl{base: "http://10.0.0.5:80", private: true})
		var calls int
		g.Dial = probe(&calls)
		if _, err := g.DialContext(context.Background(), "tcp", addr); err == nil || !strings.Contains(err.Error(), "dial probe fired") {
			t.Fatalf("err = %v, want the dial probe's own error -- private: true did not reach the dial", err)
		}
		if calls != 1 {
			t.Fatalf("the dial probe fired %d time(s), want 1", calls)
		}
	})
}

// The metadata address is refused whatever the declaration says: it is in a
// range no exemption reaches, so `private: true` and `loopback: true` together
// cannot admit it. No counting server can bind there, so this row asserts the
// refusal and its reason only.
func TestAFileEntryCannotReachMetadataWhateverItSays(t *testing.T) {
	c := &dbServiceCaller{serviceEndpoints: map[string]serviceDecl{
		"meta": {base: "http://169.254.169.254", grants: serviceGrantsOpen, private: true, loopback: true},
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := c.Call(ctx, "meta", "op", `{}`)
	if err == nil {
		t.Fatal("a file entry with both fields true reached the metadata address")
	}
	if !strings.Contains(err.Error(), "metadata") {
		t.Errorf("refusal %q does not say what the address is", err)
	}
}

// The compatibility exception, pinned: a --service-endpoints entry is still
// exempt by name for every exemptible range, because it has no per-class fields
// and this task does not change the flag's behaviour (design rows 17 and 24).
func TestALegacyFlagEntryIsStillExemptByName(t *testing.T) {
	srv := newCountingServer(t, okHandler)
	c := &dbServiceCaller{serviceEndpoints: endpointsFor(map[string]string{"rent": srv.URL})}
	if _, err := c.Call(context.Background(), "rent", "op", `{}`); err != nil {
		t.Fatalf("a legacy flag entry on loopback was refused: %v", err)
	}
	if srv.count() != 1 {
		t.Fatalf("the legacy flag entry did not arrive (count %d)", srv.count())
	}
}

// Construction pins: what each guard's hooks are, without a dial.
func TestTheGuardConstructionPinsTheClassAwareExemption(t *testing.T) {
	ctx := context.Background()
	c := &dbServiceCaller{}

	file := c.declaredServiceEgressGuard(ctx, serviceDecl{base: "http://127.0.0.1:9", loopback: true})
	if file.PluginHostExempt != nil {
		t.Error("the file-entry guard also carries the CLASS-BLIND exemption; it must consult " +
			"only the class-aware hook, or private: false would be ignored")
	}
	if file.PluginHostExemptFor == nil {
		t.Fatal("the file-entry guard carries no class-aware hook")
	}
	if !file.PluginHostExemptFor("127.0.0.1", engine.EgressRangeLoopback) {
		t.Error("loopback: true did not permit the loopback class")
	}
	if file.PluginHostExemptFor("10.0.0.5", engine.EgressRangePrivate) {
		t.Error("loopback: true permitted the PRIVATE class")
	}
	if file.PluginHostExemptFor("10.9.9.9", engine.EgressRangeLoopback) {
		t.Error("a host other than the declared one was exempted")
	}

	privateOnly := c.declaredServiceEgressGuard(ctx, serviceDecl{base: "http://127.0.0.1:9", private: true})
	if privateOnly.PluginHostExemptFor("127.0.0.1", engine.EgressRangeLoopback) {
		t.Error("private: true permitted a LOOPBACK address; the classes are separate")
	}
	if !privateOnly.PluginHostExemptFor("127.0.0.1", engine.EgressRangePrivate) {
		t.Error("private: true did not permit the private class")
	}

	legacy := c.declaredServiceEgressGuard(ctx, serviceDecl{base: "http://127.0.0.1:9", legacy: true})
	if legacy.PluginHostExempt == nil {
		t.Error("a legacy entry lost its class-blind exemption; the flag's behaviour must not change")
	}
	if legacy.PluginHostExemptFor != nil {
		t.Error("a legacy entry gained the class-aware hook; it keeps the class-blind behaviour")
	}

	w := &Worker{}
	reaper := w.serviceEgressGuard(ctx, "http://127.0.0.1:9")
	if reaper.PluginHostExemptFor != nil {
		t.Error("the reaper's guard gained the class-aware hook; it keeps the class-blind behaviour")
	}
}
