package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// countingServer records every request it receives: how many, and the raw
// RequestURI of each (r.URL.Path would hide an escape or a dot-segment).
type countingServer struct {
	*httptest.Server
	mu   sync.Mutex
	n    int
	uris []string
}

func newCountingServer(t *testing.T, h http.HandlerFunc) *countingServer {
	t.Helper()
	s := &countingServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.n++
		s.uris = append(s.uris, r.RequestURI)
		s.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(s.Server.Close)
	return s
}

func (s *countingServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

func (s *countingServer) lastURI() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.uris) == 0 {
		return ""
	}
	return s.uris[len(s.uris)-1]
}

// redirectingServer answers every request with the given redirect status to
// target. Both it and the target are httptest servers on 127.0.0.1 at
// different ports: the same host, which allowLoopbackForTest admits, so a
// followed redirect really arrives (a mutant that removes CheckRedirect is not
// a no-op).
func redirectingServer(t *testing.T, code int, target string) *countingServer {
	return newCountingServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target+"/where-the-service-sent-it", code)
	})
}

func replayCaller(t *testing.T, base string, ops string) *dbServiceCaller {
	t.Helper()
	m, err := parseIdempotencyKeyOps(ops)
	if err != nil {
		t.Fatalf("parseIdempotencyKeyOps: %v", err)
	}
	return &dbServiceCaller{
		serviceEndpoints:  endpointsFor(map[string]string{"payment": base}),
		idempotencyKeyOps: m,
		egress:            allowLoopbackForTest(),
	}
}

// TestARegisteredServiceCallDoesNotFollowARedirect: the service chose the
// redirect target and the operator did not, and net/http re-sends the method,
// body, Idempotency-Key and traceparent on 307/308. Mutant 1 (remove
// CheckRedirect) makes B receive a request; mutant 2 (drop the 3xx arm) makes
// the error transient. cleat#4515.
func TestARegisteredServiceCallDoesNotFollowARedirect(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			b := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
			a := redirectingServer(t, code, b.URL)
			c := &dbServiceCaller{
				serviceEndpoints: endpointsFor(map[string]string{"billing": a.URL}),
				egress:           allowLoopbackForTest(),
				traceID:          "0af7651916cd43dd8448eb211c80319c",
			}
			_, err := c.CallWithIdempotencyKey(context.Background(), "billing", "charge", `{}`, "key-abc")
			if err == nil {
				t.Fatal("a redirect returned no error")
			}
			if retryabilityOf(err) {
				t.Errorf("a redirect is transient (%v); the same call redirects again, so it must be permanent", err)
			}
			msg := err.Error()
			for _, want := range []string{"redirect", fmt.Sprint(code), "billing.charge"} {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q does not contain %q", msg, want)
				}
			}
			if strings.Contains(msg, "where-the-service-sent-it") || strings.Contains(msg, b.URL) {
				t.Errorf("error %q copies the Location the service chose; it is written into history", msg)
			}
			if got := b.count(); got != 0 {
				t.Errorf("the redirect target received %d request(s); Idempotency-Key and traceparent left the operator's endpoint", got)
			}
			if got := a.count(); got != 1 {
				t.Errorf("the registered endpoint received %d requests, want 1", got)
			}
		})
	}
	t.Run("known positive: a direct answer works", func(t *testing.T) {
		a := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
		c := &dbServiceCaller{serviceEndpoints: endpointsFor(map[string]string{"billing": a.URL}), egress: allowLoopbackForTest()}
		got, err := c.CallWithIdempotencyKey(context.Background(), "billing", "charge", `{}`, "key-abc")
		if err != nil || got != `{"ok":true}` {
			t.Fatalf("got %q, %v", got, err)
		}
	})
}

