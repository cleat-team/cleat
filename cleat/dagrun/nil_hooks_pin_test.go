package dagrun

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/cleat"
)

// pinScenario is one observable behaviour of the executor with no hooks.
//
// Every want* field is a literal recorded from ExecuteWithOptions BEFORE the
// hooks existed (the test was run on the unchanged code first), so a later
// implementation is held to the old code's behaviour and not to itself.
type pinScenario struct {
	name        string
	build       func() *DAG
	input       any
	maxPar      int
	host        func() *recordingHost
	wantLog     []string
	wantErr     string // exact error text; "" = no error
	wantIs      error  // errors.Is must hold for the returned error
	wantOutputs map[string]string
}

func pinTask(d *DAG, name string, parents []string, prio int, wf string) {
	d.AddTask(name, parents, nil, prio)
	d.tasks[name].WorkflowName = wf
}

var errBoom = errors.New("boom")

// pinScenarios is the table the tests below pick from by name.
var pinScenarios = map[string]pinScenario{
	"order": {
		build: func() *DAG {
			d := NewDAG()
			pinTask(d, "a", nil, 0, "")
			pinTask(d, "b", nil, 1, "")
			pinTask(d, "w", nil, 2, "wf-w")
			pinTask(d, "c", []string{"a"}, 0, "")
			pinTask(d, "d", []string{"a"}, 0, "")
			pinTask(d, "e", []string{"c", "d"}, 0, "")
			return d
		},
		input: map[string]RawMessage{"a": RawMessage(`{"x":1}`), "w": RawMessage(`{"raw":true}`)},
		host:  func() *recordingHost { return newRecordingHost("b", "a", "c", "d", "wf-w", "e") },
	},
	"failed-phase": {
		build: func() *DAG {
			d := NewDAG()
			pinTask(d, "a", nil, 0, "")
			pinTask(d, "b", []string{"a"}, 0, "")
			return d
		},
		input: nil,
		host: func() *recordingHost {
			h := newRecordingHost("a", "b")
			h.ends["a"] = scriptedEnd{result: `{"final_phase":"failed"}`}
			return h
		},
	},
	"child-error": {
		build: func() *DAG {
			d := NewDAG()
			pinTask(d, "x", nil, 0, "")
			pinTask(d, "y", nil, 1, "")
			pinTask(d, "z", []string{"y"}, 0, "")
			return d
		},
		input: nil,
		host: func() *recordingHost {
			h := newRecordingHost("x", "y", "z")
			h.ends["x"] = scriptedEnd{err: errBoom}
			return h
		},
	},
	"start-error": {
		build: func() *DAG {
			d := NewDAG()
			pinTask(d, "w1", nil, 0, "")
			pinTask(d, "x", []string{"w1"}, 0, "")
			pinTask(d, "y", []string{"x"}, 0, "")
			return d
		},
		input: nil,
		host: func() *recordingHost {
			h := newRecordingHost("w1", "x", "y")
			h.startErr["x"] = errors.New("refused")
			return h
		},
	},
	"max-parallelism": {
		build: func() *DAG {
			d := NewDAG()
			for _, n := range []string{"r1", "r2", "r3", "r4"} {
				pinTask(d, n, nil, 0, "")
			}
			return d
		},
		input:  nil,
		maxPar: 2,
		host:   func() *recordingHost { return newRecordingHost("r2", "r1", "r3", "r4") },
	},
	"unknown-run-id": {
		build: func() *DAG {
			d := NewDAG()
			pinTask(d, "a", nil, 0, "")
			return d
		},
		input: nil,
		host: func() *recordingHost {
			h := newRecordingHost("a")
			h.unknownAnswer = "run-99"
			return h
		},
	},
}

// runPin runs one scenario through exec and asserts its literals.
func runPin(t *testing.T, name string, exec func(*DAG, cleat.HostCalls, any, ExecuteOptions) error) {
	t.Helper()
	sc, ok := pinScenarios[name]
	if !ok {
		t.Fatalf("no pin scenario %q", name)
	}
	want, ok := pinWants[name]
	if !ok {
		t.Fatalf("no recorded want for scenario %q", name)
	}
	d := sc.build()
	rh := sc.host()
	err := exec(d, rh.hostCalls(), sc.input, ExecuteOptions{MaxParallelism: sc.maxPar})
	got := ""
	if err != nil {
		got = err.Error()
	}
	if got != want.err {
		t.Errorf("error = %q, want %q", got, want.err)
	}
	if want.is != nil && !errors.Is(err, want.is) {
		t.Errorf("errors.Is(%v, %v) = false", err, want.is)
	}
	if !reflect.DeepEqual(rh.log, want.log) {
		t.Errorf("host calls differ\n got:\n  %s\nwant:\n  %s", strings.Join(rh.log, "\n  "), strings.Join(want.log, "\n  "))
	}
	for task, w := range want.outputs {
		if v, ok := d.Output(task); !ok || v != w {
			t.Errorf("Output(%q) = %q, %v; want %q", task, v, ok, w)
		}
	}
	for _, task := range want.noOutput {
		if v, ok := d.Output(task); ok {
			t.Errorf("Output(%q) = %q, want none", task, v)
		}
	}
}

type pinWant struct {
	err      string
	is       error
	log      []string
	outputs  map[string]string
	noOutput []string
}

func execOld(d *DAG, h cleat.HostCalls, in any, o ExecuteOptions) error {
	return d.ExecuteWithOptions(h, in, o)
}

