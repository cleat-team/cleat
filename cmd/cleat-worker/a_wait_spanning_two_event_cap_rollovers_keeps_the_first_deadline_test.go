package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#5066, W. A WaitForEvent whose timeout spans two event-cap continuations keeps the deadline of the run that first reached it, through the worker's
// own handoff: the real worker claims each run, executes it on wasmtime with --max-quota-events set, and the store's ContinueAsNew writes the seeded
// successor the next claim picks up. The wait ends because the first run's deadline passes, a wall-clock fact the worker offers no seam to control, so the
// third run's first segment may park (ready) or already be overtaken (failed on the carried deadline): every assertion after it reads a recorded seed or
// claim stamp. What stays timing-dependent is that the first two runs finish inside the guest's 6 s window; the test logs how much they used, and the
// flake rate under load is UNMEASURED.

func TestAWaitSpanningTwoEventCapRolloversKeepsTheFirstDeadline(t *testing.T) {
	ctx := context.Background()
	db := testutil.SuiteTestDB(t, "cleat_worker")
	pg := engine.NewPostgresStore(db)

	wasmBytes := buildFixtureDir(t, "waitacrosscap")
	meta, err := wasm.ReadMetadata(wasmBytes)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	const defName = "wait-across-the-event-cap-worker"
	if err := pg.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: defName, Version: meta.WorkflowVersion, WASMBytes: wasmBytes,
		ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}

	logs := &syncBuffer{}
	w := newRealDeferPhaseWorker(t, db, pg, logs)
	pr := engine.NewPluginRegistry()
	if err := pr.Register("webhook-ingest", "await_webhook", func(ctx context.Context, input string) (string, error) {
		return `{"found":false}`, nil
	}); err != nil {
		t.Fatalf("registering the claim function: %v", err)
	}
	w.pluginRegistry = pr
	// The claim-time dependency check reads the plugins the build recorded from the worker's LOADED list, not from the registry above.
	w.plugList = []*plugin.LoadedPlugin{{Plugin: &healthPlugin{name: "webhook-ingest"}, Healthy: true}}
	w.maxQuotaEvents = 1

	wfID := fmt.Sprintf("wait-cap-%d", time.Now().UnixNano())
	t.Cleanup(func() { _ = pg.TerminateWorkflow(ctx, wfID, "ended by the test that started it") })
	input := json.RawMessage(`{"__entry_point":"wait_across_the_event_cap"}`)
	if _, _, err := pg.StartNewRun(ctx, wfID, defName, meta.WorkflowVersion, input, "", engine.DefaultTenantUUID, 0); err != nil {
		t.Fatalf("StartNewRun: %v", err)
	}
	successorOf := func(id string) string {
		var next string
		if err := db.QueryRowContext(ctx, `SELECT id FROM workflow_leases WHERE continued_from = $1`, id).Scan(&next); err != nil {
			return ""
		}
		return next
	}
	t.Cleanup(func() {
		for id := wfID; id != ""; id = successorOf(id) {
			_ = pg.TerminateWorkflow(ctx, id, "ended by the test that started it")
		}
	})
	// claimDue waits for the run to be due, then claims it. The last run is parked until the first run's deadline, so this is a readiness poll bounded at 60 s,
	// not an assertion about elapsed time.
	claimDue := func(id string) *engine.WorkflowInstance {
		t.Helper()
		for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			claimed, err := pg.ClaimWorkflows(ctx, w.id, 50)
			if err != nil {
				t.Fatalf("ClaimWorkflows: %v", err)
			}
			var mine *engine.WorkflowInstance
			for _, wf := range claimed {
				if wf.ID == id {
					mine = wf
					continue
				}
				_ = pg.ReleaseWorkflow(ctx, wf.ID, w.id, wf.Generation, wf.NextWakeAt)
			}
			if mine != nil {
				return mine
			}
		}
		t.Fatalf("run %s was never claimable (logs:\n%s)", id, logs.String())
		return nil
	}

	// The cap is 1 for the first two runs: the claim is the one counted event, and the await slice that follows is refused, so each continues as new. The third
	// run's cap is far above anything it records, so it takes the carried deadline and parks on it.
	chainStart := time.Now()
	chain := []string{wfID}
	for round := 0; round < 50; round++ {
		cur := chain[len(chain)-1]
		if len(chain) >= 3 {
			w.maxQuotaEvents = 1000
		}
		runExecuteWorkflow(w, claimDue(cur))
		next := successorOf(cur)
		if next == "" {
			break
		}
		chain = append(chain, next)
	}
	if len(chain) != 3 {
		t.Fatalf("the chain holds %d runs %v, want exactly 3 (the first two capped, the third not; 2 means the 6 s window ended first: a slow machine, not a carry failure; logs:\n%s)", len(chain), chain, logs.String())
	}
	t.Logf("two rollovers took %s of the guest's 6s window", time.Since(chainStart).Round(time.Millisecond))
	// Parked on the carried deadline (ready: run it again once due) or already overtaken by it (failed): both end in the terminal assertion below.
	switch st := statusOf(t, ctx, pg, chain[2]); st {
	case "ready":
		runExecuteWorkflow(w, claimDue(chain[2]))
	case "failed":
	default:
		t.Fatalf("the third run's status = %q after its first segment, want ready (parked on the carried deadline) or failed (overtaken by it; logs:\n%s)", st, logs.String())
	}

	type owedList struct {
		Waits []struct {
			DeadlineMs int64 `json:"deadline_ms"`
		} `json:"waits"`
	}
	owedDeadline := func(rec engine.EventRecord) int64 {
		t.Helper()
		var o owedList
		if err := json.Unmarshal([]byte(rec.WaitDeadlinesOwed), &o); err != nil || len(o.Waits) != 1 {
			t.Fatalf("the continue_as_new record owes %q (err %v), want one wait", rec.WaitDeadlinesOwed, err)
		}
		return o.Waits[0].DeadlineMs
	}
	load := func(id string) []engine.EventRecord {
		t.Helper()
		h, err := pg.LoadEventHistory(ctx, id)
		if err != nil {
			t.Fatalf("LoadEventHistory(%s): %v", id, err)
		}
		return h
	}
	first := load(chain[0])
	if last := first[len(first)-1]; last.EventType != engine.EventTypeContinueAsNew {
		t.Fatalf("the first run's history ends in %s, want continue_as_new", last.EventType)
	}
	D := owedDeadline(first[len(first)-1])
	if D <= 0 {
		t.Fatalf("the first run owes deadline %d", D)
	}
	for i, id := range chain[1:] {
		h := load(id)
		// (ii) the seed row, first in the successor's history, carries the first run's deadline.
		if len(h) == 0 || h[0].EventType != engine.EventTypeAdminAction {
			t.Fatalf("successor %d (%s) history does not start with the seed: %+v", i+1, id, h)
		}
		var o owedList
		if err := json.Unmarshal([]byte(h[0].Request), &o); err != nil || len(o.Waits) != 1 || o.Waits[0].DeadlineMs != D {
			t.Fatalf("successor %d's seed = %q (err %v), want one wait with deadline %d", i+1, h[0].Request, err, D)
		}
		// (iii) its claim records the carried deadline as the stamp the wait took.
		var claim *engine.EventRecord
		for j := range h {
			if h[j].EventType == engine.EventTypePluginCall && h[j].PluginName == "webhook-ingest" {
				claim = &h[j]
				break
			}
		}
		if claim == nil || claim.WaitDeadlineMs != D {
			t.Fatalf("successor %d's claim = %+v, want WaitDeadlineMs %d", i+1, claim, D)
		}
	}
	// The second run, which is itself capped, owes the same deadline onward.
	second := load(chain[1])
	if last := second[len(second)-1]; last.EventType != engine.EventTypeContinueAsNew || owedDeadline(last) != D {
		t.Fatalf("the second run's last record = %+v, want a continue_as_new that owes %d again", last, D)
	}
	// (iv) the terminal run failed on the wait's timeout, naming the carried deadline.
	got, err := pg.GetWorkflowByID(ctx, chain[2])
	if err != nil || got == nil {
		t.Fatalf("GetWorkflowByID(%s): %v", chain[2], err)
	}
	if got.Status != "failed" || !strings.Contains(got.Error, "no event for") || !strings.Contains(got.Error, "deadline carried") {
		t.Fatalf("the terminal run: status=%q error=%q, want failed with the WaitForEvent timeout that names the carried deadline (logs:\n%s)", got.Status, got.Error, logs.String())
	}
}
