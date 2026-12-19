//go:build cgo

package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/bytecodealliance/wasmtime-go/v51"
)

const traceClock = int64(4102444800000) // Future history floor pins worker timestamps as well as the workflow clock.

type hostTraceRun struct {
	Result  string
	History []EventRecord
	Suspend *SuspendResult
	Calls   []CallRecord
}

func runHostTraceGuest(t *testing.T, wasm []byte, history []EventRecord, wake int64, trace *HostCallTraceOptions, extra ...EngineOption) hostTraceRun {
	t.Helper()
	ctx := context.Background()
	b, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(ctx)
	caller := &mockCaller{}
	opts := []EngineOption{
		WithBackends(WasmtimeLanguages, b),
		WithWorkflowID("host-trace"),
		WithWorkflowStartTime(traceClock),
		WithClock(func() int64 { return traceClock + wake }),
	}
	opts = append(opts, extra...)
	if trace != nil {
		opts = append(opts, trace.AsEngineOption())
	}
	e := NewEngine(nil, caller, opts...)
	result, rows, susp, _, _, err := e.Replay(ctx, wasm, "run", []byte(`{}`), slices.Clone(history))
	if err != nil {
		t.Fatal(err)
	}
	return hostTraceRun{result, rows, susp, caller.calls}
}

func traceCapture(returnsWord map[string]bool) (*HostCallTraceOptions, *[]HostCallTraceEvent) {
	var events []HostCallTraceEvent
	return &HostCallTraceOptions{
		Nonce: "test", ReturnsWord: returnsWord,
		Callback: func(event HostCallTraceEvent) { events = append(events, event) },
	}, &events
}

func compareTraceParity(t *testing.T, off, on hostTraceRun) {
	t.Helper()
	for _, field := range []struct {
		name    string
		off, on any
	}{
		{"guest outcome", off.Result, on.Result},
		{"history rows", off.History, on.History},
		{"SuspendResult", off.Suspend, on.Suspend},
		{"service-call log", off.Calls, on.Calls},
	} {
		a, err := json.Marshal(field.off)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(field.on)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Errorf("%s differs: off=%s on=%s", field.name, a, b)
		}
	}
}

func traceEvent(t *testing.T, events []HostCallTraceEvent, id string) HostCallTraceEvent {
	t.Helper()
	for _, event := range events {
		if event.Identity == id {
			return event
		}
	}
	t.Fatalf("missing dispatch %s in %+v", id, events)
	return HostCallTraceEvent{}
}

const traceDurableCallWat = `(module
  (import "env" "cleat_call" (func $call (param i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 128) "catalogLookupItem")
  (data (i32.const 160) "cleat-hostcalls/test/open/0")
  (data (i32.const 200) "cleat-hostcalls/other/open/0")
  (data (i32.const 240) "cleat-hostcalls/test/close/0")
  (data (i32.const 280) "cleat-hostcalls/test/return")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (local $logResult i64) (local $len i64)
    (drop (call $log (i32.const 200) (i32.const 28)))
    (local.set $logResult (call $log (i32.const 160) (i32.const 27)))
    (local.set $len (i64.shr_u
      (call $call (i32.const 128) (i32.const 7) (i32.const 135) (i32.const 10)
        (i32.const 0) (i32.const 0) (local.get 2) (local.get 3))
      (i64.const 40)))
    (drop (call $log (i32.const 240) (i32.const 28)))
    (drop (call $log (i32.const 280) (i32.const 27)))
    (i64.shl (i64.sub (local.get $len) (local.get $logResult)) (i64.const 32)))
)`

// This guest mirrors the defer-rule fixture in engine-local WAT and adds
// literal brackets. The body calls the same exported drain the host can call.
const traceDeferWat = `(module
  (import "env" "cleat_call" (func $call (param i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
  (import "env" "cleat_defer" (func $defer (param i32 i32 i32 i32) (result i64)))
  (import "env" "cleat_sleep" (func $sleep (param i64) (result i64)))
  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
  (import "env" "cleat_defer_phase" (func $phase (param i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 64) "svcbodynewer_beforenewer_afterolder")
  (data (i32.const 128) "cleat-hostcalls/test/open/1.0")
  (data (i32.const 160) "cleat-hostcalls/test/close/1.0")
  (data (i32.const 192) "cleat-hostcalls/test/open/1.1")
  (data (i32.const 224) "cleat-hostcalls/test/close/1.1")
  (data (i32.const 256) "cleat-hostcalls/test/open/1.2")
  (data (i32.const 288) "cleat-hostcalls/test/close/1.2")
  (data (i32.const 320) "cleat-hostcalls/test/open/0.0")
  (data (i32.const 352) "cleat-hostcalls/test/close/0.0")
  (data (i32.const 384) "cleat-hostcalls/test/open/2")
  (data (i32.const 416) "cleat-hostcalls/test/close/2")
  (data (i32.const 448) "cleat-hostcalls/test/return")
  (data (i32.const 480) "cleat-hostcalls/test/open/0")
  (data (i32.const 512) "cleat-hostcalls/test/close/0")
  (data (i32.const 544) "cleat-hostcalls/test/open/1")
  (data (i32.const 576) "cleat-hostcalls/test/close/1")
  (data (i32.const 720) "{\22result\22:\22done\22}")
  (global $host (mut i32) (i32.const 1))
  (func $service (param $op i32) (param $len i32) (result i64)
    (call $call (i32.const 64) (i32.const 3) (local.get $op) (local.get $len)
      (i32.const 0) (i32.const 0) (i32.const 800) (i32.const 64)))
  (func $drain (export "__cleat_run_deferred") (result i64)
    (local $suspended i32)
    (drop (call $phase (i32.const 1)))
    (drop (call $log (i32.const 128) (i32.const 29)))
    (drop (call $service (i32.const 71) (i32.const 12)))
    (drop (call $log (i32.const 160) (i32.const 30)))
    (drop (call $log (i32.const 192) (i32.const 29)))
    (local.set $suspended (i64.ne (i64.shr_u (call $sleep (i64.const 60000)) (i64.const 56)) (i64.const 0)))
    (if (local.get $suspended)
      (then
        (if (i32.eqz (global.get $host))
          (then (return (i64.const 4611686018427387904)))))
      (else
        (drop (call $log (i32.const 224) (i32.const 30)))
        (drop (call $log (i32.const 256) (i32.const 29)))
        (drop (call $service (i32.const 83) (i32.const 11)))
        (drop (call $log (i32.const 288) (i32.const 30)))))
    (drop (call $log (i32.const 320) (i32.const 29)))
    (drop (call $service (i32.const 94) (i32.const 5)))
    (drop (call $log (i32.const 352) (i32.const 30)))
    (drop (call $phase (i32.const 0)))
    (i64.const 0))
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (local $drained i64)
    (drop (call $log (i32.const 480) (i32.const 27)))
    (drop (call $defer (i32.const 94) (i32.const 5) (i32.const 800) (i32.const 64)))
    (drop (call $log (i32.const 512) (i32.const 28)))
    (drop (call $log (i32.const 544) (i32.const 27)))
    (drop (call $defer (i32.const 71) (i32.const 5) (i32.const 800) (i32.const 64)))
    (drop (call $log (i32.const 576) (i32.const 28)))
    (drop (call $log (i32.const 384) (i32.const 27)))
    (if (i64.eq (call $service (i32.const 67) (i32.const 4)) (i64.const 2147483648))
      (then (return (i64.const 4611686018427387904))))
    (drop (call $log (i32.const 416) (i32.const 28)))
    (drop (call $log (i32.const 448) (i32.const 27)))
    (global.set $host (i32.const 0))
    (local.set $drained (call $drain))
    (if (i64.ne (local.get $drained) (i64.const 0)) (then (return (local.get $drained))))
    (memory.copy (local.get 2) (i32.const 720) (i32.const 17))
    (i64.const 73014444032))
)`