// TestAReplayUnderTheOriginalKeyDoesNotFollowARedirect: mutant 4 (remove
// CheckRedirect from ReplayUnderOriginalKey) turns the outcome into Resolved.
func TestAReplayUnderTheOriginalKeyDoesNotFollowARedirect(t *testing.T) {
	for _, code := range []int{302, 307} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			b := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
			a := redirectingServer(t, code, b.URL)
			c := replayCaller(t, a.URL, "payment.charge")
			resp, outcome, _ := c.ReplayUnderOriginalKey(context.Background(), "payment", "charge", `{}`, "key-abc")
			if outcome != engine.IdempotencyReplayCannotSay || resp != "" {
				t.Errorf("outcome %v resp %q, want CannotSay and empty", outcome, resp)
			}
			if got := b.count(); got != 0 {
				t.Errorf("the redirect target received %d request(s)", got)
			}
		})
	}
	t.Run("known positive: a direct answer resolves", func(t *testing.T) {
		a := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
		c := replayCaller(t, a.URL, "payment.charge")
		_, outcome, _ := c.ReplayUnderOriginalKey(context.Background(), "payment", "charge", `{}`, "key-abc")
		if outcome != engine.IdempotencyReplayResolved {
			t.Fatalf("outcome = %v", outcome)
		}
	})
}

// TestARegisteredServiceCallReadsOnlyAFinalResultAsSuccess: 200, 201, 203 and
// 204 are results (an empty 204 is the JSON null); 202 and the other 2xx are
// permanent errors. One request each: no retry inside the call.
// Mutants: restore `!= StatusOK` (201 row); drop the empty-204 mapping (204
// row); treat 202 as success (202 row); make the other-2xx arm transient.
func TestARegisteredServiceCallReadsOnlyAFinalResultAsSuccess(t *testing.T) {
	for _, tc := range []struct {
		status  int
		body    string
		want    string
		wantErr bool
	}{
		{200, `{"a":1}`, `{"a":1}`, false},
		{201, `{"id":"x"}`, `{"id":"x"}`, false},
		{203, `{"a":1}`, `{"a":1}`, false},
		{204, ``, `null`, false},
		{200, ``, ``, false},
		{202, `{"queued":true}`, ``, true},
		{205, ``, ``, true},
		{206, `{"part":1}`, ``, true},
	} {
		t.Run(fmt.Sprintf("%d_%d_bytes", tc.status, len(tc.body)), func(t *testing.T) {
			srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			c := &dbServiceCaller{serviceEndpoints: endpointsFor(map[string]string{"billing": srv.URL}), egress: allowLoopbackForTest()}
			got, err := c.CallWithIdempotencyKey(context.Background(), "billing", "charge", `{}`, "k")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("status %d returned %q with no error", tc.status, got)
				}
				if retryabilityOf(err) {
					t.Errorf("status %d is transient (%v); an accepted-not-done reply cannot be retried into a result", tc.status, err)
				}
				if !strings.Contains(err.Error(), fmt.Sprint(tc.status)) {
					t.Errorf("error %q does not name the status", err)
				}
			} else {
				if err != nil {
					t.Fatalf("status %d: %v", tc.status, err)
				}
				if got != tc.want {
					t.Errorf("status %d returned %q, want %q", tc.status, got, tc.want)
				}
			}
			if n := srv.count(); n != 1 {
				t.Errorf("server saw %d requests, want 1", n)
			}
		})
	}
	// A 204 that carries a body on the wire. net/http's client reads no body for
	// a 204 (READ: net/http/transfer.go, fixedLength returns 0 for status 204
	// before it looks at Content-Length), so this is the empty-204 row again, not
	// a branch that sees a with-body response: it pins null, nothing more.
	t.Run("204 with Content-Length and a body on the wire", func(t *testing.T) {
		srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			defer conn.Close()
			_, _ = conn.Write([]byte("HTTP/1.1 204 No Content\r\nContent-Length: 5\r\nConnection: close\r\n\r\nhello"))
		})
		c := &dbServiceCaller{serviceEndpoints: endpointsFor(map[string]string{"billing": srv.URL}), egress: allowLoopbackForTest()}
		got, err := c.CallWithIdempotencyKey(context.Background(), "billing", "charge", `{}`, "k")
		if err != nil || got != "null" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
}

