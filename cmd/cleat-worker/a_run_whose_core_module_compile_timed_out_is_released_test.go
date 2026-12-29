package main

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#5298. A core module (Go, Rust, Java, TypeScript) is now compiled in the precompile child like a component, and refused like one: a child killed by the memory limit, or one that ran past
// --component-precompile-timeout. The guest never ran, so the run is released with the refusal's retry-after, not failed. What this pins that the component test beside it cannot: the release names
// a core module and, for a timeout, the flag that bounded it, and the metric carries reason="timeout". The component test stays as it was and is the guard that the component text did not move.
//
// The refusal is wrapped as loadOrCompileModule wraps it ("host: compile: %w"), so the branch that recognises it is shown to see through the wrapping the engine really applies.
func TestARunWhoseCoreModuleCompileTimedOutIsReleasedForItsRetryAfterNotFailedAndNamesTheFlag(t *testing.T) {
	const retryAfter = 7 * time.Minute
	for _, tc := range []struct {
		name         string
		refusal      *engine.ComponentCompileRefusedError
		wantInLog    []string
		wantNotInLog []string
		wantReason   string
	}{
		{
			name: "timeout",
			refusal: &engine.ComponentCompileRefusedError{MemoryLimitBytes: 512 << 20, RetryAfter: retryAfter, Window: 5 * time.Minute, CoreModule: true,
				Reason: engine.ComponentCompileRefusedTimeout, Timeout: 5 * time.Minute, Cause: errors.New("child: timed out after 5m0s")},
			wantInLog:    []string{"core module", "within --component-precompile-timeout", "level=ERROR", "retry_after=7m0s"},
			wantNotInLog: []string{"for want of memory"},
			wantReason:   "timeout",
		},
		{
			name: "child killed",
			refusal: &engine.ComponentCompileRefusedError{MemoryLimitBytes: 512 << 20, ParallelCompilation: true, RetryAfter: retryAfter, Window: 5 * time.Minute, CoreModule: true,
				Cause: errors.New("signal: killed")},
			wantInLog:    []string{"core module for want of memory", "level=ERROR", "retry_after=7m0s", "512 MiB memory limit"},
			wantNotInLog: []string{"workflow's component"},
			wantReason:   "child_killed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, rb := newRefusalFixture(t, fmt.Errorf("host: compile: %w", tc.refusal))

			before := time.Now()
			f.run()

			if rb.calls.Load() != 1 {
				t.Fatalf("the backend was reached %d time(s), want 1: the test never got a refusal to release, so it proves nothing\n%s", rb.calls.Load(), f.logs.String())
			}
			if f.fails.Load() != 0 || f.releases.Load() != 1 {
				t.Fatalf("fails=%d releases=%d, want 0 and 1: the guest never ran, so a refused core compile is released, not failed.\n%s", f.fails.Load(), f.releases.Load(), f.logs.String())
			}
			if f.nextWake.Before(before.Add(retryAfter - time.Second)) {
				t.Errorf("released for %v, want about %v", f.nextWake.Sub(before), retryAfter)
			}
			log := f.logs.String()
			for _, want := range tc.wantInLog {
				if !strings.Contains(log, want) {
					t.Errorf("the log lacks %q:\n%s", want, log)
				}
			}
			for _, not := range tc.wantNotInLog {
				if strings.Contains(log, not) {
					t.Errorf("the log says %q, which is not what happened to this core module:\n%s", not, log)
				}
			}

			rec := httptest.NewRecorder()
			f.w.Metrics.ServeHTTP().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
			var line string
			for _, l := range strings.Split(rec.Body.String(), "\n") {
				if strings.HasPrefix(l, "cleat_workflow_releases_total") && strings.Contains(l, `check="component_compile_refused"`) {
					line = l
				}
			}
			if want := fmt.Sprintf(`reason=%q`, tc.wantReason); !strings.Contains(line, want) {
				t.Errorf("cleat_workflow_releases_total{check=\"component_compile_refused\"} = %q, want it to carry %s", line, want)
			}
			if !strings.HasSuffix(strings.TrimSpace(line), " 1") {
				t.Errorf("the counter line %q does not end in a count of 1", line)
			}
		})
	}
}