func TestHostCallTraceChangesNothing(t *testing.T) {
	deferGuest := mustWat2Wasm(t, traceDeferWat)
	var replayOff, replayOn []EventRecord
	for _, arm := range []string{"G1", "G2", "H"} {
		t.Run(arm, func(t *testing.T) {
			trace, events := traceCapture(nil)
			var opts []EngineOption
			var wake int64
			var priorOff, priorOn []EventRecord
			wantCalls := deferSuspensionWantG1
			if arm == "H" {
				opts = append(opts, WithDeferPhase())
				wantCalls = deferSuspensionWantH
			}
			if arm == "G2" {
				wake = 3600000
				priorOff, priorOn = replayOff, replayOn
				wantCalls = deferSuspensionWantG2
			}
			off := runHostTraceGuest(t, deferGuest, priorOff, wake, nil, opts...)
			on := runHostTraceGuest(t, deferGuest, priorOn, wake, trace, opts...)
			compareTraceParity(t, off, on)
			if arm == "G1" {
				replayOff, replayOn = off.History, on.History
			}
			var calls []string
			for _, call := range on.Calls {
				calls = append(calls, call.Op)
			}
			if !slices.Equal(calls, wantCalls) {
				t.Errorf("service calls %v, want %v", calls, wantCalls)
			}
			var drains int
			var bracket string
			var suspends []string
			var sawOlder, sawReplayBracket, refusedBody bool
			for _, event := range *events {
				if event.Bracket != "" {
					bracket = event.Bracket
					sawReplayBracket = sawReplayBracket || bracket == "open 0"
				}
				if event.Kind == "drain host" {
					drains++
				}
				if event.Identity == "core:cleat_call" && bracket == "open 0.0" {
					sawOlder = true
				}
				if event.Identity == "core:cleat_call" && bracket == "open 2" {
					refusedBody = event.Refused != nil && *event.Refused && event.Stop
				}
				if event.Suspends {
					suspends = append(suspends, bracket+" "+event.Identity)
				}
			}
			if len(*events) == 0 {
				t.Fatal("no host-call trace events")
			}
			last := (*events)[len(*events)-1]
			switch arm {
			case "H":
				if !slices.Equal(suspends, []string{"open 1.1 core:cleat_sleep"}) {
					t.Errorf("H suspends = %v, want only open 1.1 core:cleat_sleep", suspends)
				}
				if drains != 1 || !sawOlder || !refusedBody || last.Status != "suspended" || last.Reason != deferSuspensionWantReason {
					t.Errorf("H drain count=%d older dispatch=%t terminal=%+v", drains, sawOlder, last)
				}
			case "G1":
				if drains != 0 || sawOlder || last.Status != "suspended" || !slices.Equal(suspends, []string{"open 1.1 core:cleat_sleep"}) {
					t.Errorf("G1 drain count=%d older dispatch=%t terminal=%+v suspends=%v", drains, sawOlder, last, suspends)
				}
			case "G2":
				if !sawReplayBracket || drains != 0 || last.Status != "completed" || len(suspends) != 0 || on.Result != `{"result":"done"}` {
					t.Errorf("G2 replay bracket=%t drain count=%d terminal=%+v suspends=%v", sawReplayBracket, drains, last, suspends)
				}
			}
		})
	}
	t.Run("durable-call", func(t *testing.T) {
		trace, events := traceCapture(nil)
		guest := mustWat2Wasm(t, traceDurableCallWat)
		off := runHostTraceGuest(t, guest, nil, 0, nil)
		on := runHostTraceGuest(t, guest, nil, 0, trace)
		compareTraceParity(t, off, on)
		event := traceEvent(t, *events, "core:cleat_call")
		want := mockResponse("catalog", "LookupItem")
		if event.Answer == nil || *event.Answer != want || on.Result != want {
			t.Errorf("call answer %v, guest outcome %q, want %q", event.Answer, on.Result, want)
		}
		var brackets []string
		for i, event := range *events {
			if event.Seq != uint64(i+1) {
				t.Errorf("event %d has sequence %d", i, event.Seq)
			}
			if event.Identity == "core:cleat_log" {
				brackets = append(brackets, event.Bracket)
			}
		}
		if !slices.Equal(brackets, []string{"", "open 0", "close 0", "return"}) {
			t.Errorf("log brackets %q", brackets)
		}
	})
	t.Run("component", testHostTraceComponentOutcome)
	t.Run("packed-stop", testHostTracePackedParity)
}

type traceChildStore struct {
	ChildWorkflowStore
	completed bool
}