// TestARegisteredServiceCallRefusesADotSegmentName: a name that is exactly "."
// or ".." is a path dot-segment. Mutant 9 (delete the refusal, keep
// url.PathEscape) stays red: PathEscape changes no admitted name.
func TestARegisteredServiceCallRefusesADotSegmentName(t *testing.T) {
	srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	ctx := context.Background()
	refused := []struct{ name, svc, op string }{
		{"operation ..", "billing", ".."},
		{"operation .", "billing", "."},
		{"service ..", "..", "charge"},
		{"service .", ".", "charge"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			before := srv.count()
			c := &dbServiceCaller{
				serviceEndpoints: endpointsFor(map[string]string{"billing": srv.URL}),
				benchSvcURL:      srv.URL, // a dotted service cannot be registered; this reaches it
				egress:           allowLoopbackForTest(),
			}
			_, err := c.CallWithIdempotencyKey(ctx, tc.svc, tc.op, `{}`, "k")
			if err == nil {
				t.Fatalf("%s/%s was sent as %q", tc.svc, tc.op, srv.lastURI())
			}
			if retryabilityOf(err) {
				t.Errorf("transient: %v", err)
			}
			if !strings.Contains(err.Error(), "dot-segment") {
				t.Errorf("error %q does not say why", err)
			}
			if got := srv.count() - before; got != 0 {
				t.Errorf("%d request(s) reached the server, first path %q", got, srv.lastURI())
			}
		})
	}
	for _, op := range []string{"a.b", "...", "..x", "x.."} {
		t.Run("known positive "+op, func(t *testing.T) {
			c := &dbServiceCaller{serviceEndpoints: endpointsFor(map[string]string{"billing": srv.URL}), egress: allowLoopbackForTest()}
			if _, err := c.CallWithIdempotencyKey(ctx, "billing", op, `{}`, "k"); err != nil {
				t.Fatalf("%v", err)
			}
			if got := srv.lastURI(); got != "/call/billing/"+op {
				t.Errorf("raw path = %q, want /call/billing/%s", got, op)
			}
		})
	}
}

// TestAReplayUnderTheOriginalKeyRefusesADotSegmentOperation. Mutant 10 deletes
// the refusal; mutant 11 moves it after resolveSecrets (subtest c); mutant 12
// moves it before the configuration guards (subtest e).
func TestAReplayUnderTheOriginalKeyRefusesADotSegmentOperation(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, ops string }{{"a: operation ..", "payment..."}, {"b: operation .", "payment.."}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
			c := replayCaller(t, srv.URL, tc.ops)
			op := strings.TrimPrefix(tc.ops, "payment.")
			resp, outcome, err := c.ReplayUnderOriginalKey(ctx, "payment", op, `{}`, "k")
			if outcome != engine.IdempotencyReplayCannotSay || resp != "" {
				t.Errorf("outcome %v resp %q", outcome, resp)
			}
			if err == nil || retryabilityOf(err) || !strings.Contains(err.Error(), "dot-segment") {
				t.Errorf("err = %v, want a permanent dot-segment refusal", err)
			}
			if got := srv.count(); got != 0 {
				t.Errorf("%d request(s) reached the server (%q)", got, srv.lastURI())
			}
		})
	}
	t.Run("c: nothing is resolved before the refusal", func(t *testing.T) {
		srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
		c := replayCaller(t, srv.URL, "payment...")
		c.secrets = nilDBSecretStore(t)
		_, _, err := c.ReplayUnderOriginalKey(tenantCtx(), "payment", "..",
			`{"headers":{"Authorization":"${secret:replay_dot_probe_secret}"}}`, "k")
		if err == nil || !strings.Contains(err.Error(), "dot-segment") {
			t.Fatalf("err = %v, want the dot-segment refusal", err)
		}
		if strings.Contains(err.Error(), "replay_dot_probe_secret") {
			t.Errorf("a secret lookup ran before the refusal: %v", err)
		}
	})
	t.Run("d: known positive a.b", func(t *testing.T) {
		srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
		c := replayCaller(t, srv.URL, "payment.a.b")
		_, outcome, err := c.ReplayUnderOriginalKey(ctx, "payment", "a.b", `{}`, "k")
		if err != nil || outcome != engine.IdempotencyReplayResolved || srv.lastURI() != "/call/payment/a.b" || srv.count() != 1 {
			t.Errorf("outcome %v err %v uri %q n %d", outcome, err, srv.lastURI(), srv.count())
		}
	})
	t.Run("e: an unconfigured .. stays quiet", func(t *testing.T) {
		srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
		c := replayCaller(t, srv.URL, "payment.charge")
		_, outcome, err := c.ReplayUnderOriginalKey(ctx, "payment", "..", `{}`, "k")
		if err != nil || outcome != engine.IdempotencyReplayCannotSay || srv.count() != 0 {
			t.Errorf("outcome %v err %v n %d, want CannotSay, nil, 0", outcome, err, srv.count())
		}
	})
}