func TestExecuteWithOptionsNilHooksStartOrderInputsAndHostCalls(t *testing.T) {
	runPin(t, "order", execOld)
}

// TestExecuteWithOptionsTreatsAFailedPhaseResultAsSatisfied pins what the hooks
// change: a child whose NORMAL result says final_phase "failed" counts as
// satisfied, so its dependent is started. READ: dagrun.go ExecuteWithOptions,
// after AwaitAnyChild, "d.outputs[task.Name] = result" and the dependents loop
// under it never look at the result's content.
func TestExecuteWithOptionsTreatsAFailedPhaseResultAsSatisfied(t *testing.T) {
	runPin(t, "failed-phase", execOld)
}

func TestExecuteWithOptionsAbortsTheWholeDAGOnAChildError(t *testing.T) {
	runPin(t, "child-error", execOld)
}

func TestExecuteWithOptionsStartErrorText(t *testing.T) {
	runPin(t, "start-error", execOld)
}

// The window is: start, start, await, start, await, start. At most two
// children are running at once.
func TestExecuteWithOptionsMaxParallelismKeepsAtMostTwoRunning(t *testing.T) {
	runPin(t, "max-parallelism", execOld)
}

func TestExecuteWithOptionsUnknownCompletedRunID(t *testing.T) {
	runPin(t, "unknown-run-id", execOld)
}

// pinWants are the literals, recorded from the UNCHANGED ExecuteWithOptions.
//
// Two things in them are today's behaviour and are pinned on purpose even
// though neither is attractive: a task without a per-task input gets the whole
// per-task map as its "input", and AwaitAnyChild's ids reached the host in map
// order in the code these literals were recorded from (Run sorts them now, and
// the recording host sorts them too, so the pin is on the set).
var pinWants = map[string]pinWant{
	"order": {
		log: []string{
			`start a {"input":{"x":1},"parent_outputs":{},"task":"a"} v=0 pcp= prio=0`,
			`start b {"input":{"a":{"x":1},"w":{"raw":true}},"parent_outputs":{},"task":"b"} v=0 pcp= prio=1`,
			`start wf-w {"raw":true} v=0 pcp= prio=2`,
			`await [run-1 run-2 run-3]`,
			`await [run-1 run-3]`,
			`start c {"input":{"a":{"x":1},"w":{"raw":true}},"parent_outputs":{"a":"{\"r\":\"a\"}"},"task":"c"} v=0 pcp= prio=0`,
			`start d {"input":{"a":{"x":1},"w":{"raw":true}},"parent_outputs":{"a":"{\"r\":\"a\"}"},"task":"d"} v=0 pcp= prio=0`,
			`await [run-3 run-4 run-5]`,
			`await [run-3 run-5]`,
			`start e {"input":{"a":{"x":1},"w":{"raw":true}},"parent_outputs":{"c":"{\"r\":\"c\"}","d":"{\"r\":\"d\"}"},"task":"e"} v=0 pcp= prio=0`,
			`await [run-3 run-6]`,
			`await [run-6]`,
		},
		outputs: map[string]string{"a": `{"r":"a"}`, "b": `{"r":"b"}`, "c": `{"r":"c"}`, "d": `{"r":"d"}`, "e": `{"r":"e"}`, "w": `{"r":"wf-w"}`},
	},
	"failed-phase": {
		log: []string{
			`start a {"input":null,"parent_outputs":{},"task":"a"} v=0 pcp= prio=0`,
			`await [run-1]`,
			`start b {"input":null,"parent_outputs":{"a":"{\"final_phase\":\"failed\"}"},"task":"b"} v=0 pcp= prio=0`,
			`await [run-2]`,
		},
		outputs: map[string]string{"a": `{"final_phase":"failed"}`, "b": `{"r":"b"}`},
	},
	"child-error": {
		err: `dag: task "x" failed: boom`,
		is:  errBoom,
		log: []string{
			`start x {"input":null,"parent_outputs":{},"task":"x"} v=0 pcp= prio=0`,
			`start y {"input":null,"parent_outputs":{},"task":"y"} v=0 pcp= prio=1`,
			`await [run-1 run-2]`,
		},
		noOutput: []string{"x", "y", "z"},
	},
	"start-error": {
		err: `dag: failed to start child workflow x: refused`,
		log: []string{
			`start w1 {"input":null,"parent_outputs":{},"task":"w1"} v=0 pcp= prio=0`,
			`await [run-1]`,
			`start x {"input":null,"parent_outputs":{"w1":"{\"r\":\"w1\"}"},"task":"x"} v=0 pcp= prio=0`,
		},
	},
	"max-parallelism": {
		log: []string{
			`start r1 {"input":null,"parent_outputs":{},"task":"r1"} v=0 pcp= prio=0`,
			`start r2 {"input":null,"parent_outputs":{},"task":"r2"} v=0 pcp= prio=0`,
			`await [run-1 run-2]`,
			`start r3 {"input":null,"parent_outputs":{},"task":"r3"} v=0 pcp= prio=0`,
			`await [run-1 run-3]`,
			`start r4 {"input":null,"parent_outputs":{},"task":"r4"} v=0 pcp= prio=0`,
			`await [run-3 run-4]`,
			`await [run-4]`,
		},
	},
	"unknown-run-id": {
		err: `dag: internal error: completed child "run-99" not found in running set`,
		log: []string{
			`start a {"input":null,"parent_outputs":{},"task":"a"} v=0 pcp= prio=0`,
			`await [run-1]`,
		},
	},
}
