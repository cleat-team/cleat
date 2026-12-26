package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4946 slice 3c. TestOnlyAStoredCapabilityCountAtTheLimitEndsARun pins the one predicate that lets a capability_check failure end a
// run, and the text the run ends with. The nil case is the property that matters: a claim path that does not project the column (a sharded
// or older store) yields a nil count, and a count that was not read must never fail a run.
func TestOnlyAStoredCapabilityCountAtTheLimitEndsARun(t *testing.T) {
	limit := engine.MaxConsecutiveCapabilityCheckReleases
	n := func(v int64) *int64 { return &v }
	for _, c := range []struct {
		name string
		in   *int64
		want bool
	}{
		{"not read (nil)", nil, false},
		{"zero", n(0), false},
		{"one below the limit", n(limit - 1), false},
		{"at the limit", n(limit), true},
		{"above the limit", n(limit + 1), true},
	} {
		if got := capabilityCheckExhausted(c.in); got != c.want {
			t.Errorf("capabilityCheckExhausted(%s) = %v, want %v", c.name, got, c.want)
		}
	}

	missing := []string{"call.cleat_http_fetch", "call.cleat_register_query_handler"}
	msg := capabilityCheckReleasesExhaustedMessage(60, 60, "worker-7", missing)
	last := -1
	for _, want := range []string{"capability_check_releases_exhausted", "60 consecutive", "limit 60", "worker-7", missing[0], missing[1]} {
		i := strings.Index(msg, want)
		if i < 0 {
			t.Errorf("the message %q lacks %q", msg, want)
		}
		if i < last && (want == missing[0] || want == missing[1]) {
			t.Errorf("the message %q names %q out of order", msg, want)
		}
		if want == missing[0] {
			last = i
		}
	}
}

// capabilityCheckMock adds the optional counter to the worker tests' mockStore. It records the calls and returns the configured error.
type capabilityCheckMock struct {
	*mockStore
	release    error
	countCalls int
	lastWake   time.Time
}

func (m *capabilityCheckMock) ReleaseForCapabilityCheck(_ context.Context, _, _ string, _ int64, until time.Time) error {
	m.countCalls++
	m.lastWake = until
	return m.release
}

func (m *capabilityCheckMock) ClearCapabilityCheckReleases(context.Context, string, string, int64) error {
	return nil
}

