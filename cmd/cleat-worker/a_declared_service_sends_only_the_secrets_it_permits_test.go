package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4515 S3, row 18: the optional per-service secrets: allowlist.
//
// FIXTURE KIND: every test here uses a HAND-BUILT legacy declaration, not a
// services-file entry. Three reasons, all load-bearing: (1) a legacy entry is
// reached through c.egress, so allowLoopbackForTest() works and no loopback:
// true is needed; (2) the secret store is nil, which is resolveSecrets' PASS-
// THROUGH arm -- the body reaches the service as the literal reference -- so
// deleting the allowlist check lets a request genuinely arrive and the
// zero-request assertion goes red. The tenantCtx+nilDBSecretStore arm used in
// one sub-case below would NOT work for the refusal tests: its resolution
// failure is itself a permanent error naming the missing secret and sending
// nothing, so every assertion would stay green with the check deleted.

func allowlistCaller(t *testing.T, base string, secrets []string) *dbServiceCaller {
	t.Helper()
	return &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{
			"svc": {base: base, grants: serviceGrantsOpen, legacy: true, secrets: secrets},
		},
		egress: allowLoopbackForTest(),
	}
}

func replayAllowlistCaller(t *testing.T, base string, secrets []string) *dbServiceCaller {
	t.Helper()
	ops, err := parseIdempotencyKeyOps("svc.op")
	if err != nil {
		t.Fatal(err)
	}
	c := allowlistCaller(t, base, secrets)
	c.idempotencyKeyOps = ops
	return c
}

// TestAReferenceOutsideTheServicesSecretsAllowlistIsRefusedBeforeDialling is
// the design's test for Q18. Mutant: ignore the list -- the request arrives
// and the call succeeds, so both the error and the zero-request assertions go
// red. (Shared run with test 17.)
func TestAReferenceOutsideTheServicesSecretsAllowlistIsRefusedBeforeDialling(t *testing.T) {
	srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
	c := allowlistCaller(t, srv.URL, []string{"token_a"})

	_, err := c.Call(context.Background(), "svc", "op", `{"k":"${secret:token_b}"}`)
	if err == nil {
		t.Fatal("a body referencing an unlisted secret was sent")
	}
	if retryabilityOf(err) {
		t.Errorf("the refusal is RETRYABLE (%v); the same body is refused the same way every time", err)
	}
	for _, w := range []string{"token_b", `"svc"`, "secrets allowlist"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q does not contain %q", err, w)
		}
	}
	if got := srv.count(); got != 0 {
		t.Errorf("the server received %d request(s); a refused reference must send nothing", got)
	}
}

// TestAPermittedReferenceProceedsToResolution is the known-positive for test
// 14, in two arms: resolution is attempted (nil-DB store, fails naming
// token_a, nothing sent), and on the pass-through arm the literal reference
// arrives. "Arrives RESOLVED" is UNMEASURED without a database -- see the PR.
//
// Mutant (shared with test 16): refuse every reference regardless of the list
// -- the pass-through arm's request never arrives, so both arms go red.
func TestAPermittedReferenceProceedsToResolution(t *testing.T) {
	t.Run("resolution is attempted", func(t *testing.T) {
		srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
		c := allowlistCaller(t, srv.URL, []string{"token_a"})
		c.secrets = nilDBSecretStore(t)
		_, err := c.call(tenantCtx(), "svc", "op", `{"k":"${secret:token_a}"}`, "")
		if err == nil {
			t.Fatal("a permitted reference against a store that cannot look it up succeeded")
		}
		if !strings.Contains(err.Error(), "token_a") {
			t.Errorf("error %q does not name the permitted secret, so this is not evidence that resolution was attempted", err)
		}
		if got := srv.count(); got != 0 {
			t.Errorf("the server received %d request(s) despite resolution failing", got)
		}
	})

	t.Run("the literal reference arrives (pass-through)", func(t *testing.T) {
		var gotBody string
		srv := newCountingServer(t, func(w http.ResponseWriter, r *http.Request) {
			b := make([]byte, 256)
			n, _ := r.Body.Read(b)
			gotBody = string(b[:n])
			_, _ = w.Write([]byte(`{"ok":true}`))
		})
		c := allowlistCaller(t, srv.URL, []string{"token_a"})
		if _, err := c.Call(context.Background(), "svc", "op", `{"k":"${secret:token_a}"}`); err != nil {
			t.Fatalf("a permitted reference was refused: %v", err)
		}
		if got := srv.count(); got != 1 {
			t.Fatalf("the server received %d requests, want 1", got)
		}
		if !strings.Contains(gotBody, "${secret:token_a}") {
			t.Errorf("body = %q, want the literal reference (this arm has no secret store)", gotBody)
		}
	})
}

