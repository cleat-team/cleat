package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4515 S3, rows 16 and 17. Every fixture here is a FILE entry that
// carries loopback: true -- a file entry reaches 127.0.0.1 only when it says
// so (declaredServiceEgressGuard ignores c.egress), and without it the dial is
// refused by the floor, which would look like a header bug rather than a
// fixture mistake.

const s3TestCredentialEnv = "CLEAT_TEST_S3_OPERATOR_CREDENTIAL"

// headerRecordingServer records the header block of every request it answers.
type headerRecordingServer struct {
	*httptest.Server
	mu      sync.Mutex
	headers []http.Header
	bodies  []string
	status  int
}

func newHeaderRecordingServer(t *testing.T, status int) *headerRecordingServer {
	t.Helper()
	s := &headerRecordingServer{status: status}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.headers = append(s.headers, r.Header.Clone())
		s.bodies = append(s.bodies, string(body))
		s.mu.Unlock()
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(s.Server.Close)
	return s
}

func (s *headerRecordingServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.headers)
}

func (s *headerRecordingServer) last() http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.headers) == 0 {
		return nil
	}
	return s.headers[len(s.headers)-1]
}

// credentialCaller loads a file entry with an operator credential read from
// s3TestCredentialEnv. extra is appended inside the entry object (leading
// comma included) for the fields a test adds.
func credentialCaller(t *testing.T, baseURL, extra string) *dbServiceCaller {
	t.Helper()
	t.Setenv(s3TestCredentialEnv, "operator-secret-value")
	file := fmt.Sprintf(
		`{"services":{"svc":{"url":%q,"grants":"open","loopback":true,"credential_header":"X-Api-Key","credential_env":%q%s}}}`,
		baseURL, s3TestCredentialEnv, extra)
	return loadedCaller(t, file)
}

// TestADeclaredServiceSendsTheOperatorCredentialAndTheCallerIdentity is the
// design's test (i): all three callers carry the credential and the three
// identity headers, each exactly once.
//
// Mutants (see the PR): set the tenant header from anything other than the
// caller (red), call the helper only in forwardToService (the ResolveCall and
// replay subtests go red), and Set->Add (the exactly-one assertion goes red).
func TestADeclaredServiceSendsTheOperatorCredentialAndTheCallerIdentity(t *testing.T) {
	srv := newHeaderRecordingServer(t, http.StatusOK)
	c := credentialCaller(t, srv.URL, "")
	c.tenantID = "tenant-1"
	c.runID = "run-1"
	c.workflowName = "checkout"
	lookups, err := parseAmbiguityLookup("svc.op=svc.lookup")
	if err != nil {
		t.Fatal(err)
	}
	c.ambiguityLookup = lookups
	ops, err := parseIdempotencyKeyOps("svc.op")
	if err != nil {
		t.Fatal(err)
	}
	c.idempotencyKeyOps = ops

	check := func(t *testing.T, what string) {
		t.Helper()
		h := srv.last()
		if h == nil {
			t.Fatalf("%s: no request arrived", what)
		}
		for name, want := range map[string]string{
			"X-Cleat-Tenant":   "tenant-1",
			"X-Cleat-Run-Id":   "run-1",
			"X-Cleat-Workflow": "checkout",
			"X-Api-Key":        "operator-secret-value",
		} {
			got := h.Values(name)
			if len(got) != 1 || got[0] != want {
				t.Errorf("%s: %s = %q, want exactly one %q", what, name, got, want)
			}
		}
	}

	t.Run("call", func(t *testing.T) {
		if _, err := c.Call(context.Background(), "svc", "op", `{}`); err != nil {
			t.Fatalf("call: %v", err)
		}
		check(t, "call")
	})
	t.Run("lookup", func(t *testing.T) {
		if _, outcome, err := c.ResolveCall(context.Background(), "svc", "op", "key-1"); err != nil || outcome != engine.AmbiguityResolved {
			t.Fatalf("ResolveCall: outcome=%v err=%v", outcome, err)
		}
		check(t, "ResolveCall")
	})
	t.Run("replay", func(t *testing.T) {
		if _, outcome, err := c.ReplayUnderOriginalKey(context.Background(), "svc", "op", `{}`, "key-1"); err != nil || outcome != engine.IdempotencyReplayResolved {
			t.Fatalf("ReplayUnderOriginalKey: outcome=%v err=%v", outcome, err)
		}
		check(t, "ReplayUnderOriginalKey")
	})
}