func (s traceChildStore) GetChildResult(_ context.Context, id string) (ChildOutcome, error) {
	if id != "child" {
		return ChildOutcome{}, fmt.Errorf("unexpected child %q", id)
	}
	out := ChildOutcome{Completed: s.completed}
	if s.completed {
		out.Result = `"settled"`
	}
	return out, nil
}

func TestHostCallTraceSuspends(t *testing.T) {
	const child = `(module
	  (import "env" "cleat_await_child" (func $await (param i32 i32 i32 i32) (result i64)))
	  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
	  (memory (export "memory") 1)
	  (data (i32.const 64) "child")
	  (func (export "run") (param i32 i32 i32 i32) (result i64)
	    (local $result i64)
	    (local.set $result (call $await (i32.const 64) (i32.const 5) (local.get 2) (local.get 3)))
	    (drop (call $log (i32.const 64) (i32.const 5)))
	    (local.get $result)))`
	const sleep = `(module
	  (import "env" "cleat_sleep" (func $sleep (param i64) (result i64)))
	  (memory (export "memory") 1)
	  (func (export "run") (param i32 i32 i32 i32) (result i64)
	    (drop (call $sleep (i64.const 60000)))
	    (i64.const 4611686018427387904)))`
	for _, tc := range []struct {
		name, wat, target   string
		completed, suspends bool
	}{
		{"pending-child", child, "core:cleat_await_child", false, true},
		{"answered-child", child, "core:cleat_await_child", true, false},
		{"sleep", sleep, "core:cleat_sleep", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace, events := traceCapture(nil)
			out := runHostTraceGuest(t, mustWat2Wasm(t, tc.wat), nil, 0, trace,
				WithChildWorkflowStore(traceChildStore{completed: tc.completed}))
			d := traceEvent(t, *events, tc.target)
			if d.Suspends != tc.suspends {
				t.Errorf("%s suspends = %t, want %t", d.Identity, d.Suspends, tc.suspends)
			}
			for _, other := range *events {
				if other.Identity != tc.target && other.Suspends {
					t.Errorf("unexpected suspends on %s", other.Identity)
				}
			}
			if (out.Suspend != nil) != tc.suspends {
				t.Errorf("execution suspension = %+v, want suspended=%t", out.Suspend, tc.suspends)
			}
			if tc.completed && (out.Result != `"settled"` || d.Answer == nil || *d.Answer != out.Result) {
				t.Errorf("answered child guest outcome %q, trace %+v", out.Result, d)
			}
			if tc.wat == child && !slices.Equal(d.HandleIn, []string{"child"}) {
				t.Errorf("await handle %v, want [child]", d.HandleIn)
			}
		})
	}
}

func TestHostCallTraceFlagSources(t *testing.T) {
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	fixture := read("testdata/hostcalltrace/callbacks.go.txt")
	wit := read("testdata/hostcalltrace/callbacks.wit")
	var rows map[string]bool
	if err := json.Unmarshal(read("testdata/hostcalltrace/returns_word.json"), &rows); err != nil {
		t.Fatal(err)
	}
	check := func(g, w []byte, words map[string]bool) (map[string]HostCallFlagSources, map[string]bool, error) {
		return ClassifyHostCallTraceSourcesForTest(map[string][]byte{"fixture.go": g}, w, words)
	}
	sources, words, err := check(fixture, wit, rows)
	if err != nil {
		t.Fatal(err)
	}
	if !sources["wit:fixture"].Stop || sources["wit:plain"].Stop || !words["wit:packed-stop"] || !words["wit:signed"] || len(words) != 2 {
		t.Fatalf("sources=%+v words=%v", sources, words)
	}
	t.Run("helper", func(t *testing.T) {
		withoutHelper := bytes.ReplaceAll(fixture, []byte("return writeFixture()"), []byte("return nil"))
		plainLayout := bytes.ReplaceAll(wit, []byte("result<string, call-failure>"), []byte("string"))
		got, _, err := check(withoutHelper, plainLayout, rows)
		if err != nil || got["wit:fixture"].Stop {
			t.Fatalf("helper removed: stop=%t err=%v", got["wit:fixture"].Stop, err)
		}
		_, _, err = check(withoutHelper, wit, rows)
		assertTraceSourceError(t, err, "wit:fixture", "Go stop=false", "WIT stop=true")
	})
	t.Run("agreement", func(t *testing.T) {
		rows["wit:packed-stop"] = false
		_, _, err := check(fixture, wit, rows)
		assertTraceSourceError(t, err, "wit:packed-stop", "Go stop=true", "WIT stop=false")
		delete(rows, "wit:packed-stop")
		_, _, err = check(fixture, wit, rows)
		assertTraceSourceError(t, err, "wit:packed-stop", "row presence false")
		rows["wit:packed-stop"] = true
		rows["wit:fixture"] = false
		_, _, err = check(fixture, wit, rows)
		assertTraceSourceError(t, err, "wit:fixture", "row presence true")
	})
	t.Run("returned-slot", func(t *testing.T) {
		real := map[string][]byte{}
		for _, name := range []string{"children.go", "component_cgo.go", "component_callbacks.go", "durablecalls.go", "helpers.go"} {
			real[name] = read(name)
		}
		var layouts []byte
		for _, decl := range hostCallWITFunc.FindAllSubmatch(read("../python-sdk/wit/cleat.wit"), -1) {
			switch string(decl[1]) {
			case "durable-run-detached", "durable-sleep", "durable-now":
				layouts = append(layouts, decl[0]...)
			}
		}
		table := map[string]bool{"wit:durable-run-detached": true, "wit:durable-sleep": false, "wit:durable-now": false}
		got, armed, err := ClassifyHostCallTraceSourcesForTest(real, layouts, table)
		if err != nil || !got["wit:durable-run-detached"].Stop || got["wit:durable-sleep"].Stop || got["wit:durable-now"].Stop || len(armed) != 1 {
			t.Fatalf("real returned slots: sources=%+v armed=%v err=%v", got, armed, err)
		}
	})
}

func assertTraceSourceError(t *testing.T, err error, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("classifier error %v lacks %q", err, part)
		}
	}
}

