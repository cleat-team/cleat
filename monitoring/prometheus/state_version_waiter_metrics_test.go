package prometheus

import (
	"strings"
	"testing"
)

func TestStateVersionWaiterMetricsAtStartup(t *testing.T) {
	m, err := New(Config{WorkerID: "w1"})
	if err != nil {
		t.Fatal(err)
	}
	body := scrape(t, m)
	samples := parseExposition(t, body)
	for _, metric := range []struct{ name, kind string }{
		{"cleat_state_version_waiters_in_flight", "gauge"},
		{"cleat_state_version_waiter_refusals_total", "counter"},
	} {
		t.Run(metric.name, func(t *testing.T) {
			help, metadata := false, false
			for _, line := range strings.Split(body, "\n") {
				if description, ok := strings.CutPrefix(line, "# HELP "+metric.name+" "); ok {
					help = strings.TrimSpace(description) != ""
				}
				if line == "# TYPE "+metric.name+" "+metric.kind {
					metadata = true
				}
			}
			if !help {
				t.Error("missing HELP")
			}
			if !metadata {
				t.Errorf("missing TYPE %s", metric.kind)
			}
			count := 0
			for _, s := range samples {
				if s.name != metric.name {
					continue
				}
				count++
				if len(s.labels) != 1 || s.labels["worker_id"] != "w1" || s.value != 0 {
					t.Errorf("sample = %v %v, want only worker_id=w1 and value 0", s.labels, s.value)
				}
			}
			if count != 1 {
				t.Errorf("got %d startup samples, want one", count)
			}
		})
	}
}
