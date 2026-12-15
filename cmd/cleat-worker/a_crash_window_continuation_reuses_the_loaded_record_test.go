package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#5050 (W2-F). The crash window of an event-cap continuation: the continue_as_new record was persisted by an earlier attempt that died before
// ContinueAsNew committed, so a re-claim replays a history that ends in it, and the segment's new events do not hold it. The worker hands ContinueAsNew
// the record it ALREADY loaded (engine.WithContinuationRecordFrom), so the successor is seeded without a second read whose failure would reach the terminal
// branch.
//
// THIS TEST CONSTRUCTS ITS PERSISTED STATE. Production never persists a record its own quota refused, and an explicit continuation never writes owed data. The
// history is hand-built (as TestARecordedContinueAsNewInADeferSegmentDoesNotStartARun builds its own) and the continue_as_new record is given owed data. It
// shows that reuse works once such a state exists; whether the event cap's own crash window reaches it is not measured here (UNMEASURED).

// loadFailsOnce makes the worker's own history load fail once with a connection-class error, as a dropped connection does.
type loadFailsOnce struct {
	engine.WorkflowStore
	armed atomic.Bool
	fired atomic.Int64
	// What each ContinueAsNew call was handed: whether the context carried the already-loaded continuation record, and whether the new events held one.
	mu    sync.Mutex
	calls []continueCall
}

type continueCall struct {
	ctxHasRecord      bool
	newEventsHaveCont bool
}

func (s *loadFailsOnce) ContinueAsNew(ctx context.Context, currentRunID, workerID string, generation int64, defName string, defVersion int, newInput json.RawMessage, newEvents []engine.EventRecord, result string, queryState map[string]string, priority int) (string, error) {
	_, has := engine.ContinuationRecordFrom(ctx)
	c := continueCall{ctxHasRecord: has}
	for _, e := range newEvents {
		if e.EventType == engine.EventTypeContinueAsNew {
			c.newEventsHaveCont = true
		}
	}
	s.mu.Lock()
	s.calls = append(s.calls, c)
	s.mu.Unlock()
	return s.WorkflowStore.ContinueAsNew(ctx, currentRunID, workerID, generation, defName, defVersion, newInput, newEvents, result, queryState, priority)
}

func (s *loadFailsOnce) LoadEventHistory(ctx context.Context, id string) ([]engine.EventRecord, error) {
	if s.armed.CompareAndSwap(true, false) {
		s.fired.Add(1)
		return nil, errors.New("read tcp 127.0.0.1:1->127.0.0.1:2: connection reset by peer")
	}
	return s.WorkflowStore.LoadEventHistory(ctx, id)
}

