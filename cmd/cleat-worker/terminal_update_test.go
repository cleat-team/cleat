package main

// cleat#910: an update against a workflow that has already finished is refused
// rather than accepted with a promise that cannot settle.
//
// An update is delivered at a dispatch point inside a segment. A terminal
// workflow has no future segment, so a request created after it finished can
// never be delivered -- and failStrandedUpdates does not sweep it: it runs AS a
// workflow goes terminal, so a request created afterwards is not collected by
// it. For a failed, terminated or dead_lettered run a redrive can still read the
// request (engine.IsRedrivableStatus); whether it then handles it is
// UNMEASURED (a redrive test would measure it). The caller held a 202 and a promise that nothing here settles.
//
// That is cleat#849's original complaint in residual form. The scheduling half
// was fixed; accepting a request that provably cannot be delivered was not.
//
// cleat#4551: the refusal also carries a stable code (`detail`) and the run's
// status (`status`), so a caller branches on a field and not on the text.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

func updateTestStore(status string, created *bool) *mockStore {
	return &mockStore{
		getWorkflowByIDFn: func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
			return &engine.WorkflowInstance{ID: id, Status: status}, nil
		},
		createUpdateRequestFn: func(_ context.Context, _, _, _, _ string) error {
			if created != nil {
				*created = true
			}
			return nil
		},
	}
}

func TestAnUpdateAgainstATerminalWorkflowIsRefused(t *testing.T) {
	// Every status isTerminalStatus accepts. 'terminating' is included because
	// the defer phase refuses new work.
	for _, status := range []string{"done", "failed", "terminated", "dead_lettered", "cancelled", "terminating"} {
		t.Run(status, func(t *testing.T) {
			if !isTerminalStatus(status) {
				t.Fatalf("%q is not a status isTerminalStatus refuses; the table lists one the code does not", status)
			}
			created := false
			api := newTestAPIServer(updateTestStore(status, &created))
			rec := httptest.NewRecorder()
			api.handleWorkflows(rec, httptest.NewRequest(http.MethodPost,
				"/api/workflows/wf-1/update/bump", strings.NewReader(`{"by":1}`)))

			if rec.Code != 409 {
				t.Errorf("an update against a %s workflow answered %d, want 409: %s\n\n"+
					"202 means a promise was created that can never settle: there is no "+
					"future segment to deliver in, and failStrandedUpdates has already "+
					"run, so nothing will ever reject it.",
					status, rec.Code, rec.Body.String())
			}
			if created {
				t.Errorf("the request was written for a %s workflow; the refusal must come "+
					"before the insert or the unsettleable promise exists anyway", status)
			}

			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("the 409 body is not a JSON object of strings: %v: %s", err, rec.Body.String())
			}
			wantErr := fmt.Sprintf("workflow is %s and cannot accept updates; it has no future segment to deliver one in", status)
			if body["error"] != wantErr {
				t.Errorf("error = %q, want %q (the prose is unchanged by cleat#4551); body: %s",
					body["error"], wantErr, rec.Body.String())
			}
			if body["detail"] != "workflow_terminal" {
				t.Errorf("detail = %q, want \"workflow_terminal\"; body: %s", body["detail"], rec.Body.String())
			}
			if body["status"] != status {
				t.Errorf("status = %q, want %q; body: %s", body["status"], status, rec.Body.String())
			}
			if len(body) != 3 {
				t.Errorf("the body has %d keys, want exactly error, detail and status: %s", len(body), rec.Body.String())
			}
		})
	}
}

// TestAnUpdateAgainstARunningWorkflowIsStillAccepted is the control, and it is
// what stops the check above from becoming "refuse everything". A running
// workflow is the entire point of the feature.
func TestAnUpdateAgainstARunningWorkflowIsStillAccepted(t *testing.T) {
	for _, status := range []string{"running", "ready"} {
		t.Run(status, func(t *testing.T) {
			api := newTestAPIServer(updateTestStore(status, nil))
			rec := httptest.NewRecorder()
			api.handleWorkflows(rec, httptest.NewRequest(http.MethodPost,
				"/api/workflows/wf-1/update/bump", strings.NewReader(`{"by":1}`)))

			if rec.Code != 202 {
				t.Errorf("an update against a %s workflow answered %d, want 202: %s",
					status, rec.Code, rec.Body.String())
			}
		})
	}
}