// cleat#4946 slice 3c. A capability_check release the store cannot COUNT still releases the run. The fallback is only for "cannot count": a
// lost fence or a store error is not a reason to release a second time, and a release that is not counted says so out loud (throttled),
// because a run on such a store is not bounded.
func TestACapabilityCheckReleaseTheStoreCannotCountStillReleasesTheRun(t *testing.T) {
	fixture := func(t *testing.T, wrap func(*mockStore) (engine.WorkflowStore, func() int)) (*Worker, *[]releaseRecord, *syncBuffer, func() int) {
		t.Helper()
		var plainReleases []releaseRecord
		ms := &mockStore{releaseWorkflowFn: func(_ context.Context, id, workerID string, gen int64, next time.Time) error {
			plainReleases = append(plainReleases, releaseRecord{id, workerID, gen, next})
			return nil
		}}
		st, counts := wrap(ms)
		w := newTestWorker(ms)
		w.store = st // the wrapper is the store the worker releases through
		w.unservableBackoff = 30 * time.Second
		logs := &syncBuffer{}
		w.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		return w, &plainReleases, logs, counts
	}
	logLevelOf := func(logs *syncBuffer, needle string) []string {
		var levels []string
		for _, l := range strings.Split(logs.String(), "\n") {
			if strings.Contains(l, needle) {
				for _, lv := range []string{"level=WARN", "level=DEBUG", "level=ERROR", "level=INFO"} {
					if strings.Contains(l, lv) {
						levels = append(levels, strings.TrimPrefix(lv, "level="))
					}
				}
			}
		}
		return levels
	}

	t.Run("unsupported", func(t *testing.T) {
		var m *capabilityCheckMock
		w, releases, logs, _ := fixture(t, func(ms *mockStore) (engine.WorkflowStore, func() int) {
			m = &capabilityCheckMock{mockStore: ms, release: engine.ErrCapabilityCheckCounterUnsupported}
			return m, func() int { return m.countCalls }
		})
		before := time.Now()
		w.releaseForAnotherWorker(unservableRun(), "missing capability", "capability_check")
		if len(*releases) != 1 {
			t.Fatalf("ReleaseWorkflow was called %d times, want exactly 1: a run on a store that cannot count must still be released, not left claimed", len(*releases))
		}
		if got := (*releases)[0]; got.generation != 3 || got.workerID != w.id || got.nextWakeAt.Before(before.Add(30*time.Second-time.Second)) {
			t.Errorf("the fallback release was %+v, want the same fence and now + the configured 30 s backoff", got)
		}
		if got := logLevelOf(logs, "could not be counted"); len(got) != 1 || got[0] != "WARN" {
			t.Fatalf("the uncounted release logged at %v, want one WARN\n%s", got, logs.String())
		}
		w.releaseForAnotherWorker(unservableRun(), "missing capability", "capability_check")
		if got := logLevelOf(logs, "could not be counted"); len(got) != 2 || got[1] != "DEBUG" {
			t.Fatalf("a second uncounted release inside the throttle window logged at %v, want WARN then DEBUG", got)
		}
	})

	t.Run("no_interface", func(t *testing.T) {
		w, releases, logs, _ := fixture(t, func(ms *mockStore) (engine.WorkflowStore, func() int) { return ms, func() int { return 0 } })
		w.releaseForAnotherWorker(unservableRun(), "missing capability", "capability_check")
		if len(*releases) != 1 {
			t.Fatalf("ReleaseWorkflow was called %d times, want 1 on a store with no counter at all", len(*releases))
		}
		if got := logLevelOf(logs, "could not be counted"); len(got) != 1 || got[0] != "WARN" {
			t.Fatalf("logged at %v, want one WARN", got)
		}
	})

	t.Run("counted", func(t *testing.T) {
		var m *capabilityCheckMock
		w, releases, _, _ := fixture(t, func(ms *mockStore) (engine.WorkflowStore, func() int) {
			m = &capabilityCheckMock{mockStore: ms}
			return m, func() int { return m.countCalls }
		})
		w.releaseForAnotherWorker(unservableRun(), "missing capability", "capability_check")
		if m.countCalls != 1 || len(*releases) != 0 {
			t.Fatalf("counted release: ReleaseForCapabilityCheck %d time(s), ReleaseWorkflow %d, want 1 and 0 (no double release)", m.countCalls, len(*releases))
		}
	})

	t.Run("fence_lost", func(t *testing.T) {
		var m *capabilityCheckMock
		w, releases, logs, _ := fixture(t, func(ms *mockStore) (engine.WorkflowStore, func() int) {
			m = &capabilityCheckMock{mockStore: ms, release: engine.ErrFenceLost}
			return m, func() int { return m.countCalls }
		})
		w.releaseForAnotherWorker(unservableRun(), "missing capability", "capability_check")
		if len(*releases) != 0 {
			t.Fatalf("a lost fence triggered %d plain release(s), want 0: the run belongs to another worker now", len(*releases))
		}
		if !strings.Contains(logs.String(), "fence already lost") {
			t.Errorf("the lost fence was not logged:\n%s", logs.String())
		}
	})

	t.Run("store_error", func(t *testing.T) {
		var m *capabilityCheckMock
		w, releases, logs, _ := fixture(t, func(ms *mockStore) (engine.WorkflowStore, func() int) {
			m = &capabilityCheckMock{mockStore: ms, release: errors.New("connection refused")}
			return m, func() int { return m.countCalls }
		})
		w.releaseForAnotherWorker(unservableRun(), "missing capability", "capability_check")
		if len(*releases) != 0 {
			t.Fatalf("a store error triggered %d plain release(s), want 0", len(*releases))
		}
		if !strings.Contains(logs.String(), "stays claimed until its lease expires") {
			t.Errorf("the failed release was not reported:\n%s", logs.String())
		}
	})
}
