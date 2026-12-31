package engine

// cleat#4101 audit rows: resolve_promise, reject_promise, await_promise_ms, list_crons (reply_to_signal is resolve_promise behind an
// empty-id check in the Python SDK, so it has no host function of its own).
//
// The cleat#4079 audit probed these four with a test engine that had no store behind it, or with a stub store whose settlements returned nil
// (recordingUpdateStore, a_defer_segment_body_does_not_change_durable_state_test.go), so "the guest continued" and "the store was left alone"
// read the same. Each row is measured here against a real store, in two cases, the second of which is what gives the first its meaning: an
// ordinary session shows this probe CAN see the effect, so "no effect" for the segment body cannot be the probe failing to see one. The row
// the effect would change is seeded and read back as a precondition before the call, because a read of an empty table cannot fail.
//
// THE FOUR ROWS DO NOT ALL WANT THE SAME ANSWER:
//
//	resolve_promise, reject_promise   a segment body must NOT settle a promise (cleat#4079 part 3): it is an effect another run may be waiting on.
//	                                  Refused by the dispatcher default (no Refuse field), which stops before anything is recorded.
//	await_promise                     Refuse: neverRefuse (promises.go). It answers in a segment body, writes no promise row, and records one event: a first-read `promise_resolved`/`promise_rejected` if the promise is settled, an `await_promise` if it is pending (and suspends).
//	list_crons                        Refuse: neverRefuse (schedules.go). It lists in a segment body, writes no schedule row, and records one `list_crons` event (which FinalizeDeferPhase persists).
//
// The last two are pinned as MEASURED behaviour, not as a decision that they should answer: whether they should be refused is a separate
// question with a cost (every SDK would have to check bit 31 after them), and a test that failed on the answer would be a decision made here.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type promiseAuditCase struct {
	name      string
	inSegment bool
}

var promiseAuditCases = []promiseAuditCase{{"ordinary session", false}, {"defer segment body", true}}

// auditPromise creates a promise on the real store and reads it back, so the probe is known to be looking at a row that exists.
func auditPromise(t *testing.T, ps PromiseStore, workflowID, promiseID string) {
	t.Helper()
	ctx := context.Background()
	if err := ps.CreatePromise(ctx, workflowID, "audit", promiseID); err != nil {
		t.Fatalf("UNMEASURED: CreatePromise(%s): %v", promiseID, err)
	}
	status, _, _, err := ps.GetPromise(ctx, workflowID, promiseID)
	if err != nil {
		t.Fatalf("UNMEASURED: the seeded promise %q cannot be read back: %v", promiseID, err)
	}
	if status != "pending" {
		t.Fatalf("UNMEASURED: the seeded promise %q reads %q, want pending, so a settlement below would not be distinguishable from the seed", promiseID, status)
	}
}

func eventsOfType(s *execSession, want EventType) []EventRecord {
	var out []EventRecord
	for _, e := range s.history {
		if e.EventType == want {
			out = append(out, e)
		}
	}
	return out
}

func promiseStoreOf(t *testing.T, store WorkflowStore) PromiseStore {
	t.Helper()
	ps, ok := store.(PromiseStore)
	if !ok {
		t.Fatalf("UNMEASURED: %T is not a PromiseStore", store)
	}
	return ps
}

func TestADeferSegmentBodyDoesNotResolveAPromise(t *testing.T) {
	for _, backend := range registeredBackends {
		for _, c := range promiseAuditCases {
			t.Run(backend.Name()+"/"+c.name, func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				setupTestData(t, store)
				ps := promiseStoreOf(t, store)
				ctx := context.Background()
				id := auditRun(t, store, "audit-resolve-promise")
				pid := "audit-resolve-" + backend.Name() + "-" + strings.ReplaceAll(c.name, " ", "-")
				auditPromise(t, ps, id, pid)

				s := bodyOfADeferSegment([]EngineOption{WithPromiseStore(ps)}, c.inSegment, id)
				got := s.ResolvePromise(ctx, nil, pid, `"audit-value"`)

				status, result, _, err := ps.GetPromise(ctx, id, pid)
				if err != nil {
					t.Fatalf("UNMEASURED: GetPromise after the call: %v", err)
				}
				events := eventsOfType(s, EventTypePromiseResolved)

				if !c.inSegment {
					if got != 0 || status != "resolved" || result != `"audit-value"` || len(events) != 1 {
						t.Fatalf("control: an ordinary resolve_promise returned %#x, row reads %q/%q, %d event(s), so this probe cannot see a settlement",
							got, status, result, len(events))
					}
					if events[0].Service != PromiseEventService || events[0].Op != PromiseOpResolve || events[0].PromiseID != pid {
						t.Errorf("control: the event is %s/%s for %q, want %s/%s for %q", events[0].Service, events[0].Op, events[0].PromiseID,
							PromiseEventService, PromiseOpResolve, pid)
					}
					return
				}
				if status != "pending" {
					t.Errorf("a defer segment's body resolved a promise: the row reads %q (returned %#x).\n\n"+
						"Another run may be waiting on it, and a segment exists to run cleanup, not to make new calls.", status, got)
				}
				if len(events) != 0 {
					t.Errorf("a refused resolve_promise left %d promise_resolved event(s); finalize persists them", len(events))
				}
				if got != callSuspendSentinel {
					t.Errorf("returned %#x, want the stop sentinel %#x", got, callSuspendSentinel)
				}
			})
		}
	}
}

