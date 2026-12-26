//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/monitoring/prometheus"
	"github.com/cleat-team/cleat/wasm"
)

const guestMemoryWait = `
	(drop (call $step
	  (i32.const 1024) (i32.const 3)
	  (i32.const 1032) (i32.const 2)
	  (i32.const 1040) (i32.const 2)
	  (i32.const 2048) (i32.const 256)))
	(if (i64.eq (i64.shr_u (call $sleep (i64.const 5000)) (i64.const 56)) (i64.const 1))
	  (then unreachable))
	(call $grow (i32.const 3))
	(i64.const 0)`

func guestMemoryModule(t *testing.T, body, extra string) []byte {
	t.Helper()
	module := mustWat2Wasm(t, fmt.Sprintf(`(module
	  (import "env" "cleat_sleep" (func $sleep (param i64) (result i64)))
	  (import "env" "cleat_call" (func $step (param i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
	  (memory (export "memory") 1)
	  (data (i32.const 1024) "svc")
	  (data (i32.const 1032) "op")
	  (data (i32.const 1040) "{}")
	  (func $grow (param $pages i32)
	    (if (i32.eq (memory.grow (local.get $pages)) (i32.const -1)) (then unreachable)))
	  (func (export "run") (param i32 i32 i32 i32) (result i64)
	    (call $grow (i32.const 2))
	    %s)
	  %s)`, body, extra))
	return guestMemoryMetadata(t, module)
}

func guestMemoryMetadata(t *testing.T, module []byte) []byte {
	t.Helper()
	module, err := wasm.WriteMetadata(module, &wasm.Metadata{WorkflowName: "guest-name", Language: "rust"})
	if err != nil {
		t.Fatal(err)
	}
	return module
}

func assertGuestMemoryHistogram(t *testing.T, m *prometheus.Metrics, count, sum uint64) {
	t.Helper()
	const family = "cleat_workflow_guest_linear_memory_bytes"
	scrape := httptest.NewRecorder()
	m.ServeHTTP().ServeHTTP(scrape, httptest.NewRequest("GET", "/metrics", nil))
	if scrape.Code != 200 {
		t.Fatalf("metrics scrape returned %d", scrape.Code)
	}
	body := scrape.Body.String()
	if count == 0 {
		if strings.Contains(body, family) {
			t.Fatalf("unexpected guest memory histogram before invocation exit or without a memory export")
		}
		return
	}
	if !strings.Contains(body, "# TYPE "+family+" histogram\n") {
		t.Fatal("missing guest linear-memory histogram family")
	}
	want := map[string]float64{
		family + "_count": float64(count),
		family + "_sum":   float64(sum),
	}
	buckets := map[float64]bool{52 << 20: false, 256 << 20: false}
	for _, line := range strings.Split(body, "\n") {
		series, rest, ok := strings.Cut(line, "{")
		if !ok || !strings.HasPrefix(series, family+"_") {
			continue
		}
		labels, value, _ := strings.Cut(rest, "} ")
		if !strings.Contains(labels, `workflow_name="claimed-name"`) || !strings.Contains(labels, `language="rust"`) {
			t.Fatalf("incorrect guest histogram labels: %s", line)
		}
		if expected, ok := want[series]; ok {
			if got, err := strconv.ParseFloat(value, 64); err != nil || got != expected {
				t.Errorf("%s = %q, want %.0f", series, value, expected)
			}
			delete(want, series)
		}
		if series == family+"_bucket" {
			for label := range strings.SplitSeq(labels, ",") {
				if raw, ok := strings.CutPrefix(label, `le="`); ok {
					boundary, err := strconv.ParseFloat(strings.TrimSuffix(raw, `"`), 64)
					if _, expected := buckets[boundary]; err == nil && expected {
						buckets[boundary] = true
					}
				}
			}
		}
	}
	if len(want) != 0 {
		t.Errorf("missing guest histogram series: %v", want)
	}
	for boundary, found := range buckets {
		if !found {
			t.Errorf("missing guest histogram bucket %.0f", boundary)
		}
	}
}