// TestTheIdentityHeadersOverwriteAForgedValue drives applyServiceHeaders
// directly: the worker builds each request itself, so a pre-carried value is
// only observable here.
//
// Mutant for the empty branch: implement it as `if v != "" { Set }` with no
// Del -- the forged value survives -- red. Mutant for the non-empty branch:
// Set->Add (shared run with test 1's).
func TestTheIdentityHeadersOverwriteAForgedValue(t *testing.T) {
	forged := func(t *testing.T) *http.Request {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, "http://example.com/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Cleat-Tenant", "forged")
		req.Header.Set("X-Cleat-Run-Id", "forged")
		req.Header.Set("X-Cleat-Workflow", "forged")
		return req
	}
	d := serviceDecl{credentialHeader: "X-Api-Key", credential: "operator-secret-value"}

	t.Run("non-empty: replaced, exactly once", func(t *testing.T) {
		req := forged(t)
		c := &dbServiceCaller{tenantID: "tenant-1", runID: "run-1", workflowName: "checkout"}
		if err := c.applyServiceHeaders(req, d); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{
			"X-Cleat-Tenant": "tenant-1", "X-Cleat-Run-Id": "run-1", "X-Cleat-Workflow": "checkout",
		} {
			if got := req.Header.Values(name); len(got) != 1 || got[0] != want {
				t.Errorf("%s = %q, want exactly one %q (a forged value must be REPLACED, not added to)", name, got, want)
			}
		}
	})

	t.Run("empty: the header is DELETED, not skipped", func(t *testing.T) {
		req := forged(t)
		c := &dbServiceCaller{} // no identity at all (S-d)
		if err := c.applyServiceHeaders(req, d); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"X-Cleat-Tenant", "X-Cleat-Run-Id", "X-Cleat-Workflow"} {
			if got := req.Header.Values(name); len(got) != 0 {
				t.Errorf("%s = %q; an empty identity value must DELETE the header, or a value the request already carried survives on the wire", name, got)
			}
			if _, ok := req.Header[name]; ok {
				t.Errorf("%s is present with no values; want it absent", name)
			}
		}
		if got := req.Header.Get("X-Api-Key"); got != "operator-secret-value" {
			t.Errorf("the credential was dropped with the identity headers: %q", got)
		}
	})
}

// TestATenantlessCallOmitsTheIdentityHeaders is S-d end to end: with no run
// identity, no X-Cleat-* header reaches the wire, and the credential still
// does. Known-positive: the same caller with the fields set sends them.
func TestATenantlessCallOmitsTheIdentityHeaders(t *testing.T) {
	srv := newHeaderRecordingServer(t, http.StatusOK)
	c := credentialCaller(t, srv.URL, "")

	if _, err := c.Call(context.Background(), "svc", "op", `{}`); err != nil {
		t.Fatalf("tenantless call: %v", err)
	}
	h := srv.last()
	for _, name := range []string{"X-Cleat-Tenant", "X-Cleat-Run-Id", "X-Cleat-Workflow"} {
		if got := h.Values(name); len(got) != 0 {
			t.Errorf("a tenantless call sent %s = %q; want it absent", name, got)
		}
	}
	if got := h.Get("X-Api-Key"); got != "operator-secret-value" {
		t.Errorf("the operator credential is %q, want it present on a tenantless call too", got)
	}

	// Known-positive: the same fixture with identity set does send them.
	c.tenantID, c.runID, c.workflowName = "tenant-1", "run-1", "checkout"
	if _, err := c.Call(context.Background(), "svc", "op", `{}`); err != nil {
		t.Fatalf("identified call: %v", err)
	}
	h = srv.last()
	if got := h.Get("X-Cleat-Tenant"); got != "tenant-1" {
		t.Errorf("known-positive: X-Cleat-Tenant = %q, want tenant-1 -- the omission above is not a broken fixture", got)
	}
}

