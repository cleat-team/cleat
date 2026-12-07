package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// These tests read the PUBLISHED exposition, not the recorder's arguments:
// what an operator scrapes is the thing cleat#4515 S5 promises. Every case makes
// its own Metrics so a count in one cannot satisfy another.

var s5LabelRe = regexp.MustCompile(`(\w+)="((?:[^"\\]|\\.)*)"`)

type sample struct {
	labels map[string]string
	value  float64
}

func metricsForTest(t *testing.T) *prometheus.Metrics {
	t.Helper()
	m, err := prometheus.New(prometheus.Config{WorkerID: "s5-test"})
	if err != nil {
		t.Fatalf("prometheus.New: %v", err)
	}
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	return m
}

func samplesOf(t *testing.T, m *prometheus.Metrics, name string) []sample {
	t.Helper()
	rec := httptest.NewRecorder()
	m.ServeHTTP().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	var out []sample
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if !strings.HasPrefix(line, name+"{") && !strings.HasPrefix(line, name+" ") {
			continue
		}
		s := sample{labels: map[string]string{}}
		rest := line[len(name):]
		if i := strings.Index(line, "{"); i >= 0 {
			j := strings.LastIndex(line, "}")
			for _, kv := range s5LabelRe.FindAllStringSubmatch(line[i:j+1], -1) {
				s.labels[kv[1]] = kv[2]
			}
			rest = line[j+1:]
		}
		v, err := strconv.ParseFloat(strings.Fields(rest)[0], 64)
		if err != nil {
			t.Fatalf("sample value in %q: %v", line, err)
		}
		s.value = v
		out = append(out, s)
	}
	return out
}

// byOutcome sums cleat_service_calls_total per outcome for one service.
func byOutcome(t *testing.T, m *prometheus.Metrics, service string) (map[string]float64, float64) {
	t.Helper()
	got, total := map[string]float64{}, 0.0
	for _, s := range samplesOf(t, m, "cleat_service_calls_total") {
		if s.labels["service"] != service {
			t.Errorf("a series for service %q appeared, want only %q", s.labels["service"], service)
		}
		got[s.labels["outcome"]] += s.value
		total += s.value
	}
	return got, total
}

func histCount(t *testing.T, m *prometheus.Metrics) float64 {
	t.Helper()
	n := 0.0
	for _, s := range samplesOf(t, m, "cleat_service_call_duration_seconds_count") {
		n += s.value
	}
	return n
}

func s5DiscardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func quietCaller(t *testing.T, decl serviceDecl, base string) (*dbServiceCaller, *prometheus.Metrics) {
	t.Helper()
	m := metricsForTest(t)
	return &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{"billing": decl},
		metrics:          m,
		logger:           s5DiscardLogger(),
	}, m
}

func s5OKHandler(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }

