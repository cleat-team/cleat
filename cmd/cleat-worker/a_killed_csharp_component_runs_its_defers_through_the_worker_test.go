package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4079, through a worker, for a C# component: the twin of TestAKilledPythonComponentRunsItsDefersThroughTheWorker's "a defer then
// a loop" row. The checked-in C# fixture's `spin` mode registers a payments/Refund defer and then loops until the execution fence
// kills it, making no call before the loop, so the only stop point on replay is the defer registration itself. The kill marks the run
// `terminating`, the next claim replays on a fresh instance and the host drains through run-deferred, and the run ends failed with the
// failure it was killed with. THE FIXTURE IS CHECKED IN, so this row needs no toolchain; it needs only the database every worker test needs.

// csharpKilledFixture is the checked-in C# defer-order component stamped the way `cleat build --target csharp` stamps a real build.
// A copy of csharpSleepFixture with its own workflow name, so that file is not edited.
func csharpKilledFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "engine", "testdata", "csharp_defer_order", "defer_order.wasm"))
	if err != nil {
		t.Fatalf("read the C# fixture: %v", err)
	}
	b, err = wasm.WriteMetadata(b, &wasm.Metadata{
		WorkflowName: name, WorkflowVersion: 1, ABIVersion: wasm.CurrentABIVersion, MinCompatibleVersion: wasm.CurrentABIVersion,
		Language: "csharp", EntryPoints: []string{"run"},
	})
	if err != nil {
		t.Fatalf("stamp the fixture: %v", err)
	}
	if got := wasm.DetectLanguage(b); got != "csharp" {
		t.Fatalf("PRECONDITION FAILED: the stamped fixture is detected as %q, not csharp", got)
	}
	return b
}

func TestAKilledCSharpComponentRunsItsDefersThroughTheWorker(t *testing.T) {
	ctx := context.Background()

	calls := &recordedCalls{}
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.add(strings.TrimPrefix(r.URL.Path, "/call/"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer svc.Close()
	oldSvcURL := *benchSvcURL
	*benchSvcURL = svc.URL
	defer func() { *benchSvcURL = oldSvcURL }()

	db := testutil.SuiteTestDB(t, "cleat_worker")
	settleRunsLeftBehind(t, db)
	store := engine.NewPostgresStore(db)
	logs := &syncBuffer{}
	w := newRealDeferPhaseWorker(t, db, store, logs)
	w.egress = &engine.EgressGuard{AllowLoopback: true, TenantOptional: func(context.Context) bool { return true }}
	// The fence that kills the spinning guest. A segment is never near it.
	w.wasmInstanceTimeout = 2 * time.Second

	count := func(op string) int {
		n := 0
		for _, got := range calls.all() {
			if got == op {
				n++
			}
		}
		return n
	}

	defName := fmt.Sprintf("killed-csharp-spin-%d", time.Now().UnixNano())
	if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: defName, Version: 1, WASMBytes: csharpKilledFixture(t, defName), ABIVersion: wasm.CurrentABIVersion, MinVersion: wasm.CurrentABIVersion,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}
	id := defName + "-run"
	if _, _, err := store.StartNewRun(ctx, id, defName, 1, json.RawMessage(`{"mode":"spin"}`), "", engine.DefaultTenantUUID, 0); err != nil {
		t.Fatalf("StartNewRun: %v", err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("service saw %v\nworker logs:\n%s", calls.all(), logs.String())
		}
	})

	step := func(what string) {
		t.Helper()
		// This worker runs no heartbeat loop, so left alone it reads as "fence lost" once reclaimAfter() has passed and refuses every
		// new durable call, the defer's included. Same reset as the Python test's run closure.
		w.lastHeartbeatOK.Store(time.Now().UnixNano())
		claimed := claimOne(t, ctx, store, w.id, id) // t.Fatalf must stay on the test goroutine
		done := make(chan struct{})
		go func() { defer close(done); runExecuteWorkflow(w, claimed) }()
		select {
		case <-done:
		case <-time.After(120 * time.Second): // the first C# execution in a process pays for a cold component compile
			t.Fatalf("waited 120s for the %s execution of %s to return (logs:\n%s)", what, id, logs.String())
		}
	}
	get := func() *engine.WorkflowInstance {
		t.Helper()
		wf, err := store.GetWorkflowByID(ctx, id)
		if err != nil || wf == nil {
			t.Fatalf("GetWorkflowByID(%s): %v", id, err)
		}
		return wf
	}

	step("kill")
	killed := get()
	if killed.Status != "terminating" {
		t.Fatalf("status after the kill = %q, want terminating: the run owes a defer and must be marked for its segment (logs:\n%s)", killed.Status, logs.String())
	}
	if !strings.Contains(killed.Error, "time limit") {
		t.Fatalf("the recorded error is %q; the run must already report what killed it", killed.Error)
	}
	if n := count("payments/Refund"); n != 0 {
		t.Fatalf("PRECONDITION FAILED: the cleanup ran %d time(s) before the segment", n)
	}

	step("defer segment")
	done := get()
	if done.Status != "failed" {
		t.Fatalf("status after the segment = %q, want failed (logs:\n%s)", done.Status, logs.String())
	}
	if !strings.Contains(done.Error, "time limit") || done.ErrorCode != killed.ErrorCode {
		t.Fatalf("the failure changed: error %q code %q, was error %q code %q", done.Error, done.ErrorCode, killed.Error, killed.ErrorCode)
	}
	if n := count("payments/Refund"); n != 1 {
		t.Fatalf("the cleanup ran %d time(s), want exactly 1: 0 is a lost cleanup, 2 a double drain (service saw %v)", n, calls.all())
	}
	h, err := store.LoadEventHistory(ctx, id)
	if err != nil {
		t.Fatalf("LoadEventHistory: %v", err)
	}
	inSegment := 0
	for _, ev := range h {
		if ev.InDeferSegment {
			inSegment++
		}
	}
	if inSegment == 0 {
		t.Fatalf("no event in the history is marked as the segment's: %+v", h)
	}
	if !strings.Contains(logs.String(), "marked for a defer segment") {
		t.Fatal("the worker did not log routing the kill through a segment")
	}
}