// The lower and lift share a memory. The guest returns "1" only if the
// canonical result it reads passes the supplied condition.
//
// TWO SPELLINGS OF ONE REFERENCE, on purpose. wasmtime 51's wat parser requires the nested
// `(core memory …)` / `(core func …)` form in canon lift/lower, and legacy `(memory $m "memory")` there is
// refused unless WAST_STRICT_COMPONENT_INDICES=0. The core-instance export below keeps the SHORT form because
// nesting it there is the opposite: `(export "memory" (memory (core memory $m "memory")))` is rejected as an
// unexpected token. Both spellings were measured against the 51 parser, not assumed.
func traceComponentWat(iface, types, declaration, coreSignature, condition string) string {
	return fmt.Sprintf(`(component
	  (import "%s" (instance $host %s %s))
	  (core module $memory
	    (memory (export "memory") 1)
	    (func (export "realloc") (param i32 i32 i32 i32) (result i32) (i32.const 1024)))
	  (core instance $m (instantiate $memory))
	  (alias export $host "probe" (func $probe))
	  (core func $lower (canon lower (func $probe) (memory (core memory $m "memory")) (realloc (core func $m "realloc"))))
	  (core module $guest
	    (import "env" "memory" (memory 1))
	    (import "env" "probe" (func $probe %s))
	    (data (i32.const 3000) "svcbody{}01")
	    (func (export "run") (param i32 i32) (result i32)
	      %s
	      (i32.store (i32.const 2048) (i32.const 0))
	      (i32.store (i32.const 2052) (i32.add (i32.const 3009) (local.get 0)))
	      (i32.store (i32.const 2056) (i32.const 1))
	      (i32.const 2048)))
	  (core instance $env
	    (export "memory" (memory $m "memory"))
	    (export "probe" (func $lower)))
	  (core instance $g (instantiate $guest (with "env" (instance $env))))
	  (type $outcome (variant (case "completed" string) (case "suspended")))
	  (export $outcomeX "run-outcome" (type $outcome))
	  (func $run (param "input" string) (result $outcomeX)
	    (canon lift (core func $g "run") (memory (core memory $m "memory")) (realloc (core func $m "realloc"))))
	  (export "run" (func $run))
	)`, iface, types, declaration, coreSignature, condition)
}

func testHostTraceComponentOutcome(t *testing.T) {
	const id = "wit:durable-call"
	wat := traceComponentWat("cleat:host-calls/durable-call",
		`(type $failed (record (field "code" u32) (field "message" string)))
		(export "call-error" (type $failedX (eq $failed)))
		(type $failure (variant (case "suspended") (case "failed" $failedX)))
		(export "call-failure" (type $failureX (eq $failure)))`,
		`(export "probe" (func (param "service" string) (param "operation" string) (param "input" string)
		  (result (result string (error $failureX)))))`,
		"(param i32 i32 i32 i32 i32 i32 i32)",
		`(call $probe (i32.const 3000) (i32.const 3) (i32.const 3003) (i32.const 4)
		    (i32.const 3007) (i32.const 2) (i32.const 2500))
		  (local.set 0 (i32.and
		    (i32.eq (i32.load8_u (i32.const 2500)) (i32.const 1))
		    (i32.eqz (i32.load8_u (i32.const 2504)))))`)
	wat = traceComponentImport(wat, id)
	guest := mustWat2Wasm(t, wat)
	trace, events := traceCapture(nil)
	trace.FlagSources = map[string]HostCallFlagSources{id: {Stop: true, ABICode: true, Refused: true}}
	off := runHostTraceGuest(t, guest, nil, 0, nil, WithDeferPhase())
	on := runHostTraceGuest(t, guest, nil, 0, trace, WithDeferPhase())
	compareTraceParity(t, off, on)
	d := traceEvent(t, *events, id)
	if on.Result != "1" || !d.Stop || d.StopSource != "call-outcome" || d.Refused == nil || !*d.Refused {
		t.Errorf("component outcome=%q dispatch=%+v", on.Result, d)
	}
	if err := CheckHostCallTraceFlagsForTest(d, trace.FlagSources); err != nil {
		t.Error(err)
	}
	assertTraceSourceError(t, CheckHostCallTraceFlagsForTest(d, nil), id, "dispatch 1", "call-outcome")
}

func traceComponentImport(wat, id string) string {
	name := strings.TrimPrefix(id, "wit:")
	wat = strings.Replace(wat, `(export "probe" (func (`, `(export "`+name+`" (func (`, 1)
	return strings.Replace(wat, `(alias export $host "probe"`, `(alias export $host "`+name+`"`, 1)
}

const tracePackedID = "wit:durable-now"
const tracePackedValue = int64(1<<31 | 7)

func tracePackedGuest(t *testing.T) []byte {
	t.Helper()
	wat := traceComponentWat("cleat:host-calls/durable-sleep", "",
		`(export "probe" (func (result u64)))`, "(result i64)",
		fmt.Sprintf("(local.set 0 (i64.eq (call $probe) (i64.const %d)))", tracePackedValue))
	return mustWat2Wasm(t, traceComponentImport(wat, tracePackedID))
}

func tracePackedClock() EngineOption { return WithWorkflowStartTime(tracePackedValue) }

func testHostTracePackedParity(t *testing.T) {
	guest := tracePackedGuest(t)
	trace, events := traceCapture(map[string]bool{tracePackedID: true})
	off := runHostTraceGuest(t, guest, nil, 0, nil, tracePackedClock())
	on := runHostTraceGuest(t, guest, nil, 0, trace, tracePackedClock())
	compareTraceParity(t, off, on)
	d := traceEvent(t, *events, tracePackedID)
	if on.Result != "1" || !d.Stop || d.StopSource != "word" {
		t.Errorf("packed-stop outcome=%q dispatch=%+v", on.Result, d)
	}
}