func TestEachDeclaredServiceOutcomeIsRecordedForItsCause(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	closed := httptest.NewServer(http.HandlerFunc(s5OKHandler))
	closedURL := closed.URL
	closed.Close()

	cases := []struct {
		name    string
		outcome string
		handler http.HandlerFunc
		// decl builds the declaration against the test server's URL.
		decl func(base string) serviceDecl
		op   string
		// grants/tenant wiring
		store   *fakeGrants
		noDial  bool
		secrets bool
		body    string
		wantErr func(error) bool
	}{
		{name: "ok", outcome: "ok", handler: s5OKHandler},
		{name: "client_error/400", outcome: "client_error", handler: status(400)},
		{name: "client_error/202", outcome: "client_error", handler: status(202)},
		{name: "server_error/503", outcome: "server_error", handler: status(503)},
		{name: "server_error/grant_read", outcome: "server_error", handler: s5OKHandler, noDial: true,
			store: &fakeGrants{err: errors.New("db down")},
			decl:  func(b string) serviceDecl { return fileDecl(b, serviceGrantsRequired) }},
		{name: "server_error/connection_refused", outcome: "server_error", noDial: true,
			decl: func(string) serviceDecl { return fileDecl(closedURL, serviceGrantsOpen) }},
		{name: "timeout", outcome: "timeout",
			handler: func(w http.ResponseWriter, _ *http.Request) { time.Sleep(300 * time.Millisecond) },
			decl: func(b string) serviceDecl {
				d := fileDecl(b, serviceGrantsOpen)
				d.timeout = 100 * time.Millisecond
				return d
			}},
		{name: "refused/operations", outcome: "refused", handler: s5OKHandler, noDial: true, op: "b",
			decl: func(b string) serviceDecl {
				d := fileDecl(b, serviceGrantsOpen)
				d.operations = []string{"a"}
				return d
			}},
		{name: "refused/dot_segment", outcome: "refused", handler: s5OKHandler, noDial: true, op: ".."},
		{name: "refused/secrets_allowlist", outcome: "refused", handler: s5OKHandler, noDial: true,
			body: `{"k":"${secret:other}"}`,
			decl: func(b string) serviceDecl {
				d := fileDecl(b, serviceGrantsOpen)
				d.secrets = []string{"mine"}
				return d
			}},
		{name: "refused/missing_secret", outcome: "refused", handler: s5OKHandler, noDial: true,
			body: `{"k":"${secret:nope}"}`, secrets: true},
		{name: "refused/header_control_byte", outcome: "refused", handler: s5OKHandler, noDial: true,
			decl: func(b string) serviceDecl {
				d := fileDecl(b, serviceGrantsOpen)
				d.credentialHeader, d.credential = "X-Api-Key", "bad\nvalue"
				return d
			}},
		{name: "refused/egress", outcome: "refused", handler: s5OKHandler, noDial: true,
			// loopback NOT exempted: the egress floor refuses the dial.
			decl: func(b string) serviceDecl { return serviceDecl{base: b, grants: serviceGrantsOpen} },
			wantErr: func(err error) bool {
				var d *engine.EgressDeniedError
				return errors.As(err, &d)
			}},
		{name: "not_granted", outcome: "not_granted", handler: s5OKHandler, noDial: true,
			store: &fakeGrants{allowed: map[string]bool{}},
			decl:  func(b string) serviceDecl { return fileDecl(b, serviceGrantsRequired) }},
		{name: "redirect", outcome: "redirect", handler: status(302)},
		{name: "oversize", outcome: "oversize",
			handler: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(bytes.Repeat([]byte("x"), 100)) },
			decl: func(b string) serviceDecl {
				d := fileDecl(b, serviceGrantsOpen)
				d.maxResponseBytes = 10
				return d
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.handler
			if h == nil {
				h = s5OKHandler
			}
			srv := newCountingServer(t, h)
			mk := tc.decl
			if mk == nil {
				mk = func(b string) serviceDecl { return fileDecl(b, serviceGrantsOpen) }
			}
			c, m := quietCaller(t, mk(srv.URL), srv.URL)
			if tc.store != nil {
				c.serviceGrants = tc.store
			}
			if tc.secrets {
				c.secrets = nilDBSecretStore(t)
			}
			op, body := tc.op, tc.body
			if op == "" {
				op = "charge"
			}
			if body == "" {
				body = "{}"
			}
			_, err := c.Call(tenantCtx(), "billing", op, body)
			if tc.outcome == "ok" {
				if err != nil {
					t.Fatalf("the ok case errored: %v", err)
				}
			} else if err == nil {
				t.Fatal("the failing case returned no error")
			}
			if tc.wantErr != nil && !tc.wantErr(err) {
				t.Fatalf("the error does not reach the row under test: %v", err)
			}
			got, total := byOutcome(t, m, "billing")
			if got[tc.outcome] != 1 {
				t.Errorf("outcome %q = %v, want 1 (all outcomes: %v)", tc.outcome, got[tc.outcome], got)
			}
			if total != 1 {
				t.Errorf("total over all outcomes = %v, want exactly 1 per attempt (%v)", total, got)
			}
			if n := histCount(t, m); n != 1 {
				t.Errorf("duration histogram _count = %v, want 1", n)
			}
			if tc.noDial && srv.count() != 0 {
				t.Errorf("a refused call dialled %d time(s)", srv.count())
			}
		})
	}
}

