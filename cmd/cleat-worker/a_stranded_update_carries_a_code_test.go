package main

// cleat#4551: both refusals of an update to a finished run carry a stable code
// and the run's terminal status. The 409 at admission is covered in
// terminal_update_test.go. This file covers the other refusal: an update still
// pending when its run finishes is rejected by failStrandedUpdates, and a
// promise's rejection is one string (PromiseInfo.ErrorMsg), so the code is a
// documented prefix of it.
//
// What each test asserts is read through GET /api/workflows/<id>/promises, as a
// client reads it, never from a value the mock recorded.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// strandedUpdateStore is a mockStore that keeps update requests and promises in
// memory. It takes no lock: every call is made from one goroutine.
type strandedUpdateStore struct {
	*mockStore
	status   string
	requests []engine.UpdateRequestInfo
	done     map[string]string // request id -> errMsg given to CompleteUpdateRequest
	promises []engine.PromiseInfo
}

func newStrandedUpdateStore(status string) *strandedUpdateStore {
	ss := &strandedUpdateStore{mockStore: &mockStore{}, status: status, done: map[string]string{}}
	ms := ss.mockStore
	ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
		return &engine.WorkflowInstance{ID: id, Status: ss.status}, nil
	}
	ms.createUpdateRequestFn = func(_ context.Context, id, name, _, promiseID string) error {
		ss.requests = append(ss.requests, engine.UpdateRequestInfo{
			WorkflowID: id, RequestID: fmt.Sprintf("ureq-%d", len(ss.requests)+1),
			UpdateName: name, PromiseID: promiseID,
		})
		return nil
	}
	ms.createPromiseFn = func(_ context.Context, _, name, promiseID string) error {
		ss.promises = append(ss.promises, engine.PromiseInfo{PromiseID: promiseID, PromiseName: name, Status: "pending"})
		return nil
	}
	ms.getPendingUpdateRequestsFn = func(_ context.Context, _ string) ([]engine.UpdateRequestInfo, error) {
		var out []engine.UpdateRequestInfo
		for _, r := range ss.requests {
			if _, ok := ss.done[r.RequestID]; !ok {
				out = append(out, r)
			}
		}
		return out, nil
	}
	ms.completeUpdateRequestFn = func(_ context.Context, _, requestID, _, errMsg string) error {
		ss.done[requestID] = errMsg
		return nil
	}
	ms.rejectPromiseFn = func(_ context.Context, promiseID, errMsg string) error {
		for i := range ss.promises {
			if ss.promises[i].PromiseID == promiseID {
				ss.promises[i].Status = "rejected"
				ss.promises[i].ErrorMsg = errMsg
				return nil
			}
		}
		return fmt.Errorf("promise %s not found", promiseID)
	}
	ms.listPromisesFn = func(_ context.Context, _ string) ([]engine.PromiseInfo, error) {
		return append([]engine.PromiseInfo(nil), ss.promises...), nil
	}
	return ss
}

// readPromise reads one promise the way a client does: over the promises route.
func readPromise(t *testing.T, ss *strandedUpdateStore, promiseID string) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	newTestAPIServer(ss.mockStore).handleWorkflows(rec, httptest.NewRequest(http.MethodGet,
		"/api/workflows/wf-1/promises", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /api/workflows/wf-1/promises answered %d: %s", rec.Code, rec.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("the promises body is not a JSON list of objects: %v: %s", err, rec.Body.String())
	}
	for _, p := range list {
		if p["promise_id"] == promiseID {
			return p
		}
	}
	t.Fatalf("promise %q is not in the promises route's reply: %s", promiseID, rec.Body.String())
	return nil
}

var strandedReason = regexp.MustCompile(`^update_stranded status=([a-z_]+): (.*)$`)

func TestAStrandedUpdatesPromiseCarriesACodeAndTheTerminalStatus(t *testing.T) {
	for _, status := range []string{"done", "failed", "dead_lettered", "terminated", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			ss := newStrandedUpdateStore(status)
			ss.requests = []engine.UpdateRequestInfo{{WorkflowID: "wf-1", RequestID: "ureq-1", UpdateName: "bump", PromiseID: "prom-1"}}
			if err := ss.CreatePromise(context.Background(), "wf-1", "update:bump", "prom-1"); err != nil {
				t.Fatal(err)
			}

			newTestWorker(ss.mockStore).failStrandedUpdates(&engine.WorkflowInstance{ID: "wf-1"}, status)

			p := readPromise(t, ss, "prom-1")
			if p["status"] != "rejected" {
				t.Fatalf("promise status = %v, want rejected: %v", p["status"], p)
			}
			msg, _ := p["error_msg"].(string)
			m := strandedReason.FindStringSubmatch(msg)
			if m == nil {
				t.Fatalf("error_msg %q does not match %s", msg, strandedReason)
			}
			if m[1] != status {
				t.Errorf("status in the prefix = %q, want %q", m[1], status)
			}
			wantProse := fmt.Sprintf("workflow wf-1 reached terminal status %q with this update still pending, so it can never be handled", status)
			if m[2] != wantProse {
				t.Errorf("prose after the prefix = %q, want %q (unchanged by cleat#4551)", m[2], wantProse)
			}
			if got := ss.done["ureq-1"]; got != msg {
				t.Errorf("CompleteUpdateRequest got %q, want the same string as the promise: %q", got, msg)
			}
		})
	}
}