func TestHostCallTraceComponentWords(t *testing.T) {
	t.Run("detached", func(t *testing.T) {
		const id = "wit:durable-run-detached"
		wat := traceComponentWat("cleat:host-calls/durable-extended-lifecycle", "",
			`(export "probe" (func (param "name" string) (param "input" string) (result u64)))`,
			"(param i32 i32 i32 i32) (result i64)",
			`(local.set 0 (i64.eq (call $probe (i32.const 3000) (i32.const 3) (i32.const 3007) (i32.const 2)) (i64.const 2147483648)))`)
		trace, events := traceCapture(map[string]bool{id: true})
		children := &countingChildStore{}
		out := runHostTraceGuest(t, mustWat2Wasm(t, traceComponentImport(wat, id)), nil, 0, trace,
			WithDeferPhase(), WithChildWorkflowStore(children))
		d := traceEvent(t, *events, id)
		if out.Result != "1" || !d.Stop || d.StopSource != "word" || d.Refused != nil || len(children.started) != 0 {
			t.Errorf("detached outcome=%q dispatch=%+v started=%v", out.Result, d, children.started)
		}
	})
	t.Run("sleep", func(t *testing.T) {
		const id = "wit:durable-sleep"
		wat := traceComponentWat("cleat:host-calls/durable-sleep", "",
			`(export "probe" (func (param "duration-ms" u64) (result u64)))`,
			"(param i64) (result i64)",
			fmt.Sprintf(`(local.set 0 (i64.eq (call $probe (i64.const 2147483648)) (i64.const %d)))
			  (if (i32.eqz (local.get 0)) (then unreachable))`, packSleepResult(sleepStatusSuspend, 1<<31)))
		trace, events := traceCapture(nil)
		out := runHostTraceGuest(t, mustWat2Wasm(t, traceComponentImport(wat, id)), nil, 0, trace, WithDeferPhase())
		d := traceEvent(t, *events, id)
		if d.Stop || !d.Suspends || out.Suspend == nil {
			t.Errorf("packed sleep suspension=%+v dispatch=%+v", out.Suspend, d)
		}
	})
	t.Run("signed", func(t *testing.T) {
		const id = "wit:durable-acquire-lock"
		wat := traceComponentWat("cleat:host-calls/durable-lock", "",
			`(export "probe" (func (param "key" string) (param "ttl-ms" s64) (result s64)))`,
			"(param i32 i32 i64) (result i64)",
			`(local.set 0 (i64.eq (call $probe (i32.const 3000) (i32.const 3) (i64.const 5000)) (i64.const 2147483648)))`)
		trace, events := traceCapture(map[string]bool{id: true})
		out := runHostTraceGuest(t, mustWat2Wasm(t, traceComponentImport(wat, id)), nil, 0, trace, WithDeferPhase())
		d := traceEvent(t, *events, id)
		if out.Result != "1" || !d.Stop || d.StopSource != "word" {
			t.Errorf("signed outcome=%q dispatch=%+v", out.Result, d)
		}
	})
	t.Run("controls", func(t *testing.T) {
		guest := tracePackedGuest(t)
		for _, rows := range []map[string]bool{nil, {tracePackedID: false}, {"wit:some-other-word": true}} {
			trace, events := traceCapture(rows)
			out := runHostTraceGuest(t, guest, nil, 0, trace, tracePackedClock())
			d := traceEvent(t, *events, tracePackedID)
			if out.Result != "1" || d.Stop {
				t.Errorf("plain word rows=%v outcome=%q dispatch=%+v", rows, out.Result, d)
			}
		}
	})
}