func TestADeferSegmentBodyDoesNotRejectAPromise(t *testing.T) {
	for _, backend := range registeredBackends {
		for _, c := range promiseAuditCases {
			t.Run(backend.Name()+"/"+c.name, func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				setupTestData(t, store)
				ps := promiseStoreOf(t, store)
				ctx := context.Background()
				id := auditRun(t, store, "audit-reject-promise")
				pid := "audit-reject-" + backend.Name() + "-" + strings.ReplaceAll(c.name, " ", "-")
				auditPromise(t, ps, id, pid)

				s := bodyOfADeferSegment([]EngineOption{WithPromiseStore(ps)}, c.inSegment, id)
				got := s.RejectPromise(ctx, nil, pid, "audit-failure")

				status, _, errMsg, err := ps.GetPromise(ctx, id, pid)
				if err != nil {
					t.Fatalf("UNMEASURED: GetPromise after the call: %v", err)
				}
				events := eventsOfType(s, EventTypePromiseRejected)

				if !c.inSegment {
					if got != 0 || status != "rejected" || errMsg != "audit-failure" || len(events) != 1 {
						t.Fatalf("control: an ordinary reject_promise returned %#x, row reads %q/%q, %d event(s), so this probe cannot see a settlement",
							got, status, errMsg, len(events))
					}
					if events[0].Service != PromiseEventService || events[0].Op != PromiseOpReject || events[0].PromiseID != pid {
						t.Errorf("control: the event is %s/%s for %q, want %s/%s for %q", events[0].Service, events[0].Op, events[0].PromiseID,
							PromiseEventService, PromiseOpReject, pid)
					}
					return
				}
				if status != "pending" {
					t.Errorf("a defer segment's body rejected a promise: the row reads %q (returned %#x).", status, got)
				}
				if len(events) != 0 {
					t.Errorf("a refused reject_promise left %d promise_rejected event(s); finalize persists them", len(events))
				}
				if got != callSuspendSentinel {
					t.Errorf("returned %#x, want the stop sentinel %#x", got, callSuspendSentinel)
				}
			})
		}
	}
}

// await_promise_ms on a promise that is already settled. Both cases must read it: Refuse is neverRefuse. The row is not changed by either.
func TestADeferSegmentBodyAwaitOfASettledPromiseReadsItAndWritesNoRow(t *testing.T) {
	for _, backend := range registeredBackends {
		for _, c := range promiseAuditCases {
			t.Run(backend.Name()+"/"+c.name, func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				setupTestData(t, store)
				ps := promiseStoreOf(t, store)
				ctx := context.Background()
				id := auditRun(t, store, "audit-await-settled")
				pid := "audit-await-settled-" + backend.Name() + "-" + strings.ReplaceAll(c.name, " ", "-")
				auditPromise(t, ps, id, pid)
				if err := ps.ResolvePromise(ctx, pid, `"seeded"`); err != nil {
					t.Fatalf("UNMEASURED: seeding the settlement: %v", err)
				}
				seedStatus, seedResult, _, err := ps.GetPromise(ctx, id, pid)
				if err != nil || seedStatus == "pending" {
					t.Fatalf("UNMEASURED: the seeded settlement reads %q (err %v)", seedStatus, err)
				}

				s := bodyOfADeferSegment([]EngineOption{WithPromiseStore(ps)}, c.inSegment, id)
				rb, rctx := newResponseBuf(ctx)
				got := s.AwaitPromise(rctx, nil, pid, 60000, 0, hostCallResponseLimit())

				status, result, _, err := ps.GetPromise(ctx, id, pid)
				if err != nil {
					t.Fatalf("UNMEASURED: GetPromise after the call: %v", err)
				}
				if status != seedStatus || result != seedResult {
					t.Errorf("the await changed the row: %q/%q -> %q/%q", seedStatus, seedResult, status, result)
				}
				if got&callSuspendSentinel != 0 {
					t.Errorf("%s: await of a settled promise returned the stop word %#x", c.name, got)
				}
				if string(rb.bytes()) != `"seeded"` {
					t.Errorf("%s: await read %q, want %q", c.name, rb.bytes(), `"seeded"`)
				}
				events := eventsOfType(s, EventTypePromiseResolved)
				if len(events) != 1 || !events[0].FirstRead {
					t.Errorf("%s: %d promise_resolved event(s) (first_read=%v), want one first-read record", c.name, len(events), len(events) == 1 && events[0].FirstRead)
				}
			})
		}
	}
}

