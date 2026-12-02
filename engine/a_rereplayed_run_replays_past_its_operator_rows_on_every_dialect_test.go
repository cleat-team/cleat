//go:build cgo

package engine

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// cleat#4535 on a real guest and every configured dialect. A run (testdata/updatelongwait: one AwaitSignals of an hour in a loop, updates handled inside
// it) is suspended in its wait, an update is handled, the run is failed and RE-REPLAYED through the store (AdminReReplay has three implementations, one per
// dialect), claimed, and replayed from the history the store holds, with the operator's audit row inside it.
//
//   - an update created AFTER the re-replay must be handled (pollOverWait on a real guest: the wait row is followed by the audit row);
//   - the run is failed and re-replayed a SECOND time, so the history holds [.., re_replay, new rows.., force_fail, re_replay] with an audit row in the
//     middle, and a signal then completes it with both updates counted;
//   - the history read back from the store is dense and its audit rows carry the stored operation.
//
// Each stage reads the store's own answer. A re-replay that the store refused fails the test (never skips it).

func TestAReReplayedRunReplaysPastItsOperatorRowsOnEveryDialect(t *testing.T) {
	if testing.Short() {
		t.Skip("no database in -short mode; every per-dialect subtest would skip")
	}
	wasm, err := os.ReadFile(buildFixtureWasm(t, "updatelongwait"))
	if err != nil {
		t.Fatalf("reading the fixture: %v", err)
	}
	rt, wt := newResidentBackend(t, 30*time.Second)
	var ran []string
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()
			ps, _ := store.(PromiseStore)
			us, _ := store.(UpdateStore)
			if ps == nil || us == nil {
				t.Fatalf("PRECONDITION FAILED: %T lacks the promise or update store", store)
			}
			wf := startRealRun(t, store, "rr-4535-"+backend.Name())
			worker := "worker-4535-" + backend.Name()

			update := func(n string) {
				t.Helper()
				pid := "rr4535-" + backend.Name() + "-" + n
				if err := ps.CreatePromise(ctx, wf, "update:bump", pid); err != nil {
					t.Fatalf("CreatePromise: %v", err)
				}
				if err := store.CreateUpdateRequest(ctx, wf, "bump", `{"i":`+n+`}`, pid); err != nil {
					t.Fatalf("CreateUpdateRequest: %v", err)
				}
			}
			handled := func(n string) {
				t.Helper()
				pid := "rr4535-" + backend.Name() + "-" + n
				status, result, errMsg, err := ps.GetPromise(ctx, wf, pid)
				if err != nil {
					t.Fatalf("GetPromise: %v", err)
				}
				if status != "resolved" || !strings.Contains(result, `"n":`+n) {
					t.Fatalf("update %s: its promise is %q (result %q, error %q), want resolved with n=%s: the run replayed past the operator's row without handling it", n, status, result, errMsg, n)
				}
				if pending, err := us.GetPendingUpdateRequests(ctx, wf); err != nil || len(pending) != 0 {
					t.Fatalf("update %s: %d request(s) still pending (err %v)", n, len(pending), err)
				}
			}
			// failAndReReplay claims the run, stores the rows the last segment wrote beyond `stored`, fails it as a worker does, and re-replays it as an operator does.
			// heldBy is the worker that holds the run's claim, "" when nobody does (a run that was just started).
			heldBy, heldGen := "", int64(0)
			failAndReReplay := func(hist []EventRecord, stored int, round string) []EventRecord {
				t.Helper()
				if heldBy == "" {
					c := claimByID(t, ctx, store, worker+round, wf)
					heldBy, heldGen = worker+round, c.Generation
				}
				claimed := struct{ Generation int64 }{heldGen}
				if err := store.AppendEventHistoryBatch(ctx, wf, hist[stored:]); err != nil {
					t.Fatalf("AppendEventHistoryBatch: %v", err)
				}
				if err := store.FailWorkflow(ctx, wf, heldBy, claimed.Generation, "boom", "", "", nil); err != nil {
					t.Fatalf("FailWorkflow: %v", err)
				}
				now := mustGetWorkflow(t, ctx, store, wf)
				if now.Status != "failed" {
					t.Fatalf("PRECONDITION FAILED: status %q, want failed", now.Status)
				}
				if err := ReReplay(ctx, store, wf, now.Generation, "test"); err != nil {
					t.Fatalf("ReReplay: %v", err)
				}
				c := claimByID(t, ctx, store, worker+round+"b", wf)
				heldBy, heldGen = worker+round+"b", c.Generation
				loaded, err := store.LoadEventHistory(ctx, wf)
				if err != nil {
					t.Fatalf("LoadEventHistory: %v", err)
				}
				if last := loaded[len(loaded)-1]; last.EventType != EventTypeAdminAction || last.Op != adminActionReReplay {
					t.Fatalf("PRECONDITION FAILED: the stored history ends in %s/%q, want the re-replay's admin_action %q", last.EventType, last.Op, adminActionReReplay)
				}
				return loaded
			}

			// Segment 1 suspends in the wait; update 1 is handled before the failure.
			res, hist, susp := updLongWaitSegment(t, rt, wt, wasm, store, wf, nil)
			if susp == nil || !strings.Contains(susp.Reason, "await_signals") {
				t.Fatalf("PRECONDITION FAILED: the first segment ended with %q / %+v, not suspended in await_signals", res, susp)
			}
			update("1")
			_, hist, _ = updLongWaitSegment(t, rt, wt, wasm, store, wf, hist)
			handled("1")

			// Fail, re-replay, and create update 2 only AFTER the re-replay.
			loaded := failAndReReplay(hist, 0, "1")
			update("2")
			_, hist2, susp := updLongWaitSegment(t, rt, wt, wasm, store, wf, loaded)
			handled("2")
			if susp == nil || !strings.Contains(susp.Reason, "await_signals") {
				t.Fatalf("after the re-replay and the second update the run did not return to its wait: %+v", susp)
			}

			// A second failure and a second re-replay: the history now holds an audit row in the middle.
			loaded2 := failAndReReplay(hist2, len(loaded), "2")
			audits := 0
			for i, r := range loaded2 {
				if r.Step != i {
					t.Fatalf("the stored history is not dense: row %d carries Step %d", i, r.Step)
				}
				if r.EventType == EventTypeAdminAction {
					audits++
					if r.Op != adminActionReReplay {
						t.Errorf("stored audit row %d carries Op %q, want %q", i, r.Op, adminActionReReplay)
					}
				}
			}
			if audits != 2 || loaded2[len(loaded2)-1].EventType != EventTypeAdminAction || loaded2[len(loaded)-1].EventType != EventTypeAdminAction {
				t.Fatalf("PRECONDITION FAILED: want two re-replay rows, one mid-history and one last; got %d in %v", audits, evTypesOf(loaded2))
			}

			if err := store.DeliverSignal(ctx, wf, "done", `{}`); err != nil {
				t.Fatalf("DeliverSignal(done): %v", err)
			}
			res, _, susp = updLongWaitSegment(t, rt, wt, wasm, store, wf, loaded2)
			if susp != nil || !strings.Contains(res, `"n":2`) {
				t.Errorf("after two re-replays and the signal the run ended with result %q and suspension %+v, want it complete with n=2", res, susp)
			}
			ran = append(ran, backend.Name())
		})
	}
	if len(ran) == 0 {
		t.Fatal("no backend ran, so this test measured nothing")
	}
}