// TestNoSecretsListIsTodaysBehaviour: row 18's "When absent, today's
// behaviour holds." Mutant (shared with test 15): refuse every reference
// regardless of the list -- this no-list body is refused too, so its arrival
// assertion goes red.
func TestNoSecretsListIsTodaysBehaviour(t *testing.T) {
	srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
	c := allowlistCaller(t, srv.URL, nil) // no allowlist
	if _, err := c.Call(context.Background(), "svc", "op", `{"k":"${secret:token_b}"}`); err != nil {
		t.Fatalf("a body with a reference was refused with no allowlist configured: %v", err)
	}
	if got := srv.count(); got != 1 {
		t.Fatalf("the server received %d requests, want 1", got)
	}
}

// TestAnEmptySecretsListPermitsNoSecret is S-h: an explicit empty list is an
// allowlist that names nothing, distinct from absent.
//
// Mutants: the shared "ignore the list" run (red), and its own "treat [] as
// nil" -- this row's reference is permitted and a request arrives.
func TestAnEmptySecretsListPermitsNoSecret(t *testing.T) {
	srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
	c := allowlistCaller(t, srv.URL, []string{}) // present, empty
	_, err := c.Call(context.Background(), "svc", "op", `{"k":"${secret:token_b}"}`)
	if err == nil {
		t.Fatal("an empty secrets list permitted a reference")
	}
	if got := srv.count(); got != 0 {
		t.Errorf("the server received %d request(s); an empty allowlist names nothing", got)
	}

	// Known-positive: the same body with the name listed passes and arrives.
	ok := allowlistCaller(t, srv.URL, []string{"token_b"})
	if _, err := ok.Call(context.Background(), "svc", "op", `{"k":"${secret:token_b}"}`); err != nil {
		t.Fatalf("known-positive: %v", err)
	}
	if got := srv.count(); got != 1 {
		t.Fatalf("known-positive: the server received %d requests, want 1 -- the refusal above is not a broken fixture", got)
	}
}

// TestAReplayAlsoHonoursTheSecretsAllowlist: a replay re-sends the same body,
// so an allowlist that covered only the first dispatch could be walked around.
// Mutant: check only in call -- the replay case sends a request and its
// outcome is no longer CannotSay.
func TestAReplayAlsoHonoursTheSecretsAllowlist(t *testing.T) {
	srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
	c := replayAllowlistCaller(t, srv.URL, []string{"token_a"})
	_, outcome, err := c.ReplayUnderOriginalKey(context.Background(), "svc", "op", `{"k":"${secret:token_b}"}`, "key-1")
	if outcome != engine.IdempotencyReplayCannotSay {
		t.Errorf("outcome = %v, want CannotSay", outcome)
	}
	if err == nil || !strings.Contains(err.Error(), "token_b") {
		t.Errorf("err = %v, want one naming token_b", err)
	}
	if got := srv.count(); got != 0 {
		t.Errorf("the replay sent %d request(s)", got)
	}

	// Known-positive: a permitted reference replays and resolves.
	ok := replayAllowlistCaller(t, srv.URL, []string{"token_b"})
	if _, outcome, err := ok.ReplayUnderOriginalKey(context.Background(), "svc", "op", `{"k":"${secret:token_b}"}`, "key-1"); err != nil || outcome != engine.IdempotencyReplayResolved {
		t.Fatalf("known-positive: outcome=%v err=%v", outcome, err)
	}
	if got := srv.count(); got != 1 {
		t.Fatalf("known-positive: the server received %d requests, want 1", got)
	}
}

// TestEverySecretInABodyIsChecked: a body with two references, one allowed
// and one not, is refused; stopping at the first name would let the rest
// through. Mutant: stop after the first name -- the refusal never happens and
// a request arrives.
func TestEverySecretInABodyIsChecked(t *testing.T) {
	srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
	c := allowlistCaller(t, srv.URL, []string{"token_a"})
	_, err := c.Call(context.Background(), "svc", "op", `{"a":"${secret:token_a}","b":"${secret:token_b}"}`)
	if err == nil {
		t.Fatal("a body whose second reference is unlisted was sent")
	}
	if !strings.Contains(err.Error(), "token_b") {
		t.Errorf("error %q does not name the unlisted second reference", err)
	}
	if got := srv.count(); got != 0 {
		t.Errorf("the server received %d request(s)", got)
	}

	// Known-positive: both names listed, the body arrives.
	ok := allowlistCaller(t, srv.URL, []string{"token_a", "token_b"})
	if _, err := ok.Call(context.Background(), "svc", "op", `{"a":"${secret:token_a}","b":"${secret:token_b}"}`); err != nil {
		t.Fatalf("known-positive: %v", err)
	}
	if got := srv.count(); got != 1 {
		t.Fatalf("known-positive: the server received %d requests, want 1", got)
	}
}
