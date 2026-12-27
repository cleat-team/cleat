package engine

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

// cleat#3782. The store can only wake a parent for a child that already finished if the suspension says which children it waits on: await_child names one, await_any_child its
// set, await_all_children every child still pending. These rows pin that the SuspendError carries it, and that WithChildWakeOf and childWakeDue decide as the finalize relies on.
// No database is involved: a fake child store answers, as in the_child_awaits_behave_as_recorded_before_the_dispatcher_test.go.

func childAwaitSuspension(t *testing.T, call childAwaitCall, ids []string, done map[string]bool) *SuspendError {
	t.Helper()
	eng := NewEngine(nil, &mockCaller{}, WithWorkflowID("wf-child"))
	eng.childWfStore = &mockChildStore{getChildResultFn: func(_ context.Context, id string) (ChildOutcome, error) {
		if done[id] {
			return ChildOutcome{Completed: true, Result: `{"ok":true}`}, nil
		}
		return ChildOutcome{}, nil
	}}
	s := &execSession{
		engine: eng, workflowID: "wf-child", nowMs: 1_800_000_000_000,
		deferrals: map[string]string{}, queryState: map[string]string{},
	}
	ctx := contextWithRawMemBuf(context.Background(), make([]byte, 600))
	b, _ := json.Marshal(ids)
	switch call {
	case callOfAwaitChild:
		s.AwaitChild(ctx, nil, ids[0], 0, 400)
	case callOfAwaitAllChildren:
		s.AwaitAllChildren(ctx, nil, string(b), 0, 400)
	case callOfAwaitAnyChild:
		s.AwaitAnyChild(ctx, nil, string(b), 0, 400)
	}
	return s.suspendErr
}

func TestAChildAwaitSuspensionNamesItsChildren(t *testing.T) {
	t.Run("E1 await_child names its child", func(t *testing.T) {
		se := childAwaitSuspension(t, callOfAwaitChild, []string{"c1"}, nil)
		if se == nil || !reflect.DeepEqual(se.ChildWake, ChildWake{RunIDs: []string{"c1"}}) {
			t.Fatalf("suspension = %+v, want ChildWake{[c1], false}", se)
		}
	})
	t.Run("E2 await_child on a finished child does not suspend", func(t *testing.T) {
		if se := childAwaitSuspension(t, callOfAwaitChild, []string{"c1"}, map[string]bool{"c1": true}); se != nil {
			t.Fatalf("suspended with %+v on a child that had finished", se)
		}
	})
	t.Run("E3 await_any_child names its set, sorted", func(t *testing.T) {
		se := childAwaitSuspension(t, callOfAwaitAnyChild, []string{"c2", "c1"}, nil)
		if se == nil || !reflect.DeepEqual(se.ChildWake, ChildWake{RunIDs: []string{"c1", "c2"}}) {
			t.Fatalf("suspension = %+v, want ChildWake{[c1 c2], false}", se)
		}
	})
	t.Run("E5 await_all_children names every pending child, in All mode", func(t *testing.T) {
		se := childAwaitSuspension(t, callOfAwaitAllChildren, []string{"c1", "c2", "c3"}, map[string]bool{"c1": true})
		if se == nil || !reflect.DeepEqual(se.ChildWake, ChildWake{RunIDs: []string{"c2", "c3"}, All: true}) {
			t.Fatalf("suspension = %+v, want ChildWake{[c2 c3], true}: the loop that returns at the first pending index must not hide the later ones", se)
		}
	})
	t.Run("E4 a second await_any_child wake that finds its record still names the set", func(t *testing.T) {
		eng := NewEngine(nil, &mockCaller{}, WithWorkflowID("wf-child"))
		eng.childWfStore = &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) { return ChildOutcome{}, nil }}
		ids := []string{"c1", "c2"}
		b, _ := json.Marshal(ids)
		hist := []EventRecord{{Step: 0, EventType: EventTypeAwaitAnyChild, Request: string(b)}}
		s := &execSession{
			engine: eng, workflowID: "wf-child", nowMs: 1_800_000_000_000,
			deferrals: map[string]string{}, queryState: map[string]string{},
			isReplay: true, history: hist,
		}
		s.AwaitAnyChild(contextWithRawMemBuf(context.Background(), make([]byte, 600)), nil, string(b), 0, 400)
		if s.suspendErr == nil || !reflect.DeepEqual(s.suspendErr.ChildWake, ChildWake{RunIDs: ids}) {
			t.Fatalf("suspension = %+v, want the set named on a wake that records nothing new (no-new-record branch)", s.suspendErr)
		}
	})
}

func TestWithChildWakeOfCarriesTheSetOnlyWhenTheFinalizeShouldCheckIt(t *testing.T) {
	base := context.Background()
	full := &SuspendResult{ChildWake: ChildWake{RunIDs: []string{"c1"}}}
	for _, row := range []struct {
		name string
		sr   *SuspendResult
		want bool
	}{
		{"E6 nil result", nil, false},
		{"E6 event-write failure: the backoff owns that wake", &SuspendResult{EventWriteFailure: "boom", ChildWake: full.ChildWake}, false},
		{"E6 empty set", &SuspendResult{}, false},
		{"E6 full", full, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := WithChildWakeOf(base, row.sr)
			_, got := childWakeFrom(ctx)
			if got != row.want {
				t.Fatalf("childWakeFrom ok = %v, want %v", got, row.want)
			}
			if !row.want && ctx != base {
				t.Fatalf("a refused carrier must return ctx unchanged")
			}
			if ChildWakeFired(ctx) {
				t.Fatalf("ChildWakeFired is true before any finalize ran")
			}
		})
	}
}

func TestChildWakeDue(t *testing.T) {
	any2 := ChildWake{RunIDs: []string{"a", "b"}}
	all2 := ChildWake{RunIDs: []string{"a", "b"}, All: true}
	st := func(a, b string) map[string]string {
		m := map[string]string{}
		if a != "" {
			m["a"] = a
		}
		if b != "" {
			m["b"] = b
		}
		return m
	}
	for _, row := range []struct {
		name       string
		w          ChildWake
		status     map[string]string
		superseded map[string]bool
		want       bool
	}{
		{"E7 any: one settled", any2, st("ready", "done"), nil, true},
		{"E7 any: none settled", any2, st("ready", "running"), nil, false},
		{"E7 any: a failed child is settled (the parent answers it)", any2, st("ready", "failed"), nil, true},
		{"E7 any: the settled one was superseded", any2, st("ready", "done"), map[string]bool{"b": true}, false},
		{"E7 any: the settled one is missing", any2, st("ready", ""), nil, false},
		{"E7 all: both settled", all2, st("done", "failed"), nil, true},
		{"E7 all: one unsettled", all2, st("done", "ready"), nil, false},
		{"E7 all: one superseded", all2, st("done", "done"), map[string]bool{"a": true}, false},
		{"E7 all: one missing", all2, st("done", ""), nil, false},
		{"E7 empty set", ChildWake{}, st("done", "done"), nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := childWakeDue(row.w, row.status, row.superseded); got != row.want {
				t.Fatalf("childWakeDue = %v, want %v", got, row.want)
			}
		})
	}
}