// await_promise_ms on a promise that is still pending: it suspends in both cases, and records the await. A segment body that parks is
// the measured behaviour (Refuse: neverRefuse); the row is untouched.
func TestADeferSegmentBodyAwaitOfAPendingPromiseSuspendsAndWritesNoRow(t *testing.T) {
	for _, backend := range registeredBackends {
		for _, c := range promiseAuditCases {
			t.Run(backend.Name()+"/"+c.name, func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				setupTestData(t, store)
				ps := promiseStoreOf(t, store)
				ctx := context.Background()
				id := auditRun(t, store, "audit-await-pending")
				pid := "audit-await-pending-" + backend.Name() + "-" + strings.ReplaceAll(c.name, " ", "-")
				auditPromise(t, ps, id, pid)

				s := bodyOfADeferSegment([]EngineOption{WithPromiseStore(ps)}, c.inSegment, id)
				_, rctx := newResponseBuf(ctx)
				got := s.AwaitPromise(rctx, nil, pid, 60000, 0, hostCallResponseLimit())

				status, _, _, err := ps.GetPromise(ctx, id, pid)
				if err != nil {
					t.Fatalf("UNMEASURED: GetPromise after the call: %v", err)
				}
				if status != "pending" {
					t.Errorf("%s: the await changed the row to %q", c.name, status)
				}
				if got&callSuspendSentinel == 0 {
					t.Errorf("%s: await of a pending promise returned %#x, want the suspension word", c.name, got)
				}
				if n := len(eventsOfType(s, EventTypeAwaitPromise)); n != 1 {
					t.Errorf("%s: %d await_promise event(s), want 1", c.name, n)
				}
			})
		}
	}
}

func TestADeferSegmentBodyListCronsAnswersAndDeletesNothing(t *testing.T) {
	for _, backend := range registeredBackends {
		for _, c := range promiseAuditCases {
			t.Run(backend.Name()+"/"+c.name, func(t *testing.T) {
				store, teardown := backend.Setup(t)
				defer teardown()
				setupTestData(t, store)
				ctx := context.Background()
				id := auditRun(t, store, "audit-list-crons")
				name := "audit-list-" + strings.ReplaceAll(c.name, " ", "-")
				if err := store.CreateSchedule(ctx, Schedule{
					Name: name, DefName: "test-workflow", CronExpression: "* * * * *",
					Input: json.RawMessage(`{}`), NextRunAt: time.Now().Add(time.Hour),
				}); err != nil {
					t.Fatalf("CreateSchedule: %v", err)
				}
				if !scheduleStillThere(t, store, name) {
					t.Fatalf("UNMEASURED: the seeded schedule %q is not in the store", name)
				}

				s := bodyOfADeferSegment([]EngineOption{WithWorkflowStore(store)}, c.inSegment, id)
				rb, rctx := newResponseBuf(ctx)
				got := s.ListCrons(rctx, nil, 0, hostCallResponseLimit())

				if got&callSuspendSentinel != 0 {
					t.Errorf("%s: list_crons returned the stop word %#x", c.name, got)
				}
				var views []struct {
					ScheduleID string `json:"schedule_id"`
				}
				if err := json.Unmarshal(rb.bytes(), &views); err != nil {
					t.Fatalf("%s: the answer %q is not a JSON array: %v", c.name, rb.bytes(), err)
				}
				found := false
				for _, v := range views {
					found = found || v.ScheduleID == name
				}
				if !found {
					t.Errorf("%s: the answer %s does not list the seeded schedule %q (the control must, so the probe can see it)", c.name, rb.bytes(), name)
				}
				if n := len(eventsOfType(s, EventTypeListCrons)); n != 1 {
					t.Errorf("%s: %d list_crons event(s), want 1", c.name, n)
				}
				if !scheduleStillThere(t, store, name) {
					t.Errorf("%s: the schedule is gone after a list", c.name)
				}
			})
		}
	}
}
