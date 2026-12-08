package main

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4515 S2b: ca_file, timeout and max_response_bytes, rows 15, 12 and 11 of
// the design's question table. Every fixture is a FILE entry at a loopback
// server and carries loopback: true -- a file entry is exempt for the loopback
// class only when it says so, and without it these tests would be refused by the
// guard rather than exercise the field they name.

// pemForServer writes one PEM certificate for srv into a temp file and returns
// the path. httptest's own certificate is the cheapest real one in reach.
func pemForServer(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ca.pem")
	var buf bytes.Buffer
	if err := pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func loadedCaller(t *testing.T, file string) *dbServiceCaller {
	t.Helper()
	decls, err := loadServicesFile(writeServicesFile(t, file))
	if err != nil {
		t.Fatalf("the fixture file did not load: %v", err)
	}
	return &dbServiceCaller{serviceEndpoints: decls}
}

func TestADeclaredServiceReachesAPrivateCAWithCAFile(t *testing.T) {
	reached := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	caPath := pemForServer(t, srv)

	t.Run("known-positive: with the CA it is reached", func(t *testing.T) {
		c := loadedCaller(t, fmt.Sprintf(
			`{"services":{"tls":{"url":%q,"grants":"open","loopback":true,"ca_file":%q}}}`, srv.URL, caPath))
		resp, err := c.Call(context.Background(), "tls", "op", `{}`)
		if err != nil {
			t.Fatalf("a service with the right ca_file was refused: %v", err)
		}
		if resp != `{"ok":true}` || !reached {
			t.Fatalf("resp %q, reached %v", resp, reached)
		}
	})

	t.Run("without the CA the handshake fails at the certificate", func(t *testing.T) {
		reached = false
		// Same entry, same loopback: true -- the refusal under test is the
		// FIELD's absence, not the guard's.
		c := loadedCaller(t, fmt.Sprintf(
			`{"services":{"tls":{"url":%q,"grants":"open","loopback":true}}}`, srv.URL))
		_, err := c.Call(context.Background(), "tls", "op", `{}`)
		if err == nil {
			t.Fatal("a service with no ca_file trusted httptest's private CA")
		}
		if !strings.Contains(err.Error(), "certificate") && !strings.Contains(err.Error(), "x509") {
			t.Errorf("refused with %q, want an x509/certificate error -- a guard refusal or a "+
				"connection error would mean this is not the field's doing", err)
		}
		if reached {
			t.Error("the handler ran despite the handshake failing")
		}
	})
}

func TestADeclaredServiceTimesOutAtItsOwnDeadline(t *testing.T) {
	srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		// STRICTLY between the declaration's 100ms and the caller's 2s: under the
		// fix the client deadline fires first; under a mutant that ignores the
		// field the 2s client receives this answer and the deadline assertion
		// goes red. A sleep above 2s would time out under both, indistinguishably.
		time.Sleep(250 * time.Millisecond)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	c := loadedCaller(t, fmt.Sprintf(
		`{"services":{"slow":{"url":%q,"grants":"open","loopback":true,"timeout":"100ms"}}}`, srv.URL))
	// An explicit global above the declaration's value, so "smaller of the two"
	// is what is being measured.
	c.serviceCallTimeout = 2 * time.Second

	_, err := c.Call(context.Background(), "slow", "op", `{}`)
	if err == nil {
		t.Fatal("a 250ms server answered a call the declaration capped at 100ms")
	}
	// ASSERT THE CLIENT'S DEADLINE, not mere transience: every client.Do error
	// on this path is wrapped in engine.NewTransientError, so a transient-only
	// assertion would be satisfied by a guard refusal or a connection error
	// wearing the same code.
	if !errors.Is(err, context.DeadlineExceeded) && !strings.Contains(err.Error(), "Client.Timeout exceeded") {
		t.Fatalf("refused with %q, want the client's own deadline (context.DeadlineExceeded or "+
			"\"Client.Timeout exceeded\")", err)
	}
}

func TestADeclaredServiceUsesItsOwnMaxResponseBytes(t *testing.T) {
	const limit = 4096
	big := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), limit+1))
	})
	exact := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), limit))
	})

	t.Run("call: over the per-service limit is permanent", func(t *testing.T) {
		c := loadedCaller(t, fmt.Sprintf(
			`{"services":{"big":{"url":%q,"grants":"open","loopback":true,"max_response_bytes":%d}}}`, big.URL, limit))
		_, err := c.Call(context.Background(), "big", "op", `{}`)
		if err == nil {
			t.Fatal("a body one byte over the per-service limit was accepted")
		}
		var ce *engine.CleatError
		if !errors.As(err, &ce) || ce.Code != engine.ErrPermanent {
			t.Errorf("an oversize success body is not permanent: %v", err)
		}
		if !strings.Contains(err.Error(), fmt.Sprintf("%d-byte cap", limit)) {
			t.Errorf("refusal %q does not name the per-service limit %d", err, limit)
		}
	})
	t.Run("call: exactly the limit succeeds (known-positive)", func(t *testing.T) {
		c := loadedCaller(t, fmt.Sprintf(
			`{"services":{"exact":{"url":%q,"grants":"open","loopback":true,"max_response_bytes":%d}}}`, exact.URL, limit))
		resp, err := c.Call(context.Background(), "exact", "op", `{}`)
		if err != nil {
			t.Fatalf("a body exactly at the limit was refused: %v", err)
		}
		if len(resp) != limit {
			t.Fatalf("resp length %d, want %d", len(resp), limit)
		}
	})
	t.Run("replay: over the per-service limit is cannot-say", func(t *testing.T) {
		c := loadedCaller(t, fmt.Sprintf(
			`{"services":{"big":{"url":%q,"grants":"open","loopback":true,"operations":["op"],"max_response_bytes":%d}}}`, big.URL, limit))
		c.idempotencyKeyOps = map[string]bool{"big.op": true}
		_, outcome, err := c.ReplayUnderOriginalKey(context.Background(), "big", "op", `{}`, "k")
		if outcome != engine.IdempotencyReplayCannotSay || err == nil {
			t.Fatalf("outcome %v, err %v; want CannotSay with the oversize error", outcome, err)
		}
		if !strings.Contains(err.Error(), fmt.Sprintf("%d-byte cap", limit)) {
			t.Errorf("replay refusal %q does not name the per-service limit %d", err, limit)
		}
	})
}