func TestHostCallTraceABI(t *testing.T) {
	t.Run("answer", func(t *testing.T) {
		for _, tc := range []struct {
			name              string
			pointer, capacity string
			answer            *string
		}{
			{"truncated", "(local.get 2)", "(i32.const 3)", new(`{"s`)},
			{"empty", "(local.get 2)", "(i32.const 0)", new("")},
			{"unwritten", "(i32.const -1)", "(i32.const 3)", nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wat := strings.Replace(traceDurableCallWat, "(local.get 2) (local.get 3)", tc.pointer+" "+tc.capacity, 1)
				trace, events := traceCapture(nil)
				runHostTraceGuest(t, mustWat2Wasm(t, wat), nil, 0, trace)
				d := traceEvent(t, *events, "core:cleat_call")
				if (d.Answer == nil) != (tc.answer == nil) || d.Answer != nil && *d.Answer != *tc.answer {
					t.Errorf("%s answer = %v, expected %v", tc.name, d.Answer, tc.answer)
				}
				if d.Refused == nil || *d.Refused || !d.FlagSources.ABICode {
					t.Errorf("expected answered spec-backed dispatch, got %+v", d)
				}
				log := traceEvent(t, *events, "core:cleat_log")
				if log.Refused != nil || log.ABICode != nil {
					t.Errorf("log dispatch without a step has spec results: %+v", log)
				}
			})
		}
	})
	t.Run("handle-list", func(t *testing.T) {
		const wat = `(module
		  (import "env" "cleat_await_all_children" (func $await (param i32 i32 i32 i32) (result i64)))
		  (memory (export "memory") 1)
		  (data (i32.const 64) "[\22b\22,\22a\22,\22b\22]")
		  (func (export "run") (param i32 i32 i32 i32) (result i64)
		    (drop (call $await (i32.const 64) (i32.const 13) (local.get 2) (local.get 3)))
		    (drop (call $await (i32.const 64) (i32.const 1) (local.get 2) (local.get 3)))
		    (drop (call $await (i32.const -1) (i32.const 13) (local.get 2) (local.get 3)))
		    (i64.const 0)))`
		trace, events := traceCapture(nil)
		runHostTraceGuest(t, mustWat2Wasm(t, wat), nil, 0, trace)
		if len(*events) != 4 || !slices.Equal((*events)[0].HandleIn, []string{"b", "a", "b"}) ||
			(*events)[1].HandleIn != nil || (*events)[2].HandleIn != nil {
			t.Errorf("handle list dispatches = %+v", *events)
		}
	})
	t.Run("core-pair", func(t *testing.T) {
		const wat = `(module
		  (import "env" "cleat_wait_for_event_resumable" (func $wait
		    (param i32 i32 i32 i32 i32 i32 i32 i32 i64 i64 i64 i32 i32) (result i64)))
		  (memory (export "memory") 1)
		  (data (i32.const 64) "webhook-ingestawait_webhook{}[\22__evt:payment\22]")
		  (func $target (param i64 i64 i32 i32) (result i64)
		    (call $wait (i32.const 64) (i32.const 14) (i32.const 78) (i32.const 13)
		      (i32.const 91) (i32.const 2) (i32.const 93) (i32.const 17)
		      (i64.const 60000) (local.get 0) (local.get 1) (local.get 2) (local.get 3)))
		  (func (export "run") (param i32 i32 i32 i32) (result i64)
		    (drop (call $target (i64.const 0) (i64.const 3) (i32.const 256) (i32.const 128)))
		    (i64.shl (i64.shr_u (call $target (i64.const %d) (i64.const 3) (local.get 2) (local.get 3))
		      (i64.const 40)) (i64.const 32))))`
		pr := NewPluginRegistry()
		counter := &eventClaimCounter{}
		if err := pr.Register("webhook-ingest", "await_webhook", counter.call); err != nil {
			t.Fatal(err)
		}
		trace, events := traceCapture(nil)
		deadline := traceClock + 60000
		history := fHist()
		history[0].TimestampMs = traceClock
		out := runHostTraceGuest(t, mustWat2Wasm(t, fmt.Sprintf(wat, deadline)), history, 0, trace,
			WithPluginRegistry(pr), WithSignalStore(&awaitWorld{}),
			WithUpdateStore(&fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}))
		checkTracePair(t, *events, "core:cleat_wait_for_event_resumable", deadline)
		if out.Result != fmt.Sprintf("%d,3", deadline) {
			t.Errorf("guest read %q, want the deadline and attempt", out.Result)
		}
	})
	t.Run("component-pair", func(t *testing.T) {
		const id = "wit:durable-wait-for-event-resumable"
		clock := intT
		s := checkISession(t, &clock, &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}, fHist())
		trace, events := traceCapture(nil)
		s.hostCallTrace = &hostCallTrace{options: *trace}
		backend := &wasmtimeBackend{handler: s}
		var scope cbScope
		defer scope.release()
		cb := scope.register(backend, cbTypeWaitForEventResumable, strings.TrimPrefix(id, "wit:"))
		call := func(deadline, attempt int64) string {
			t.Helper()
			args, n, free := cgotestMakeMixedArgs("webhook-ingest", "await_webhook", "{}", checkIClaimNames,
				uint64(60000), uint64(deadline), uint64(attempt))
			defer free()
			result := cgotestAllocResult()
			if err := cgotestGoComponentCallback(cb, args, n, result); err != nil {
				t.Fatal(componentErrorMessage(err))
			}
			kind, payload, code := cgotestReadCallOutcome(result)
			if kind != "failed" || code != 9 {
				t.Fatalf("component result kind=%s code=%d payload=%q", kind, code, payload)
			}
			return payload
		}
		deadline, attempt := checkIParse(t, call(0, 3))
		call(deadline, attempt)
		checkTracePair(t, *events, id, clock+60000)

		// The prefix can still parse as two numbers after the attempted
		// second digit is truncated at the component response ceiling.
		expected := fmt.Sprintf("%d,3", clock+60000)
		withResponseCeiling(t, uint32(len(expected)))
		backend.handler = checkISession(t, &clock, &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}, fHist())
		backend.handler.(*execSession).hostCallTrace = &hostCallTrace{options: *trace}
		if payload := call(0, 31); payload != expected {
			t.Fatalf("truncated component output %q, want %q", payload, expected)
		}
		d := (*events)[len(*events)-1]
		if d.PairOut != nil || d.Answer == nil || *d.Answer != expected {
			t.Errorf("truncated pair dispatch = %s", traceEventJSON(d))
		}

	})
}

func checkTracePair(t *testing.T, events []HostCallTraceEvent, identity string, deadline int64) {
	t.Helper()
	want := HostCallTracePair{Deadline: deadline, Attempt: 3}
	if len(events) < 2 {
		t.Fatalf("pair dispatches missing: %+v", events)
	}
	for i, d := range events[:2] {
		in := want
		if i == 0 {
			in.Deadline = 0
		}
		if d.Identity != identity || d.PairIn == nil || *d.PairIn != in || d.PairOut == nil || *d.PairOut != want ||
			d.ABICode == nil || *d.ABICode != 9 || d.Answer == nil || *d.Answer != fmt.Sprintf("%d,3", deadline) ||
			d.Stop || d.Suspends || d.Refused == nil || *d.Refused {
			t.Errorf("%s dispatch %d = %s, want pair_in=%+v pair_out=%+v and code 9", identity, i, traceEventJSON(d), in, want)
		}
	}
}

func traceEventJSON(d HostCallTraceEvent) string {
	data, _ := json.Marshal(d)
	return string(data)
}

