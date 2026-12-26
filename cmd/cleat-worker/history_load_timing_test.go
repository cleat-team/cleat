package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#5172. The worker's "loaded history events" debug line carries elapsed_ms, and a worker with the flag off does the same work as before. The four
// properties, each with a test that fails for exactly that property:
//
//  1. timed=false: one store call, the result passed through, no clock read (elapsed is 0 even though the store is slow);
//  2. timed=true: one store call, the result and error passed through, elapsed is at least the store's own sleep;
//  3. the line keeps its four existing fields and gains elapsed_ms at sub-millisecond resolution;
//  4. executeWorkflow passes engine.DebugTiming (not a constant) as the gate.

type fakeHistoryLoader struct {
	calls   int
	gotCtx  context.Context
	gotID   string
	sleep   time.Duration
	history []engine.EventRecord
	err     error
}

func (f *fakeHistoryLoader) LoadEventHistory(ctx context.Context, workflowID string) ([]engine.EventRecord, error) {
	f.calls++
	f.gotCtx = ctx
	f.gotID = workflowID
	time.Sleep(f.sleep)
	return f.history, f.err
}

type ctxKey struct{}

func TestLoadEventHistoryTimedOff(t *testing.T) {
	want := []engine.EventRecord{{}, {}}
	f := &fakeHistoryLoader{sleep: time.Millisecond, history: want}
	ctx := context.WithValue(context.Background(), ctxKey{}, "k")

	got, elapsed, err := loadEventHistoryTimed(ctx, f, "wf-1", false)

	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if f.calls != 1 || f.gotID != "wf-1" || f.gotCtx != ctx {
		t.Fatalf("store called %d times with id %q (same ctx: %v); want exactly one call with wf-1 and the caller's ctx", f.calls, f.gotID, f.gotCtx == ctx)
	}
	if len(got) != len(want) {
		t.Fatalf("history len = %d, want %d", len(got), len(want))
	}
	if elapsed != 0 {
		t.Fatalf("elapsed = %v with timing off, want 0: the flag-off path must not read a clock", elapsed)
	}
}

func TestLoadEventHistoryTimedOn(t *testing.T) {
	f := &fakeHistoryLoader{sleep: time.Millisecond, history: []engine.EventRecord{{}}}
	_, elapsed, err := loadEventHistoryTimed(context.Background(), f, "wf-2", true)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if f.calls != 1 || f.gotID != "wf-2" {
		t.Fatalf("store called %d times with id %q, want one call with wf-2", f.calls, f.gotID)
	}
	// A lower bound only: the store slept 1 ms, so a loaded machine can make
	// elapsed larger but never smaller.
	if elapsed < time.Millisecond {
		t.Fatalf("elapsed = %v, want at least the store's 1 ms sleep", elapsed)
	}

	boom := errors.New("boom")
	f = &fakeHistoryLoader{err: boom}
	_, _, err = loadEventHistoryTimed(context.Background(), f, "wf-3", true)
	if !errors.Is(err, boom) || f.calls != 1 {
		t.Fatalf("err = %v after %d calls, want the store's own error after exactly one call", err, f.calls)
	}
}

func TestHistoryLoadedLineCarriesElapsedMs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	wf := &engine.WorkflowInstance{ID: "wf-9", TenantID: "t-1"}

	logHistoryLoaded(logger, "w-1", wf, 7, 700*time.Microsecond)

	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("log line is not JSON: %v\n%s", err, buf.String())
	}
	for k, want := range map[string]any{
		"msg": "loaded history events", "worker_id": "w-1", "workflow_id": "wf-9", "tenant_id": "t-1", "count": float64(7),
		// 0.7 ms must survive: a .Milliseconds() int would log 0.
		"elapsed_ms": 0.7,
	} {
		if line[k] != want {
			t.Errorf("%s = %v (%T), want %v", k, line[k], line[k], want)
		}
	}
}

// executeWorkflow's gate is one argument, and a constant true there would time
// (and log nothing extra) on every run while every test above stays green.
func TestHistoryLoadIsGatedOnDebugTiming(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "setup.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found int
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "loadEventHistoryTimed" {
			return true
		}
		found++
		if len(call.Args) != 4 {
			t.Fatalf("loadEventHistoryTimed called with %d args, want 4", len(call.Args))
		}
		sel, ok := call.Args[3].(*ast.SelectorExpr)
		if !ok {
			t.Fatalf("4th argument is %T, want engine.DebugTiming", call.Args[3])
		}
		if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "engine" || sel.Sel.Name != "DebugTiming" {
			t.Fatalf("4th argument is not engine.DebugTiming")
		}
		return true
	})
	if found != 1 {
		t.Fatalf("setup.go has %d calls of loadEventHistoryTimed, want exactly 1", found)
	}
}