// s5CapturingLogger returns a logger writing JSON to buf at Debug and above.
func s5CapturingLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestWhichOutcomeWinsWhenTwoApply(t *testing.T) {
	t.Run("P1 a grant refusal on an operation that is also outside the allowlist is not_granted", func(t *testing.T) {
		srv := newCountingServer(t, s5OKHandler)
		d := fileDecl(srv.URL, serviceGrantsRequired)
		d.operations = []string{"a"}
		c, m := quietCaller(t, d, srv.URL)
		c.serviceGrants = &fakeGrants{allowed: map[string]bool{}}
		for _, op := range []string{"b", ".."} {
			if _, err := c.Call(tenantCtx(), "billing", op, "{}"); err == nil {
				t.Fatal("no error")
			}
			_ = op
		}
		got, total := byOutcome(t, m, "billing")
		if got["not_granted"] != 2 || total != 2 {
			t.Fatalf("outcomes %v, want not_granted=2 only", got)
		}
	})
	t.Run("P2 a 3xx with a body over the cap is redirect", func(t *testing.T) {
		srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(302)
			_, _ = w.Write(bytes.Repeat([]byte("x"), 100))
		})
		d := fileDecl(srv.URL, serviceGrantsOpen)
		d.maxResponseBytes = 10
		c, m := quietCaller(t, d, srv.URL)
		_, _ = c.Call(tenantCtx(), "billing", "op", "{}")
		got, total := byOutcome(t, m, "billing")
		if got["redirect"] != 1 || total != 1 {
			t.Fatalf("outcomes %v, want redirect=1 only", got)
		}
	})
	t.Run("P3 headers arrived and the body stalls past the timeout is timeout, status 200", func(t *testing.T) {
		srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(200)
			_, _ = w.Write([]byte("partial"))
			w.(http.Flusher).Flush()
			time.Sleep(400 * time.Millisecond)
		})
		d := fileDecl(srv.URL, serviceGrantsOpen)
		d.timeout = 100 * time.Millisecond
		c, m := quietCaller(t, d, srv.URL)
		var buf bytes.Buffer
		c.logger = s5CapturingLogger(&buf)
		c.serviceCallTimeout = 2 * time.Second
		if _, err := c.Call(tenantCtx(), "billing", "op", "{}"); err == nil {
			t.Fatal("a stalled body returned no error")
		}
		got, total := byOutcome(t, m, "billing")
		if got["timeout"] != 1 || total != 1 {
			t.Fatalf("outcomes %v, want timeout=1 only", got)
		}
		var rec map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
			t.Fatalf("log line: %v\n%s", err, buf.String())
		}
		if rec["status"] != float64(200) {
			t.Errorf("logged status = %v, want 200 (the headers had arrived)", rec["status"])
		}
	})
}

func TestARetriedDeclaredCallRecordsEachAttempt(t *testing.T) {
	n := 0
	srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		n++
		if n == 1 {
			w.WriteHeader(503)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	c, m := quietCaller(t, fileDecl(srv.URL, serviceGrantsOpen), srv.URL)
	// Two calls under one key stand in for the engine loop's two attempts: the
	// loop calls ServiceCaller once per attempt (pinned engine-side by
	// TestDurableCallWithRetry_FreshRetriesExhausted).
	if _, err := c.CallWithIdempotencyKey(tenantCtx(), "billing", "charge", "{}", "k1"); err == nil {
		t.Fatal("the 503 attempt returned no error")
	}
	if _, err := c.CallWithIdempotencyKey(tenantCtx(), "billing", "charge", "{}", "k1"); err != nil {
		t.Fatalf("the second attempt: %v", err)
	}
	got, total := byOutcome(t, m, "billing")
	if got["server_error"] != 1 || got["ok"] != 1 || total != 2 {
		t.Fatalf("outcomes %v, want server_error=1 ok=1 (two attempts)", got)
	}
	if h := histCount(t, m); h != 2 {
		t.Errorf("histogram _count = %v, want 2", h)
	}
}

func TestManyOperationNamesMakeOneSeriesPerServiceAndOutcome(t *testing.T) {
	srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close")
		_, _ = w.Write([]byte(`{}`))
	})
	// operations is nil: every name is permitted, so these calls take the ok path.
	c, m := quietCaller(t, fileDecl(srv.URL, serviceGrantsOpen), srv.URL)
	for i := 0; i < 1000; i++ {
		if _, err := c.Call(tenantCtx(), "billing", fmt.Sprintf("op%04d", i), "{}"); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	calls := samplesOf(t, m, "cleat_service_calls_total")
	if len(calls) != 1 || calls[0].value != 1000 || calls[0].labels["outcome"] != "ok" {
		t.Fatalf("1000 operation names made %d series %+v, want one {service,outcome=ok}=1000", len(calls), calls)
	}
	counts := samplesOf(t, m, "cleat_service_call_duration_seconds_count")
	if len(counts) != 1 || counts[0].value != 1000 {
		t.Fatalf("duration _count series = %+v, want one of 1000", counts)
	}
	for _, name := range []string{"cleat_service_calls_total", "cleat_service_call_duration_seconds_bucket", "cleat_service_call_duration_seconds_sum"} {
		for _, s := range samplesOf(t, m, name) {
			if _, bad := s.labels["operation"]; bad {
				t.Errorf("%s carries an operation label: %v", name, s.labels)
			}
		}
	}
}