func TestHostCallTraceDisabledAllocations(t *testing.T) {
	s := &execSession{engine: NewEngine(nil, nil, tracePackedClock()), nowMs: tracePackedValue}
	b, err := NewWasmtimeBackend(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(context.Background())
	b.handler = s
	store := wasmtime.NewStore(b.engine)
	defer store.Close()
	linker := wasmtime.NewLinker(b.engine)
	defer linker.Close()
	f := func() int64 { return s.Now(context.Background()) }
	fv := reflect.ValueOf(f)
	// The fetched-base wrapper, including its budget fence.
	before := reflect.MakeFunc(fv.Type(), func(args []reflect.Value) []reflect.Value {
		b.budget.enterHost()
		defer b.budget.leaveHost()
		return fv.Call(args)
	}).Interface()
	if err := linker.FuncWrap("env", "before", before); err != nil {
		t.Fatal(err)
	}
	if err := b.hostFunc(linker, "env", "after", f); err != nil {
		t.Fatal(err)
	}
	measure := func(name string) float64 {
		ext := linker.Get(store, "env", name)
		fn := ext.Func()
		return testing.AllocsPerRun(100, func() {
			if _, err := fn.Call(store); err != nil {
				t.Fatal(err)
			}
		})
	}
	base, untraced := measure("before"), measure("after")
	if untraced > base {
		t.Errorf("core calls allocate %.1f with the option disabled, base %.1f", untraced, base)
	}
	var scope cbScope
	defer scope.release()
	cb := scope.register(b, cbTypeNow, "durable-now")
	slot := cgotestAllocResult()
	component := testing.AllocsPerRun(100, func() {
		if err := cgotestGoComponentCallbackOutcome(cb, slot); err != "" {
			t.Fatal(err)
		}
	})
	if component != 0 {
		t.Errorf("disabled component numeric callback allocates %.1f times", component)
	}
	t.Logf("Go allocations per call: core base %.1f, core disabled %.1f, component disabled %.1f", base, untraced, component)
}

// realClassifierInputs reads what the classifier reads in production: the engine's non-test Go sources, the whole WIT, and the returns_word rows from
// the call table, keyed "wit:"+identities.wit (the raw WIT name, e.g. durable-run-detached).
//
// Run the tests that use it with -count=1. The WIT (`python-sdk/wit/cleat.wit`) and `tests/hostcalls/calls.json` sit outside this package's directory,
// and `go test`'s result cache does not see a change to a file read through `..`: a local run without the flag can print `ok (cached)` against a WIT or
// call table that has drifted from the classifier, which is the drift these tests exist to catch. CI passes -count=1.
func realClassifierInputs(t *testing.T) (goSources map[string][]byte, wit []byte, rows map[string]bool) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no engine sources: %v", err)
	}
	goSources = map[string][]byte{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		goSources[name] = data
	}
	if wit, err = os.ReadFile("../python-sdk/wit/cleat.wit"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../tests/hostcalls/calls.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Calls []struct {
			Call       string `json:"call"`
			Identities struct {
				Wit string `json:"wit"`
			} `json:"identities"`
			ReturnsWord *bool `json:"returns_word"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	rows = map[string]bool{}
	for _, c := range table.Calls {
		if c.ReturnsWord != nil {
			rows["wit:"+c.Identities.Wit] = *c.ReturnsWord
		}
	}
	return goSources, wit, rows
}

// witNumericDeclarations reads the WIT's declarations by matching parentheses, not with the classifier's own regexps: the classifier skips a
// declaration its matcher cannot read, so a count taken from it cannot notice one. It returns the identities that return a bare u64/s64 and those
// that return nothing, and it ignores a world's `export` entry points as the classifier does.
func witNumericDeclarations(t *testing.T, wit []byte) (numeric, void []string) {
	t.Helper()
	var lines []string
	for _, line := range strings.Split(string(wit), "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		lines = append(lines, line)
	}
	text := strings.Join(lines, "\n")
	name := regexp.MustCompile(`([a-z][a-z0-9-]*)\s*:\s*func\s*\(`)
	decls := 0
	for _, loc := range name.FindAllStringSubmatchIndex(text, -1) {
		id := text[loc[2]:loc[3]]
		if strings.HasSuffix(strings.TrimSpace(text[:loc[0]]), "export") {
			continue
		}
		depth, end := 1, loc[1]
		for ; end < len(text) && depth > 0; end++ {
			switch text[end] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		semi := strings.Index(text[end:], ";")
		if depth != 0 || semi < 0 {
			t.Fatalf("WIT declaration %s is not closed", id)
		}
		decls++
		switch result := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text[end:end+semi]), "->")); {
		case result == "u64" || result == "s64":
			numeric = append(numeric, "wit:"+id)
		case strings.TrimSpace(text[end:end+semi]) == "":
			void = append(void, "wit:"+id)
		}
	}
	if decls == 0 {
		t.Fatal("read no WIT declarations")
	}
	return numeric, void
}

// TestHostCallTraceRealTreeAgreement runs the classifier over the real engine and the real WIT, one declaration at a time so a disagreement names its
// identity (the classifier stops at the first it finds, and the full-tree call fails first on whichever sorts earliest), then over the whole surface.
func TestHostCallTraceRealTreeAgreement(t *testing.T) {
	goSources, wit, rows := realClassifierInputs(t)
	numeric, _ := witNumericDeclarations(t, wit)
	inTable := map[string]bool{}
	for id := range rows {
		inTable[id] = true
	}
	for _, id := range numeric {
		if !inTable[id] {
			t.Errorf("%s is a bare u64/s64 in the WIT with no returns_word row in calls.json", id)
		}
		delete(inTable, id)
	}
	for id := range inTable {
		t.Errorf("%s has a returns_word row in calls.json and no bare u64/s64 declaration in the WIT", id)
	}
	if len(numeric) < 20 {
		t.Errorf("read %d numeric WIT declarations, the 20 measured on 2026-12-17 are a floor", len(numeric))
	}
	witText := hostCallWITExportFunc.ReplaceAllString(hostCallWITComment.ReplaceAllString(string(wit), ""), "")
	decls := hostCallWITFunc.FindAllSubmatch([]byte(witText), -1)
	if len(decls) == 0 {
		t.Fatal("the classifier's matcher read no WIT declarations")
	}
	for _, decl := range decls {
		id := "wit:" + string(decl[1])
		t.Run(id, func(t *testing.T) {
			own := map[string]bool{}
			if v, ok := rows[id]; ok {
				own[id] = v
			}
			if _, _, err := ClassifyHostCallTraceSourcesForTest(goSources, decl[0], own); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("whole surface", func(t *testing.T) {
		if _, _, err := ClassifyHostCallTraceSourcesForTest(goSources, wit, rows); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("flipped durable-run-detached", func(t *testing.T) {
		flipped := maps.Clone(rows)
		if !flipped["wit:durable-run-detached"] {
			t.Fatal("the real row for wit:durable-run-detached is not true, so flipping it proves nothing")
		}
		flipped["wit:durable-run-detached"] = false
		_, _, err := ClassifyHostCallTraceSourcesForTest(goSources, wit, flipped)
		assertTraceSourceError(t, err, "wit:durable-run-detached", `Go stop=true (outcome=false, word=true)`, `WIT stop=false (layout="u64")`)
	})
}

// TestHostCallTraceRealTreeDeleteCron pins the void callback separately: a loop over the numeric rows never reaches it.
func TestHostCallTraceRealTreeDeleteCron(t *testing.T) {
	const id = "wit:durable-delete-cron"
	goSources, wit, rows := realClassifierInputs(t)
	_, void := witNumericDeclarations(t, wit)
	if !slices.Contains(void, id) {
		t.Fatalf("%s is not a void declaration in the WIT: %v", id, void)
	}
	if _, ok := rows[id]; ok {
		t.Fatalf("%s is void and must have no returns_word row", id)
	}
	var one []byte
	for _, decl := range hostCallWITFunc.FindAllSubmatch(wit, -1) {
		if "wit:"+string(decl[1]) == id {
			one = decl[0]
		}
	}
	if one == nil {
		t.Fatalf("%s is not in the WIT", id)
	}
	if !voidNoResultSlot[id] {
		t.Fatalf("%s is not in voidNoResultSlot", id)
	}
	sources, words, err := ClassifyHostCallTraceSourcesForTest(goSources, one, nil)
	if err != nil || sources[id].Stop || words[id] {
		t.Fatalf("%s: sources=%+v words=%v err=%v", id, sources[id], words, err)
	}
	t.Run("without the listing", func(t *testing.T) {
		_, _, err := classifyHostCallTraceSources(goSources, one, nil, map[string]bool{})
		assertTraceSourceError(t, err, id, `Go stop=true (outcome=false, word=true)`, `WIT stop=false (layout="")`)
	})
}

// stepFixture is a callback that goes through a step dispatcher with the given spec argument, plus the declarations that follow it.
func stepFixture(specArg, decls string) []byte {
	return []byte(`package engine

var witTypeMap = map[string]map[string]cbType{"fixtures": {"release": cbFixture}}

func goComponentCallback() error {
	switch entry.typ {
	case cbFixture:
		return entry.backend.dispatchFixture()
	}
	return nil
}

func (b *wasmtimeBackend) dispatchFixture() error {
	r := b.handler.Release(ctx, nil, key)
	setResultS64(results, nresults, r)
	return nil
}

func (s *execSession) Release(ctx context.Context, m api.Module, key string) int64 {
	return s.step(ctx, m, ` + specArg + `, stepArgs{})
}

func (s *execSession) step(ctx context.Context, m api.Module, sp *stepSpec, args stepArgs) int64 {
	if refused {
		return callSuspendSentinel
	}
	return 0
}
` + decls)
}

func TestHostCallTraceStepSpecs(t *testing.T) {
	const wit = "interface fixtures {\n    release: func() -> s64;\n}\n"
	rows := map[string]bool{"wit:release": false}
	stops := func(specArg, decls string) error {
		_, _, err := ClassifyHostCallTraceSourcesForTest(map[string][]byte{"fixture.go": stepFixture(specArg, decls)}, []byte(wit), rows)
		return err
	}
	ordinary := `AfterSuspend: func(*stepCtx) int64 { return int64(1) },`
	spec := func(refuse, after, extra string) string {
		return "\nvar releaseStep = stepSpec{\n\tName: \"release\",\n\tRefuse: " + refuse + ",\n\t" + after + "\n" + extra + "}\n"
	}
	if err := stops("&releaseStep", spec("neverRefuse", ordinary, "")); err != nil {
		t.Errorf("never-refused spec with an ordinary AfterSuspend answer: %v", err)
	}
	for _, tc := range []struct{ name, specArg, decls string }{
		{"sentinel in AfterSuspend", "&releaseStep", spec("neverRefuse", "AfterSuspend: func(*stepCtx) int64 { return callSuspendSentinel },", "")},
		{"sentinel in another field", "&releaseStep", spec("neverRefuse", ordinary, "\tDecode: func(*stepCtx, *EventRecord) int64 { return callSuspendSentinel },\n")},
		{"suspendingAwaitResult", "&releaseStep", spec("neverRefuse", ordinary, "\tDecode: func(*stepCtx, *EventRecord) int64 { return suspendingAwaitResult() },\n")},
		{"awaitSuspendOrPark", "&releaseStep", spec("neverRefuse", ordinary, "\tDecode: func(*stepCtx, *EventRecord) int64 { return awaitSuspendOrPark(c) },\n")},
		{"another Refuse", "&releaseStep", spec("stopBeforeNewWorkRefuse", ordinary, "")},
		{"no Refuse", "&releaseStep", "\nvar releaseStep = stepSpec{\n\tName: \"release\",\n\t" + ordinary + "\n}\n"},
		{"no AfterSuspend", "&releaseStep", spec("neverRefuse", "", "")},
		{"nil AfterSuspend", "&releaseStep", spec("neverRefuse", "AfterSuspend: nil,", "")},
		{"spec through a variable", "sp", spec("neverRefuse", ordinary, "")},
		{"spec not recorded", "&otherStep", spec("neverRefuse", ordinary, "")},
		{"not a stepSpec literal", "&releaseStep", "\nvar releaseStep = otherSpec{Refuse: neverRefuse, " + ordinary + "}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertTraceSourceError(t, stops(tc.specArg, tc.decls), "wit:release", "Go stop=true", "WIT stop=false")
		})
	}
}

func TestHostCallTraceVoidCallbacks(t *testing.T) {
	// The delete-cron shape: a void callback that hands a numeric setter the stop word.
	source := func(id string) []byte {
		return []byte(`package engine

var witTypeMap = map[string]map[string]cbType{"fixtures": {"` + id + `": cbFixture}}

func goComponentCallback() error {
	switch entry.typ {
	case cbFixture:
		return entry.backend.dispatchFixture()
	}
	return nil
}

func (b *wasmtimeBackend) dispatchFixture() error {
	setResultU64(results, nresults, callSuspendSentinel)
	return nil
}
`)
	}
	check := func(id, wit string, rows map[string]bool) (map[string]HostCallFlagSources, error) {
		got, _, err := ClassifyHostCallTraceSourcesForTest(map[string][]byte{"fixture.go": source(id)}, []byte("interface fixtures {\n"+wit+"\n}\n"), rows)
		return got, err
	}
	got, err := check("durable-delete-cron", "    durable-delete-cron: func(schedule-id: string);", nil)
	if err != nil || got["wit:durable-delete-cron"].Stop {
		t.Errorf("listed void call: stop=%t err=%v", got["wit:durable-delete-cron"].Stop, err)
	}
	_, err = check("durable-other-void", "    durable-other-void: func(schedule-id: string);", nil)
	assertTraceSourceError(t, err, "wit:durable-other-void", "Go stop=true", `layout=""`)
	got, err = check("durable-delete-cron", "    durable-delete-cron: func(schedule-id: string) -> u64;", map[string]bool{"wit:durable-delete-cron": true})
	if err != nil || !got["wit:durable-delete-cron"].Stop {
		t.Errorf("listed identity on a u64 layout: stop=%t err=%v", got["wit:durable-delete-cron"].Stop, err)
	}
}