// TestARegisteredServiceCallRefusesABodyOverTheCap. Mutants: bare LimitReader
// (i); `>=` (ii); delete the error-status cut (iii).
func TestARegisteredServiceCallRefusesABodyOverTheCap(t *testing.T) {
	serve := func(t *testing.T, status int, fill byte, n int) *dbServiceCaller {
		srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(strings.Repeat(string(fill), n)))
		})
		return &dbServiceCaller{serviceEndpoints: endpointsFor(map[string]string{"billing": srv.URL}), egress: allowLoopbackForTest()}
	}
	call := func(c *dbServiceCaller) (string, error) {
		return c.CallWithIdempotencyKey(context.Background(), "billing", "charge", `{}`, "k")
	}
	t.Run("i: one byte over is a permanent error naming the cap", func(t *testing.T) {
		_, err := call(serve(t, 200, 'x', serviceResponseMaxBytes+1))
		if err == nil || retryabilityOf(err) || !strings.Contains(err.Error(), "larger than the 1048576-byte cap") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("ii: exactly the cap is accepted", func(t *testing.T) {
		got, err := call(serve(t, 200, 'x', serviceResponseMaxBytes))
		if err != nil || len(got) != serviceResponseMaxBytes {
			t.Fatalf("len %d err %v", len(got), err)
		}
	})
	t.Run("iii: an error status keeps its cut and its classification", func(t *testing.T) {
		_, err := call(serve(t, 500, '#', 2<<20))
		if err == nil || !retryabilityOf(err) {
			t.Fatalf("err = %v, want transient", err)
		}
		if strings.Contains(err.Error(), "cap") {
			t.Errorf("a 500 was reported as a cap error")
		}
		if n := strings.Count(err.Error(), "#"); n != serviceResponseMaxBytes {
			t.Errorf("error carries %d body bytes, want the cut at %d", n, serviceResponseMaxBytes)
		}
	})
}

// TestAReplayUnderTheOriginalKeyRefusesABodyOverTheCap: a cut body must not be
// recorded as the original answer. Mutant 14 (bare LimitReader) and 15b (`>=`).
func TestAReplayUnderTheOriginalKeyRefusesABodyOverTheCap(t *testing.T) {
	run := func(t *testing.T, n int) (string, engine.IdempotencyReplayOutcome, error) {
		srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("x", n)))
		})
		return replayCaller(t, srv.URL, "payment.charge").ReplayUnderOriginalKey(context.Background(), "payment", "charge", `{}`, "k")
	}
	t.Run("one byte over is cannot-say", func(t *testing.T) {
		resp, outcome, err := run(t, serviceResponseMaxBytes+1)
		if outcome != engine.IdempotencyReplayCannotSay || resp != "" || err == nil || !strings.Contains(err.Error(), "1048576-byte cap") {
			t.Errorf("outcome %v len %d err %v", outcome, len(resp), err)
		}
	})
	t.Run("exactly the cap resolves", func(t *testing.T) {
		resp, outcome, err := run(t, serviceResponseMaxBytes)
		if outcome != engine.IdempotencyReplayResolved || len(resp) != serviceResponseMaxBytes || err != nil {
			t.Errorf("outcome %v len %d err %v", outcome, len(resp), err)
		}
	})
}