// TestAHeaderValueWithAControlByteIsRefusedBeforeDialling is S-b/S-d: a value
// that would fail inside client.Do is refused PERMANENTLY, before any request.
//
// Mutant: drop the value check in applyServiceHeaders -- the request then
// fails inside Do, forwardToService wraps that TRANSIENT, and the
// retryability assertion goes red.
func TestAHeaderValueWithAControlByteIsRefusedBeforeDialling(t *testing.T) {
	srv := newHeaderRecordingServer(t, http.StatusOK)
	c := credentialCaller(t, srv.URL, "")
	c.tenantID = "tenant-1"
	c.runID = "run\n1" // the control byte
	c.workflowName = "checkout"

	_, err := c.Call(context.Background(), "svc", "op", `{}`)
	if err == nil {
		t.Fatal("a tenant id holding a newline was sent")
	}
	if retryabilityOf(err) {
		t.Errorf("the refusal is RETRYABLE (%v); a value that fails inside client.Do is retried forever, which is the loop this check exists to prevent", err)
	}
	if got := srv.count(); got != 0 {
		t.Errorf("the server received %d request(s); a refused header value must send nothing", got)
	}

	// Known-positive: a clean value arrives.
	c.runID = "run-1"
	if _, err := c.Call(context.Background(), "svc", "op", `{}`); err != nil {
		t.Fatalf("known-positive: a clean identity value was refused: %v", err)
	}
	if got := srv.count(); got != 1 {
		t.Fatalf("known-positive: the server received %d requests, want 1 -- the refusal above is not a broken fixture", got)
	}
	if got := srv.last().Get("X-Cleat-Run-Id"); got != "run-1" {
		t.Errorf("X-Cleat-Run-Id = %q", got)
	}
}

// TestACredentialDoesNotLeaveTheDeclaredHost is the task's 307 test, driven
// through `call` (so the CheckRedirect under test is forwardToService's).
// S1 refuses redirects in all three callers; this pins that the credential
// rides no redirect. If it does not hold, the slice stops and says so.
//
// Mutant: neutralise CheckRedirect in forwardToService (follow redirects) --
// the second listener receives the request and its zero-count assertion goes
// red.
func TestACredentialDoesNotLeaveTheDeclaredHost(t *testing.T) {
	b := newHeaderRecordingServer(t, http.StatusOK)
	// a redirects every request to b, a different port on the SAME host, so
	// the floor permits b and only CheckRedirect can stop the request. It
	// records the credential header on the request it saw.
	var gotCredential string
	a := newCountingServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotCredential = r.Header.Get("X-Api-Key")
		http.Redirect(w, r, b.URL+"/where-the-service-sent-it", http.StatusTemporaryRedirect)
	})
	c := credentialCaller(t, a.URL, "")

	_, err := c.Call(context.Background(), "svc", "op", `{}`)
	// The count assertions come first: a mutant that follows the redirect
	// returns 200 from B and no error, so an error assertion first would abort
	// before the property under test — that the credential reached nobody
	// else — was measured at all.
	if got := b.count(); got != 0 {
		t.Errorf("the redirect target received %d request(s); the operator credential and the identity headers left the declared host", got)
	}
	if got := a.count(); got != 1 {
		t.Fatalf("the declared endpoint received %d requests, want 1", got)
	}
	if err == nil {
		t.Fatal("a 307 returned no error")
	}
	if !strings.Contains(err.Error(), "redirect") {
		t.Errorf("error %q does not name the redirect", err)
	}
	// The positive half: the credential WAS in play on the request A saw. A
	// fixture where the credential never loaded would pass every assertion
	// above.
	if gotCredential != "operator-secret-value" {
		t.Errorf("A saw X-Api-Key = %q, want the operator credential -- without this the test would pass on a fixture that never loaded one", gotCredential)
	}

	// Known-positive: a direct 200 arrives and carries the credential.
	ok := newHeaderRecordingServer(t, http.StatusOK)
	c2 := credentialCaller(t, ok.URL, "")
	if _, err := c2.Call(context.Background(), "svc", "op", `{}`); err != nil {
		t.Fatalf("known-positive: %v", err)
	}
	if got := ok.last().Get("X-Api-Key"); got != "operator-secret-value" {
		t.Errorf("known-positive: X-Api-Key = %q, want the operator credential", got)
	}
}