func TestWorkflowGuestLinearMemoryHistogram(t *testing.T) {
	rt, backend := newResidentBackend(t, 30*time.Second)
	input := json.RawMessage(`{}`)
	// The one-page module's scratch starts at the 10 MiB floor and the
	// backend grows memory to hold both host buffers before entering run.
	scratchEnd := uint64(legacyScratchOffset) + 2*uint64(OutBufSize)
	baseline := (scratchEnd + wasmPageSize - 1) / wasmPageSize * wasmPageSize
	beforeWait := baseline + 2*wasmPageSize
	afterWait := beforeWait + 3*wasmPageSize
	newEngine := func(opts ...EngineOption) *Engine {
		return NewEngine(rt, &mockCaller{}, append([]EngineOption{
			WithBackends(WasmtimeLanguages, backend), WithWorkflowID("wf-guest-memory"),
		}, opts...)...)
	}
	observe := func(t *testing.T) (context.Context, *prometheus.Metrics) {
		m := newReplayMetrics(t)
		return WithGuestLinearMemoryObserver(context.Background(), "claimed-name", m.RecordWorkflowGuestLinearMemory), m
	}

	t.Run("success", func(t *testing.T) {
		ctx, m := observe(t)
		module := guestMemoryModule(t, "(i64.const 0)", "")
		if _, _, suspended, _, _, err := newEngine().Execute(ctx, module, "run", input); err != nil || suspended != nil {
			t.Fatalf("guest execution: suspended=%v err=%v", suspended, err)
		}
		assertGuestMemoryHistogram(t, m, 1, beforeWait)
	})

	t.Run("trap", func(t *testing.T) {
		ctx, m := observe(t)
		drain := fmt.Sprintf(`(func (export %q) (result i64)
		  (call $grow (i32.const 7))
		  (i64.const 1))`, deferRunnerExport)
		module := guestMemoryModule(t, "unreachable", drain)
		_, _, suspended, _, _, err := newEngine().Execute(ctx, module, "run", input)
		if err == nil || !strings.Contains(err.Error(), "unreachable") || suspended != nil {
			t.Fatalf("expected guest trap: suspended=%v err=%v", suspended, err)
		}
		assertGuestMemoryHistogram(t, m, 1, beforeWait+7*wasmPageSize)
	})

	t.Run("trap_registered_defer", func(t *testing.T) {
		ctx, m := observe(t)
		module := guestMemoryMetadata(t, mustWat2Wasm(t, `(module
		  (import "env" "cleat_sleep" (func $sleep (param i64) (result i64)))
		  (import "env" "cleat_call" (func $step (param i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
		  (import "env" "cleat_defer" (func $defer (param i32 i32 i32 i32) (result i64)))
		  (memory (export "memory") 1)
		  (data (i32.const 1024) "svc")
		  (func $grow (param $pages i32)
		    (if (i32.eq (memory.grow (local.get $pages)) (i32.const -1)) (then unreachable)))
		  (func (export "run") (param i32 i32 i32 i32) (result i64)
		    (call $grow (i32.const 2))
		    (drop (call $defer (i32.const 1024) (i32.const 3) (i32.const 2048) (i32.const 32)))
		    unreachable))`))
		_, _, suspended, _, _, err := newEngine().Execute(ctx, module, "run", input)
		if err == nil || !strings.Contains(err.Error(), "unreachable") || suspended != nil {
			t.Fatalf("expected guest trap: suspended=%v err=%v", suspended, err)
		}
		assertGuestMemoryHistogram(t, m, 1, beforeWait)
	})

	t.Run("suspend_replay", func(t *testing.T) {
		ctx, m := observe(t)
		module := guestMemoryModule(t, guestMemoryWait, "")
		_, history, suspended, _, _, err := newEngine().Execute(ctx, module, "run", input)
		if err != nil || suspended == nil || len(history) != 1 {
			t.Fatalf("expected suspension after the durable step: history=%d suspended=%v err=%v", len(history), suspended, err)
		}
		assertGuestMemoryHistogram(t, m, 1, beforeWait)

		wakeAt := suspended.SuspendUntil.UnixMilli()
		eng := newEngine(WithClock(func() int64 { return wakeAt }))
		if _, _, suspended, _, _, err := eng.Replay(ctx, module, "run", input, history); err != nil || suspended != nil {
			t.Fatalf("replay: suspended=%v err=%v", suspended, err)
		}
		assertGuestMemoryHistogram(t, m, 2, beforeWait+afterWait)
	})

	t.Run("held_resume", func(t *testing.T) {
		ctx, m := observe(t)
		ctx, cancel := context.WithCancel(ctx)
		module := guestMemoryModule(t, guestMemoryWait, "")
		clock := newFakeResidentClock(time.Now().UnixMilli())
		set := newTestResidentSet(t, residentTestConfig(clock, func(cfg *ResidencyConfig) {
			cfg.InstanceBytes = map[string]uint64{"rust": 32 << 20}
		}))
		set.AttachToCodeCache(backend)
		admitted := make(chan struct{})
		eng := newEngine(WithClock(func() int64 { return clock.Now().UnixMilli() }), WithResidency(set.ForRun(ResidentRunInfo{
			WorkflowID: "wf-guest-memory", Language: "rust", CodeKey: CodeID(module), ClaimCheck: claimStillHeld,
			HoldAdmitted: func() { close(admitted) },
			HoldEnded:    func(context.Context, bool) error { return nil },
		})))
		type outcome struct {
			suspended *SuspendResult
			err       error
		}
		done := make(chan struct{})
		var result outcome
		go func() {
			defer close(done)
			_, _, result.suspended, _, _, result.err = eng.Execute(ctx, module, "run", input)
		}()
		defer func() {
			cancel()
			<-done
		}()
		select {
		case <-admitted:
		case <-done:
			t.Fatalf("guest exited before holding: %+v", result)
		case <-time.After(10 * time.Second):
			t.Fatal("guest did not enter the hold")
		}
		awaitArmed(t, clock)
		assertGuestMemoryHistogram(t, m, 0, 0)
		clock.nowMs.Add(60_000)
		clock.fireAll()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("guest did not exit after wake")
		}
		if result.err != nil || result.suspended != nil {
			t.Fatalf("guest did not complete in place: %+v", result)
		}
		assertGuestMemoryHistogram(t, m, 1, afterWait)
	})

	t.Run("no_readable_export", func(t *testing.T) {
		ctx, m := observe(t)
		module := guestMemoryMetadata(t, mustWat2Wasm(t, `(module (func (export "run") (result i64) (i64.const 0)))`))
		_, _, _, _, _, err := newEngine().Execute(ctx, module, "run", input)
		if err == nil || !strings.Contains(err.Error(), "no exported memory") {
			t.Fatalf("expected missing memory error, got %v", err)
		}
		assertGuestMemoryHistogram(t, m, 0, 0)
	})
}
