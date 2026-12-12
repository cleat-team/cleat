package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4526. Returning an already-serialised value double-encoded the run result: `GET /api/workflows/:id`
// answered `"result": "\"{\\\"status\\\": ...}\""` where the object's own text belongs, so the guest's document
// decoded to a STRING instead of to the object.
//
// `result` in that response is a JSON string carrying the guest's document text (engine.WorkflowInstance.Result
// is a string). Reading the document is therefore one decode of that text, and what the text decodes to is what is
// under test. A Go entry point's `string` result IS the result document: the generated entry hands it to completion
// unchanged. This builds testdata/returnsobject with `cleat build`, runs both of its entries through the real
// executeWorkflow on PostgreSQL, and reads the result back the way a client does, through the HTTP handler.
//
//   - ReturnsObject returns JSON text once: the document decodes to the object.
//   - ReturnsReencoded passes that text through json.Marshal again: it decodes to a STRING. That row is what
//     the quick start's warning is about, and it is here so the object row cannot pass for the wrong reason
//     (a result path that stringified everything would turn the first row red and the second green).
func TestAReturnedObjectIsStoredOnceOnARealWorker(t *testing.T) {
	requireShutdownTestDB(t)
	ctx := context.Background()
	db := testutil.SuiteTestDB(t, "cleat_worker")
	store := engine.NewPostgresStore(db)

	wasmBytes := buildTestdataFixture(t, "returnsobject")
	meta, err := wasm.ReadMetadata(wasmBytes)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	defName := fmt.Sprintf("returnsobject-%d", time.Now().UnixNano())
	if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: defName, Version: meta.WorkflowVersion, WASMBytes: wasmBytes,
		ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}

	for _, c := range []struct {
		entry   string
		wantObj bool
	}{
		{"ReturnsObject", true},
		{"ReturnsReencoded", false},
	} {
		t.Run(c.entry, func(t *testing.T) {
			wfID := fmt.Sprintf("%s-%s-%d", defName, c.entry, time.Now().UnixNano())
			input, _ := json.Marshal(map[string]string{"__entry_point": c.entry})
			if _, _, err := store.StartNewRun(ctx, wfID, defName, meta.WorkflowVersion,
				input, "", engine.DefaultTenantUUID, 0); err != nil {
				t.Fatalf("StartNewRun: %v", err)
			}
			logs := &syncBuffer{}
			w := newRealDeferPhaseWorker(t, db, store, logs)
			runExecuteWorkflow(w, claimOne(t, ctx, store, w.id, wfID))

			// What a client sees: the HTTP handler over the real store.
			api := &apiServer{store: store, worker: w, maxBodySize: 1 << 20, factory: &fakeStoreFactory{fallback: store}}
			rec := httptest.NewRecorder()
			api.handleWorkflows(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/"+wfID, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("UNMEASURED: GET returned %d: %s\nlogs:\n%s", rec.Code, rec.Body.String(), logs.String())
			}
			var body struct {
				Status string          `json:"status"`
				Result json.RawMessage `json:"result"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("UNMEASURED: GET body is not JSON: %v\n%s", err, rec.Body.String())
			}
			if body.Status != "done" {
				t.Fatalf("UNMEASURED: the run ended %q, not done, so there is no result to decode (logs:\n%s)", body.Status, logs.String())
			}

			// The response envelope carries the document as text; decode that text ONCE.
			var text string
			if err := json.Unmarshal(body.Result, &text); err != nil {
				t.Fatalf("UNMEASURED: the result field %s is not a JSON string, so the envelope is not what this reads: %v", body.Result, err)
			}
			var decoded any
			if err := json.Unmarshal([]byte(text), &decoded); err != nil {
				t.Fatalf("the document %q is not JSON: %v", text, err)
			}
			switch got := decoded.(type) {
			case map[string]any:
				if !c.wantObj {
					t.Errorf("%s decoded to an object %v, but a re-encoded document must decode to a STRING: the control is meaningless", c.entry, got)
				}
				if got["status"] != "ok" || got["n"] != float64(1) {
					t.Errorf("%s decoded to %v, want {status: ok, n: 1}", c.entry, got)
				}
			case string:
				if c.wantObj {
					t.Errorf("%s decoded to a string, not an object: %q\n(the result was encoded twice)", c.entry, got)
				}
			default:
				t.Errorf("%s decoded to %T %v, want an object or a string", c.entry, decoded, decoded)
			}
		})
	}
}