func TestACrashWindowContinuationSeedsExactlyOneSuccessorAfterAOneShotReadFailure(t *testing.T) {
	ctx := context.Background()
	db := testutil.SuiteTestDB(t, "cleat_worker")
	pg := engine.NewPostgresStore(db)
	store := &loadFailsOnce{WorkflowStore: pg}

	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer svc.Close()
	oldSvcURL := *benchSvcURL
	*benchSvcURL = svc.URL
	defer func() { *benchSvcURL = oldSvcURL }()

	wasmBytes := buildDeferFixture(t)
	meta, err := wasm.ReadMetadata(wasmBytes)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	const defName = "crash-window-continuation-worker"
	if err := pg.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: defName, Version: meta.WorkflowVersion, WASMBytes: wasmBytes,
		ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}

	const deadline = int64(1_900_000_000_000)
	owed, _ := json.Marshal(map[string]any{"v": 1, "waits": []map[string]any{{
		"plugin": "webhook-ingest", "function": "await_webhook", "signals": `["__evt:payment"]`,
		"input_sha256": "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
		"path_sha256":  "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		"path_len":     0, "deadline_ms": deadline,
	}}})

	successorsOf := func(t *testing.T, wfID string) []string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT id FROM workflow_leases WHERE continued_from = $1`, wfID)
		if err != nil {
			t.Fatalf("listing successors of %s: %v", wfID, err)
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		return ids
	}

	scenario := func(t *testing.T, name, owedData string, failOnce bool) (successors []string, hist []engine.EventRecord) {
		t.Helper()
		prefix := aHistoryHandBuiltToEndInARecordedContinueAsNew(t, ctx, wasmBytes, "defer_then_continue_as_new")
		prefix[len(prefix)-1].WaitDeadlinesOwed = owedData
		logs := &syncBuffer{}
		w := newRealDeferPhaseWorker(t, db, store, logs)
		w.egress = &engine.EgressGuard{AllowLoopback: true, TenantOptional: func(context.Context) bool { return true }}
		wfID := fmt.Sprintf("crash-window-%s-%d", name, time.Now().UnixNano())
		input := json.RawMessage(`{"__entry_point":"defer_then_continue_as_new"}`)
		if _, _, err := pg.StartNewRun(ctx, wfID, defName, meta.WorkflowVersion, input, "", engine.DefaultTenantUUID, 0); err != nil {
			t.Fatalf("StartNewRun: %v", err)
		}
		if err := pg.AppendEventHistoryBatch(ctx, wfID, prefix); err != nil {
			t.Fatalf("AppendEventHistoryBatch: %v", err)
		}
		t.Cleanup(func() {
			for _, id := range successorsOf(t, wfID) {
				_ = pg.TerminateWorkflow(ctx, id, "ended by the test that started it")
			}
		})
		if failOnce {
			store.armed.Store(true)
			claimed := claimOne(t, ctx, store, w.id, wfID)
			runExecuteWorkflow(w, claimed)
			if store.fired.Load() == 0 {
				t.Fatalf("PRECONDITION FAILED: the one-shot history read failure never fired (logs:\n%s)", logs.String())
			}
			if n := len(successorsOf(t, wfID)); n != 0 || statusOf(t, ctx, store, wfID) == "failed" {
				t.Fatalf("a transient read failure produced %d successor(s) and status %q: it must release the run, not continue or fail it (logs:\n%s)", n, statusOf(t, ctx, store, wfID), logs.String())
			}
		}
		claimed := claimOne(t, ctx, store, w.id, wfID)
		runExecuteWorkflow(w, claimed)
		successors = successorsOf(t, wfID)
		if len(successors) == 1 {
			var err error
			hist, err = pg.LoadEventHistory(ctx, successors[0])
			if err != nil {
				t.Fatalf("LoadEventHistory(successor): %v", err)
			}
		}
		if st := statusOf(t, ctx, store, wfID); st == "failed" {
			t.Fatalf("the predecessor ended failed (logs:\n%s)", logs.String())
		}
		return successors, hist
	}

	t.Run("owed data and a one-shot read failure: exactly one committed seeded successor", func(t *testing.T) {
		succ, hist := scenario(t, "owed", string(owed), true)
		if len(succ) != 1 {
			t.Fatalf("%d successors, want exactly 1", len(succ))
		}
		if len(hist) != 1 || hist[0].EventType != engine.EventTypeAdminAction || hist[0].Request != string(owed) {
			t.Fatalf("the successor's history = %+v, want its first row to be the seed carrying the owed list byte-for-byte", hist)
		}
		// Which source the builder used: the recovery call was handed the already-loaded record through the context, and the segment's new events held no
		// continuation (it was persisted by the earlier attempt), so a second read was the only other way to find it.
		store.mu.Lock()
		defer store.mu.Unlock()
		if len(store.calls) != 1 || !store.calls[0].ctxHasRecord || store.calls[0].newEventsHaveCont {
			t.Fatalf("ContinueAsNew calls = %+v, want exactly one with the loaded record in its context and no continuation in newEvents", store.calls)
		}
	})

	t.Run("control: an explicit continuation with nothing owed is unaffected and its successor starts empty", func(t *testing.T) {
		succ, hist := scenario(t, "explicit", "", true)
		if len(succ) != 1 {
			t.Fatalf("%d successors, want exactly 1", len(succ))
		}
		if len(hist) != 0 {
			t.Fatalf("the explicit continuation's successor holds %d rows before it ran: %+v", len(hist), hist)
		}
	})
}