// This models ordering (a) of the race the comment above handleWorkflowUpdate's
// refusal describes: the run finishes after the promise exists, so the sweep
// finds both rows. READ: in ordering (a'), the sweep running between the insert
// and CreatePromise, the promise created afterwards stays pending; in ordering
// (b), the insert after the sweep, failStrandedUpdates does not collect the
// request, and a redrive's outcome is UNMEASURED. Neither is pinned here,
// because a test would pin the defect as behaviour. It is a model of the
// interleaving on a mock, not a timed race on a real store.
func TestAnUpdateWhoseRunFinishesAfterItsPromiseIsCreatedIsRejectedWithTheStrandedCode(t *testing.T) {
	ss := newStrandedUpdateStore("running")
	w := newTestWorker(ss.mockStore)
	record := ss.mockStore.createPromiseFn
	ss.mockStore.createPromiseFn = func(ctx context.Context, wfID, name, promiseID string) error {
		if err := record(ctx, wfID, name, promiseID); err != nil {
			return err
		}
		ss.status = "done"
		w.failStrandedUpdates(&engine.WorkflowInstance{ID: wfID}, "done")
		return nil
	}

	type result struct {
		code int
		body string
	}
	ch := make(chan result, 1)
	go func() {
		rec := httptest.NewRecorder()
		newTestAPIServer(ss.mockStore).handleWorkflows(rec, httptest.NewRequest(http.MethodPost,
			"/api/workflows/wf-1/update/bump", strings.NewReader(`{"by":1}`)))
		ch <- result{rec.Code, rec.Body.String()}
	}()
	var res result
	select {
	case res = <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("waiting for POST /api/workflows/wf-1/update/bump to return, with failStrandedUpdates nested inside CreatePromise")
	}
	if res.code != 202 {
		t.Fatalf("the update answered %d, want 202: %s", res.code, res.body)
	}
	var accepted map[string]string
	if err := json.Unmarshal([]byte(res.body), &accepted); err != nil || accepted["promise_id"] == "" {
		t.Fatalf("no promise_id in the 202 body: %v: %s", err, res.body)
	}
	p := readPromise(t, ss, accepted["promise_id"])
	msg, _ := p["error_msg"].(string)
	if p["status"] != "rejected" || !strings.HasPrefix(msg, "update_stranded status=done: ") {
		t.Errorf("promise = %v, want rejected with an error_msg starting %q", p, "update_stranded status=done: ")
	}
}

// TestBothUpdateRefusalsKeepTheTextAnApplicationMatches pins only the two
// substrings cleat#4551 says an application matches, so it survives a change
// elsewhere in the messages and fails on those two alone.
func TestBothUpdateRefusalsKeepTheTextAnApplicationMatches(t *testing.T) {
	ss := newStrandedUpdateStore("done")
	rec := httptest.NewRecorder()
	newTestAPIServer(ss.mockStore).handleWorkflows(rec, httptest.NewRequest(http.MethodPost,
		"/api/workflows/wf-1/update/bump", strings.NewReader(`{"by":1}`)))
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "cannot accept updates") {
		t.Errorf("refusal 1 (%d) must still contain %q (cleat#4551): %s", rec.Code, "cannot accept updates", rec.Body.String())
	}

	ss.requests = []engine.UpdateRequestInfo{{WorkflowID: "wf-1", RequestID: "ureq-1", UpdateName: "bump", PromiseID: "prom-1"}}
	_ = ss.CreatePromise(context.Background(), "wf-1", "update:bump", "prom-1")
	newTestWorker(ss.mockStore).failStrandedUpdates(&engine.WorkflowInstance{ID: "wf-1"}, "done")
	msg, _ := readPromise(t, ss, "prom-1")["error_msg"].(string)
	if !strings.Contains(msg, "reached terminal status") {
		t.Errorf("refusal 2's error_msg %q must still contain %q (cleat#4551)", msg, "reached terminal status")
	}
}