func TestAnUnregisteredServiceRecordsNothing(t *testing.T) {
	srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close")
		_, _ = w.Write([]byte(`{}`))
	})
	m := metricsForTest(t)
	c := &dbServiceCaller{
		benchSvcURL: srv.URL, metrics: m, logger: s5DiscardLogger(),
		egress: allowLoopbackForTest(),
	}
	for i := 0; i < 100; i++ {
		if _, err := c.Call(tenantCtx(), fmt.Sprintf("svc%03d", i), "op", "{}"); err != nil {
			t.Fatalf("bench call %d: %v", i, err)
		}
	}
	if srv.count() != 100 {
		t.Fatalf("the bench server saw %d calls, want 100: the calls did not take the path under test", srv.count())
	}
	_, _ = c.Call(tenantCtx(), "http", "fetch", `{"url":"http://127.0.0.1:1/"}`)
	if ss := samplesOf(t, m, "cleat_service_calls_total"); len(ss) != 0 {
		t.Fatalf("an unregistered service recorded %+v; its name is guest-chosen", ss)
	}
}

func TestADeclaredServiceReplayIsRecorded(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		op      string
		outcome string
	}{
		{"200", 200, "charge", "ok"},
		{"503", 503, "charge", "server_error"},
		{"409", 409, "charge", "client_error"},
		{"302", 302, "charge", "redirect"},
		{"202", 202, "charge", "client_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				if tc.status == 200 {
					_, _ = w.Write([]byte(`{}`))
				}
			})
			c := replayCaller(t, srv.URL, "payment.charge")
			c.metrics, c.logger = metricsForTest(t), s5DiscardLogger()
			c.serviceEndpoints = map[string]serviceDecl{"payment": fileDecl(srv.URL, serviceGrantsOpen)}
			if _, _, err := c.ReplayUnderOriginalKey(tenantCtx(), "payment", tc.op, "{}", "k"); err != nil {
				t.Fatalf("replay: %v", err)
			}
			got, total := byOutcomeFor(t, c.metrics, "payment")
			if got[tc.outcome] != 1 || total != 1 {
				t.Fatalf("outcomes %v, want %s=1 only", got, tc.outcome)
			}
		})
	}
	t.Run("an operation outside idempotencyKeyOps records nothing", func(t *testing.T) {
		srv := newCountingServer(t, s5OKHandler)
		c := replayCaller(t, srv.URL, "payment.charge")
		c.metrics, c.logger = metricsForTest(t), s5DiscardLogger()
		_, out, err := c.ReplayUnderOriginalKey(tenantCtx(), "payment", "refund", "{}", "k")
		if err != nil || out != engine.IdempotencyReplayCannotSay {
			t.Fatalf("out=%v err=%v", out, err)
		}
		if ss := samplesOf(t, c.metrics, "cleat_service_calls_total"); len(ss) != 0 {
			t.Fatalf("recorded %+v", ss)
		}
	})
}

func byOutcomeFor(t *testing.T, m *prometheus.Metrics, service string) (map[string]float64, float64) {
	return byOutcome(t, m, service)
}

func TestTheServiceCallLogLineCarriesNoBodyHeaderOrSecret(t *testing.T) {
	const cred, marker, key, opName = "CRED-VALUE-9f3a", "BODY-MARKER-7c1e", "IDEM-KEY-5b2d", "secret-operation-name"
	srv := newCountingServer(t, s5OKHandler)
	d := fileDecl(srv.URL, serviceGrantsOpen)
	d.credentialHeader, d.credential = "X-Api-Key", cred
	c, _ := quietCaller(t, d, srv.URL)
	var buf bytes.Buffer
	c.logger = s5CapturingLogger(&buf)
	if _, err := c.CallWithIdempotencyKey(tenantCtx(), "billing", opName, `{"m":"`+marker+`"}`, key); err != nil {
		t.Fatal(err)
	}
	raw := buf.String()
	for _, leak := range []string{cred, marker, key, opName} {
		if strings.Contains(raw, leak) {
			t.Errorf("the log carries %q:\n%s", leak, raw)
		}
	}
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != 1 {
		t.Fatalf("want exactly one record, got %d:\n%s", len(lines), raw)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range rec {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"duration_ms", "level", "msg", "outcome", "service", "status", "time"}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Errorf("log keys = %v, want %v", keys, want)
	}
	if rec["level"] != "INFO" || rec["msg"] != "declared service call" || rec["outcome"] != "ok" || rec["service"] != "billing" || rec["status"] != float64(200) {
		t.Errorf("record = %v", rec)
	}
}

func TestTheLongestDeclaredCallTimeoutFitsTheDurationBuckets(t *testing.T) {
	// --heartbeat is bounded below 150s (config.go); 150s is the supremum.
	if got := durableCallClientTimeout(150 * time.Second); got >= 600*time.Second {
		t.Fatalf("the longest declared-service client timeout is %v, past the histogram's 600s top bucket; raise the bucket", got)
	}
}
