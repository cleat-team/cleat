package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

type sweepRecordingStore struct {
	*policyRetentionProbe
	records    map[string]engine.RetentionSweepRecord
	counts     map[string]engine.RetentionSweepCounts
	failRecord string
	failCounts bool
}

func newSweepRecordingStore() *sweepRecordingStore {
	return &sweepRecordingStore{policyRetentionProbe: newPolicyProbe(), records: map[string]engine.RetentionSweepRecord{}, counts: map[string]engine.RetentionSweepCounts{}}
}
func (s *sweepRecordingStore) RecordRetentionSweep(_ context.Context, r engine.RetentionSweepRecord) error {
	if s.failRecord == r.Arm {
		return errors.New("record unavailable")
	}
	s.records[r.Arm] = r
	return nil
}
func (s *sweepRecordingStore) RecordRetentionSweepCounts(_ context.Context, c engine.RetentionSweepCounts) error {
	if s.failCounts {
		return errors.New("counts unavailable")
	}
	s.counts[c.Arm] = c
	return nil
}
func recordingWorker(t *testing.T, own, other *sweepRecordingStore) *Worker {
	t.Helper()
	w := newRetentionWorker(own.ownRetention, &perTenantFactory{stores: map[string]engine.WorkflowStore{tenantOther: other}})
	w.store = own
	t.Cleanup(w.cancel)
	return w
}
func TestRetentionSweepRecordsOwnAndOtherCutoffs(t *testing.T) {
	own, other := newSweepRecordingStore(), newSweepRecordingStore()
	own.policy, other.policy = policyAll(12), policyAll(7)
	at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	w := recordingWorker(t, own, other)
	w.runRetentionSweepAt(at, 30, 30, 30)
	for _, tc := range []struct {
		s    *sweepRecordingStore
		days int
	}{{own, 12}, {other, 7}} {
		for _, arm := range []string{"events", "completed", "dead_lettered"} {
			r, ok := tc.s.records[arm]
			if !ok || !r.Cutoff.Equal(at.AddDate(0, 0, -tc.days)) {
				t.Fatalf("%s record %v want %d days", arm, r, tc.days)
			}
			if _, ok := tc.s.counts[arm]; !ok {
				t.Fatalf("%s missing counts", arm)
			}
		}
	}
}
func TestRetentionRecordPrecedesPartialArmFailure(t *testing.T) {
	for _, otherTenant := range []bool{false, true} {
		t.Run(map[bool]string{false: "own", true: "other"}[otherTenant], func(t *testing.T) {
			own, other := newSweepRecordingStore(), newSweepRecordingStore()
			target := own
			if otherTenant {
				target = other
			}
			target.mockStore.deleteExpiredEventsFn = func(_ context.Context, cutoff time.Time) (int64, error) {
				r, ok := target.records["events"]
				if !ok || r.Cutoff.Before(cutoff) {
					t.Fatal("first batch committed without its cutoff record")
				}
				return 5, errors.New("second batch failed")
			}
			w := recordingWorker(t, own, other)
			w.runRetentionSweepAt(time.Now(), 30, 0, 0)
			if _, ok := target.records["events"]; !ok {
				t.Fatal("partial deletion lost cutoff")
			}
			if _, ok := target.counts["events"]; ok {
				t.Fatal("partial arm recorded complete counts")
			}
		})
	}
}
func TestRetentionRecordFailureStopsOnlyThatArm(t *testing.T) {
	own, other := newSweepRecordingStore(), newSweepRecordingStore()
	own.failRecord, other.failRecord = "events", "events"
	w := recordingWorker(t, own, other)
	w.runRetentionSweepAt(time.Now(), 30, 30, 30)
	for _, s := range []*sweepRecordingStore{own, other} {
		if len(s.asked("events")) != 0 || len(s.asked("compaction")) != 0 {
			t.Fatal("unrecorded events arm deleted")
		}
		if len(s.asked("completed")) != 1 || len(s.asked("dead_lettered")) != 1 {
			t.Fatal("record failure stopped unrelated arms or tenants")
		}
	}
}
func TestRetentionManualPreviewAndOffRecords(t *testing.T) {
	own, other := newSweepRecordingStore(), newSweepRecordingStore()
	w := recordingWorker(t, own, other)
	w.runRetentionSweepAt(time.Now(), 0, 0, 0)
	if len(own.records) != 0 || len(other.records) != 0 {
		t.Fatal("off arm wrote a record")
	}
	w.previewRetentionSweepWindow(30, 30, 30, time.Hour)
	if len(own.records) != 0 {
		t.Fatal("preview wrote a record")
	}
	res := w.runRetentionSweepWindow(30, 30, 30, time.Hour)
	if len(res.Errors) != 0 {
		t.Fatal(res.Errors)
	}
	for _, arm := range []string{"events", "completed", "dead_lettered"} {
		r, ok := own.records[arm]
		if !ok {
			t.Fatalf("manual %s has no record", arm)
		}
		if !r.Cutoff.Equal(r.SweptAt.Add(-time.Hour)) {
			t.Fatal("manual override not recorded")
		}
		if _, ok := own.counts[arm]; !ok {
			t.Fatal("manual counts absent")
		}
	}
}
func TestRetentionManualRecordFailureStopsTheEventsPair(t *testing.T) {
	own, other := newSweepRecordingStore(), newSweepRecordingStore()
	own.failRecord = "events"
	w := recordingWorker(t, own, other)
	res := w.runRetentionSweepWindow(30, 30, 30, time.Hour)
	if len(res.Errors) != 1 {
		t.Fatalf("want record failure: %v", res.Errors)
	}
	if len(own.asked("events")) != 0 || len(own.asked("compaction")) != 0 {
		t.Fatal("manual sweep deleted without record")
	}
	if len(own.asked("completed")) != 1 || len(own.asked("dead_lettered")) != 1 {
		t.Fatal("manual record failure stopped unrelated arms")
	}
}

func TestRetentionCountsFailureIsBestEffort(t *testing.T) {
	own, other := newSweepRecordingStore(), newSweepRecordingStore()
	own.failCounts = true
	w := recordingWorker(t, own, other)
	w.runRetentionSweepAt(time.Now(), 30, 30, 30)
	if res := w.runRetentionSweepWindow(30, 30, 30, time.Hour); len(res.Errors) != 0 {
		t.Fatalf("best-effort counts failed the sweep: %v", res.Errors)
	}
	if len(own.records) != 3 || len(other.records) != 3 {
		t.Fatal("count error stopped sweep")
	}
	if len(own.counts) != 0 {
		t.Fatal("expected absent counts")
	}
}
