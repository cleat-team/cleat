package prometheus

import (
	"context"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// scrapeSamples returns every sample line of one metric name from the
// exposition, as (sorted label names, labels, value). It parses the label set
// rather than matching a substring, so a value that contains "operation=" is
// not mistaken for a label.
type scrapedSample struct {
	labels map[string]string
	value  float64
}

var scrapeLabelRe = regexp.MustCompile(`(\w+)="((?:[^"\\]|\\.)*)"`)

func scrapeSamples(t *testing.T, m *Metrics, name string) []scrapedSample {
	t.Helper()
	rec := httptest.NewRecorder()
	m.ServeHTTP().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	var out []scrapedSample
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if !strings.HasPrefix(line, name+"{") && !strings.HasPrefix(line, name+" ") {
			continue
		}
		s := scrapedSample{labels: map[string]string{}}
		if i := strings.Index(line, "{"); i >= 0 {
			j := strings.LastIndex(line, "}")
			for _, kv := range scrapeLabelRe.FindAllStringSubmatch(line[i:j+1], -1) {
				s.labels[kv[1]] = kv[2]
			}
			line = line[j+1:]
		} else {
			line = line[len(name):]
		}
		v, err := strconv.ParseFloat(strings.Fields(line)[0], 64)
		if err != nil {
			t.Fatalf("unparseable sample value in %q: %v", line, err)
		}
		s.value = v
		out = append(out, s)
	}
	return out
}

func labelNames(s scrapedSample) []string {
	var n []string
	for k := range s.labels {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

func TestServiceCallOutcomesAreTheEightOfTheDesign(t *testing.T) {
	want := []string{"ok", "client_error", "server_error", "timeout", "refused", "not_granted", "redirect", "oversize"}
	var got []string
	for _, o := range []ServiceCallOutcome{
		ServiceCallOK, ServiceCallClientError, ServiceCallServerError, ServiceCallTimeout,
		ServiceCallRefused, ServiceCallNotGranted, ServiceCallRedirect, ServiceCallOversize,
	} {
		got = append(got, o.String())
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("outcomes = %v, want the design's eight %v", got, want)
	}
}

func TestRecordServiceCallCarriesExactlyServiceAndOutcome(t *testing.T) {
	m, err := New(Config{WorkerID: "w1"})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown(context.Background())
	m.RecordServiceCall(context.Background(), "billing", ServiceCallOK, 30*time.Millisecond)

	for _, name := range []string{
		"cleat_service_calls_total",
		"cleat_service_call_duration_seconds_count",
		"cleat_service_call_duration_seconds_sum",
		"cleat_service_call_duration_seconds_bucket",
	} {
		ss := scrapeSamples(t, m, name)
		if len(ss) == 0 {
			t.Fatalf("%s has no sample after one RecordServiceCall", name)
		}
		for _, s := range ss {
			names := labelNames(s)
			// service and outcome are the contract; worker_id is the recorder's
			// default attribute; le is the bucket bound; anything else is a label
			// this series was not meant to carry. otel_scope_* are the exporter's.
			for _, n := range names {
				switch {
				case n == "service", n == "outcome", n == "worker_id", n == "le", strings.HasPrefix(n, "otel_scope_"):
				default:
					t.Errorf("%s carries unexpected label %q (labels %v)", name, n, names)
				}
			}
			if s.labels["service"] != "billing" || s.labels["outcome"] != "ok" {
				t.Errorf("%s labels = %v, want service=billing outcome=ok", name, s.labels)
			}
		}
	}
	if ss := scrapeSamples(t, m, "cleat_service_calls_total"); len(ss) != 1 || ss[0].value != 1 {
		t.Errorf("cleat_service_calls_total = %+v, want one series of 1", ss)
	}
	if ss := scrapeSamples(t, m, "cleat_service_call_duration_seconds_count"); len(ss) != 1 || ss[0].value != 1 {
		t.Errorf("duration _count = %+v, want one series of 1", ss)
	}
}

func TestAnUnsetServiceCallOutcomeRecordsNothing(t *testing.T) {
	m, err := New(Config{WorkerID: "w1"})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown(context.Background())
	m.RecordServiceCall(context.Background(), "billing", ServiceCallOutcome{}, time.Second)
	if ss := scrapeSamples(t, m, "cleat_service_calls_total"); len(ss) != 0 {
		t.Fatalf("the zero outcome recorded %+v", ss)
	}
}

func TestTheServiceCallDurationBucketsReachPastTheLongestCallTimeout(t *testing.T) {
	m, err := New(Config{WorkerID: "w1"})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown(context.Background())
	m.RecordServiceCall(context.Background(), "billing", ServiceCallOK, time.Millisecond)
	var top float64
	for _, s := range scrapeSamples(t, m, "cleat_service_call_duration_seconds_bucket") {
		if le := s.labels["le"]; le != "+Inf" {
			if v, err := strconv.ParseFloat(le, 64); err == nil && v > top {
				top = v
			}
		}
	}
	// --heartbeat is bounded below 150s and the client timeout is derived from
	// it (cmd/cleat-worker durableCallClientTimeout); that function lives in
	// package main, so the bound is restated here and the worker package pins
	// the derivation in its own test.
	if top < 600 {
		t.Fatalf("largest finite bucket %vs; the longest declared-service attempt can outlast it", top)
	}
}
