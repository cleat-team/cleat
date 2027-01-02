package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// TestReplayUnderOriginalKeyResolvesItsSecretReference covers cleat#2911 G1
// (ii): ReplayUnderOriginalKey re-dispatches the ORIGINAL request, which may
// carry a ${secret:name} reference exactly like a first dispatch does --
// before this fix, it skipped resolveSecrets entirely and sent the literal,
// unresolved reference text to the service. nilDBSecretStore makes every
// lookup fail, which is the observable signal that resolution was ATTEMPTED:
// an implementation that did not resolve would pass the reference through
// and send the request, getting a 200 back with no error at all. It is the
// same device TestADurableCallResolvesItsSecretReference and
// TestBothCallEntryPointsResolve use for Call/CallWithIdempotencyKey.
func TestReplayUnderOriginalKeyResolvesItsSecretReference(t *testing.T) {
	var gotRequests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isServiceCall(r) {
			http.NotFound(w, r)
			return
		}
		atomic.AddInt32(&gotRequests, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ops, err := parseIdempotencyKeyOps("stripe.charge")
	if err != nil {
		t.Fatalf("parseIdempotencyKeyOps: %v", err)
	}
	c := &dbServiceCaller{
		secrets:           nilDBSecretStore(t),
		serviceEndpoints:  endpointsFor(map[string]string{"stripe": srv.URL}),
		idempotencyKeyOps: ops,
		egress:            allowLoopbackForTest(),
	}

	const req = `{"headers":{"Authorization":"${secret:stripe_key}"}}`
	resp, outcome, err := c.ReplayUnderOriginalKey(tenantCtx(), "stripe", "charge", req, "key-1")
	sendStrays(t, srv.URL)

	if err == nil {
		t.Fatal("a request carrying ${secret:...} returned no error against a store " +
			"that cannot look anything up; the reference was not resolved, which is " +
			"the defect this test exists to catch")
	}
	if !strings.Contains(err.Error(), "stripe_key") {
		t.Errorf("error does not name the unresolvable secret, so an operator cannot "+
			"tell which reference failed: %v", err)
	}
	if outcome != engine.IdempotencyReplayCannotSay {
		t.Errorf("outcome = %v, want IdempotencyReplayCannotSay on a resolution failure", outcome)
	}
	if resp != "" {
		t.Errorf("response = %q, want empty", resp)
	}
	if n := atomic.LoadInt32(&gotRequests); n != 0 {
		t.Errorf("service received %d request(s), want 0 -- a resolution failure must "+
			"dispatch nothing rather than send the literal, unresolved reference", n)
	}
}

// TestAWorkerWithoutSecretsLeavesReplayRequestsAlone mirrors
// TestAWorkerWithoutSecretsLeavesRequestsAlone for the replay entry point: a
// deployment started with no CLEAT_SECRET_MASTER_KEY has a nil secrets
// store, and ReplayUnderOriginalKey must still dispatch normally.
func TestAWorkerWithoutSecretsLeavesReplayRequestsAlone(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isServiceCall(r) {
			http.NotFound(w, r)
			return
		}
		// ReadAll, not make([]byte, r.ContentLength): a chunked request
		// carries ContentLength -1, which would panic makeslice.
		buf, _ := io.ReadAll(r.Body)
		gotBody = string(buf)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	ops, err := parseIdempotencyKeyOps("stripe.charge")
	if err != nil {
		t.Fatalf("parseIdempotencyKeyOps: %v", err)
	}
	c := &dbServiceCaller{
		serviceEndpoints:  endpointsFor(map[string]string{"stripe": srv.URL}),
		idempotencyKeyOps: ops,
		egress:            allowLoopbackForTest(),
	}

	const req = `{"k":"${secret:x}"}`
	resp, outcome, err := c.ReplayUnderOriginalKey(tenantCtx(), "stripe", "charge", req, "key-1")
	sendStrays(t, srv.URL)
	if err != nil {
		t.Fatalf("nil secret store must be a pass-through: %v", err)
	}
	if outcome != engine.IdempotencyReplayResolved {
		t.Errorf("outcome = %v, want IdempotencyReplayResolved", outcome)
	}
	if resp != `{"ok":true}` {
		t.Errorf("response = %q, want the service's body", resp)
	}
	if gotBody != req {
		t.Errorf("request body = %q, want %q unchanged (no secret store to resolve against)", gotBody, req)
	}
}

// isServiceCall reports whether r is a request the worker's service caller
// could have sent: production routes every service call to
// <base>/call/<service>/<operation> (service_endpoints.go). A test handler
// that records or asserts over its own requests checks this FIRST and
// answers anything else 404 without touching recorded state, so a stray
// client that connects to the test's ephemeral port (cleat#3711, cleat#3739)
// can neither fail the test nor change a count. It matches the /call/ prefix
// and not the one path the test expects, so a call to the WRONG operation is
// still recorded and the test's path assertion can still catch it.
func isServiceCall(r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/call/")
	return ok && rest != ""
}

// sendStrays plays the part of a foreign local client that found a test
// server's ephemeral port (cleat#3711, cleat#3739): a plain GET of the root,
// which is the shape the audit measured, and a POST whose body has no known
// length, so it goes chunked and the server sees ContentLength == -1. Call it
// AFTER the code under test returns and BEFORE the first assertion: a handler
// that overwrites a variable on every arrival can only be caught by a stray
// that arrives after the real request. Each call waits for its response, so
// the stray has been handled before any assertion reads. It never fails the
// test, so a red always comes from the test's own assertion; a handler that
// panics on the chunked request yields a transport error here, which is
// only logged.
func sendStrays(t *testing.T, base string) {
	t.Helper()
	get, err := http.Get(base + "/")
	if err != nil {
		t.Logf("stray GET: %v", err)
	} else {
		_, _ = io.Copy(io.Discard, get.Body)
		_ = get.Body.Close()
	}
	post, err := http.Post(base+"/", "text/plain", io.NopCloser(strings.NewReader("stray")))
	if err != nil {
		t.Logf("stray chunked POST: %v", err)
	} else {
		_, _ = io.Copy(io.Discard, post.Body)
		_ = post.Body.Close()
	}
}
