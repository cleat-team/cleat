package engine

import (
	"context"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// TestTheRetryCounterIsLabelledByServiceOnly: the operation is chosen by the
// workflow, so publishing it as a label made cleat_call_retries_total
// unbounded (cleat#4515 S5). `service` is a global label to the dashboard
// guard, so no dashboard test notices it coming back; this one does.
func TestTheRetryCounterIsLabelledByServiceOnly(t *testing.T) {
	m, err := prometheus.New(prometheus.Config{WorkerID: "test-worker"})
	if err != nil {
		t.Fatalf("prometheus.New: %v", err)
	}
	defer m.Shutdown(context.Background())

	errCaller := &errorCaller{calls: 0, errMsg: "transient error"}
	s := newTestExecSession()
	s.engine.caller = errCaller
	s.engine.Metrics = m
	s.DurableCallWithRetry(context.Background(), nil,
		"my-svc", "my-op", `{"key":"val"}`, 3, 1, 100, 10, "", 0, 0)
	if errCaller.calls != 3 {
		t.Fatalf("expected 3 call attempts, got %d", errCaller.calls)
	}

	rec := httptest.NewRecorder()
	m.ServeHTTP().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	line := findMetricLine(t, rec.Body.String(), "cleat_call_retries_total")

	names := map[string]string{}
	for _, kv := range regexp.MustCompile(`(\w+)="([^"]*)"`).FindAllStringSubmatch(line, -1) {
		names[kv[1]] = kv[2]
	}
	if names["service"] != "my-svc" {
		t.Errorf("service label = %q, want my-svc (line %q)", names["service"], line)
	}
	if _, bad := names["operation"]; bad {
		t.Errorf("cleat_call_retries_total carries an operation label again: %q", line)
	}
	if !strings.HasSuffix(strings.TrimSpace(line), " 2") {
		t.Errorf("want 2 retries after 3 attempts, line %q", line)
	}
}
