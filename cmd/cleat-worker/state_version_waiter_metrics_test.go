package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/monitoring/prometheus"
)

const stateVersionQuery = "/api/workflows/wf-1/query?min_state_version=5"

func waiterMetrics(t *testing.T, api *apiServer) *prometheus.Metrics {
	t.Helper()
	m, err := prometheus.New(prometheus.Config{WorkerID: "waiter-test"})
	if err != nil {
		t.Fatal(err)
	}
	api.worker.Metrics = m
	return m
}

func checkWaiterMetrics(t *testing.T, m *prometheus.Metrics, stage string, active, refusals int) {
	t.Helper()
	rec := httptest.NewRecorder()
	m.ServeHTTP().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: scrape returned %d: %s", stage, rec.Code, rec.Body.String())
	}
	lines := strings.Split(rec.Body.String(), "\n")
	for _, metric := range []struct {
		name string
		want int
	}{
		{"cleat_state_version_waiters_in_flight", active},
		{"cleat_state_version_waiter_refusals_total", refusals},
	} {
		var got []string
		for _, line := range lines {
			if strings.HasPrefix(line, metric.name+"{") || strings.HasPrefix(line, metric.name+" ") {
				got = append(got, line)
			}
		}
		want := fmt.Sprintf(`%s{worker_id="waiter-test"} %d`, metric.name, metric.want)
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s: got %q, want [%q]", stage, got, want)
		}
	}
}

func startWaiter(ctx context.Context, api *apiServer, target string) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		api.handleGetQueryState(rec, req, "wf-1")
		done <- rec
	}()
	return done
}

func TestStateVersionWaiterMetrics(t *testing.T) {
	t.Run("answer_and_cap_refusals", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			store := &parkedStore{release: make(chan struct{})}
			ms := existingWorkflow(&mockStore{})
			ms.readQueryStateVersionFn = store.read
			api := newTestAPIServer(ms)
			api.stateVersionWaiterCap = 2
			m := waiterMetrics(t, api)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			first := startWaiter(ctx, api, stateVersionQuery)
			second := startWaiter(ctx, api, stateVersionQuery)
			synctest.Wait()
			checkWaiterMetrics(t, m, "both slots held", 2, 0)

			for i := 1; i <= 2; i++ {
				rec := doQuery(api, stateVersionQuery)
				if rec.Code != http.StatusTooManyRequests || detailOf(t, rec) != "state_version_waiters_exceeded" || rec.Header().Get("Retry-After") == "" {
					t.Errorf("refusal %d: got HTTP %d, Retry-After %q and body %s", i, rec.Code, rec.Header().Get("Retry-After"), rec.Body)
				}
				checkWaiterMetrics(t, m, fmt.Sprintf("after refusal %d", i), 2, i)
			}

			close(store.release)
			for _, done := range []<-chan *httptest.ResponseRecorder{first, second} {
				if rec := <-done; rec.Code != http.StatusOK {
					t.Errorf("answered %d after the version was reached: %s", rec.Code, rec.Body)
				}
			}
			checkWaiterMetrics(t, m, "both waits answered", 0, 2)
		})
	})
	t.Run("timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			api := queryServer(&versionScript{steps: []engine.QueryStateVersionInfo{running(0)}})
			m := waiterMetrics(t, api)
			done := startWaiter(t.Context(), api, stateVersionQuery+"&wait_ms=1")
			synctest.Wait()
			checkWaiterMetrics(t, m, "before timeout", 1, 0)

			// Joining the handler lets the bubble clock advance to the deadline.
			rec := <-done
			if rec.Code != http.StatusConflict || detailOf(t, rec) != "state_version_not_reached" {
				t.Errorf("timed-out wait answered %d: %s", rec.Code, rec.Body)
			}
			checkWaiterMetrics(t, m, "after timeout", 0, 0)
		})
	})
	t.Run("client_cancel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			api := queryServer(&versionScript{steps: []engine.QueryStateVersionInfo{running(0)}})
			m := waiterMetrics(t, api)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := startWaiter(ctx, api, stateVersionQuery)
			synctest.Wait()
			checkWaiterMetrics(t, m, "before cancellation", 1, 0)

			cancel()
			if rec := <-done; rec.Body.Len() != 0 {
				t.Errorf("cancelled wait wrote %q", rec.Body)
			}
			checkWaiterMetrics(t, m, "after cancellation", 0, 0)
		})
	})
}