func TestADeclaredTimeoutAboveTheWorkerCapIsRefusedAtBoot(t *testing.T) {
	const cap = time.Second
	decls := map[string]serviceDecl{"slow": {base: "https://h", grants: serviceGrantsOpen, timeout: 2 * time.Second}}
	err := validateServiceDeclLimits(decls, cap)
	if err == nil {
		t.Fatal("a timeout above the worker's cap was accepted")
	}
	if !strings.Contains(err.Error(), "slow") || !strings.Contains(err.Error(), cap.String()) {
		t.Errorf("refusal %q does not name the entry and the cap", err)
	}
	// Known-positive: at or below the cap is accepted.
	if err := validateServiceDeclLimits(map[string]serviceDecl{
		"ok": {base: "https://h", grants: serviceGrantsOpen, timeout: cap},
	}, cap); err != nil {
		t.Errorf("a timeout equal to the cap was refused: %v", err)
	}
}

// The placement assertion: main() must CALL the cap check. main reaches its boot
// region only after connecting to a database, so the call's presence is read
// from main.go's syntax tree with the scan the stock-flags test uses (a call
// that is one of main's own top-level statements, not inside an if).
func TestMainChecksTheDeclaredTimeoutCap(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !callsOnTheLeg(t, string(src), "validateServiceDeclLimits")["validateServiceDeclLimits"] {
		t.Error("main() does not call validateServiceDeclLimits from one of its own top-level statements")
	}
}
