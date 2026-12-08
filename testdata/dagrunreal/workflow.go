// Package dagrunreal is the guest of cleat#4538's real-worker test: a decomposition-shaped
// DAG run by cleat/dagrun's Run, whose leaves are children of this same definition.
//
// Two entry points. Leaf sleeps (durably) and ends in a chosen way; Dag builds the named
// scenario's DAG, runs it with hooks that call host methods, and returns what Run reported.
// The hooks reach cleat_poll_cancellation and cleat_poll_signal only through their own
// bodies, so the build must read those calls inside the closures: the test asserts both
// imports are present.
package dagrunreal

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cleat-team/cleat/cleat"
	"github.com/cleat-team/cleat/cleat/dagrun"
)

type leafIn struct {
	Name    string `json:"name"`
	SleepMs int64  `json:"sleep_ms"`
	Outcome string `json:"outcome"` // "", "failed", "error", "stop", "drain"
}

// Leaf sleeps durably, then ends as its outcome says. A "failed" outcome is a NORMAL
// result: the child succeeds and its result says final_phase "failed".
func Leaf(h cleat.HostCalls, input string) (string, error) {
	var in leafIn
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return "", err
	}
	h.DurableSleepMs(in.SleepMs)
	switch in.Outcome {
	case "error":
		return "", fmt.Errorf("leaf %s: induced error", in.Name)
	case "failed", "stop", "drain":
		return fmt.Sprintf(`{"name":%q,"final_phase":%q}`, in.Name, in.Outcome), nil
	}
	return fmt.Sprintf(`{"name":%q,"final_phase":"done"}`, in.Name), nil
}

type nodeSpec struct {
	name    string
	parents []string
	sleepMs int64
	outcome string
}

// scenarios maps a scenario name to its nodes, as a slice so that nothing ranges over a
// map. Every leaf sleeps for a non-zero time, so no child can finish while its batch is
// still being started.
var scenarios = map[string][]nodeSpec{
	"decomposition": {
		{name: "slow", sleepMs: 10000},
		{name: "fast", sleepMs: 1000},
		{name: "after_fast", parents: []string{"fast"}, sleepMs: 500},
		{name: "prior", sleepMs: 500},
		{name: "after_prior", parents: []string{"prior"}, sleepMs: 200},
		{name: "fails", parents: []string{"fast"}, sleepMs: 300, outcome: "failed"},
		{name: "blocked_a", parents: []string{"fails"}, sleepMs: 300},
		{name: "blocked_b", parents: []string{"blocked_a", "prior"}, sleepMs: 300},
		{name: "errs", sleepMs: 300, outcome: "error"},
		{name: "after_errs", parents: []string{"errs"}, sleepMs: 300},
		{name: "join", parents: []string{"slow", "after_fast", "after_prior"}, sleepMs: 300},
	},
	"chain": {
		{name: "a", sleepMs: 3000},
		{name: "b", parents: []string{"a"}, sleepMs: 300},
		{name: "c", parents: []string{"b"}, sleepMs: 300},
	},
	"stop": {
		{name: "trigger", sleepMs: 300, outcome: "stop"},
		{name: "long1", sleepMs: 60000},
		{name: "long2", sleepMs: 60000},
		{name: "after_long", parents: []string{"long1"}, sleepMs: 300},
	},
	"drain": {
		{name: "trigger", sleepMs: 300, outcome: "drain"},
		{name: "long1", sleepMs: 2000},
		{name: "long2", sleepMs: 2000},
		{name: "after_long", parents: []string{"long1"}, sleepMs: 300},
	},
	"parallel": {
		{name: "r1", sleepMs: 1000}, {name: "r2", sleepMs: 1000}, {name: "r3", sleepMs: 1000}, {name: "r4", sleepMs: 1000},
	},
}

func findNode(nodes []nodeSpec, name string) nodeSpec {
	for _, n := range nodes {
		if n.name == name {
			return n
		}
	}
	return nodeSpec{}
}

type dagIn struct {
	Scenario       string   `json:"scenario"`
	MaxParallelism int      `json:"max_parallelism"`
	Done           []string `json:"done"`
	Cancel         string   `json:"cancel"` // "poll", "signal" or ""
	SleepAfterMs   int64    `json:"sleep_after_ms"`
}

type dagOut struct {
	Status    map[string]dagrun.Status `json:"status"`
	Stopped   bool                     `json:"stopped"`
	Order     []string                 `json:"order"`
	StartedMs map[string]int64         `json:"started_ms"` // diagnostic only: NowMs is the last recorded event's time
	Err       string                   `json:"err"`
}

// Dag runs the scenario's DAG. OnStart starts every node as a Leaf child under the
// TERMINATE close policy; OnComplete classifies a result by its final_phase.
func Dag(h cleat.HostCalls, input string) (string, error) {
	var in dagIn
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return "", err
	}
	nodes, ok := scenarios[in.Scenario]
	if !ok {
		return "", fmt.Errorf("unknown scenario %q", in.Scenario)
	}
	d := dagrun.NewDAG()
	for _, n := range nodes {
		d.AddTask(n.name, n.parents, nil)
	}
	done := map[string]bool{}
	for _, n := range in.Done {
		done[n] = true
	}

	out := dagOut{StartedMs: map[string]int64{}}
	opts := dagrun.ExecuteOptions{
		MaxParallelism: in.MaxParallelism,
		Done:           done,
		OnStart: func(t *dagrun.Task) (dagrun.Start, error) {
			spec := findNode(nodes, t.Name)
			leaf, err := json.Marshal(map[string]any{"__entry_point": "leaf", "name": t.Name, "sleep_ms": spec.sleepMs, "outcome": spec.outcome})
			if err != nil {
				return dagrun.Start{}, err
			}
			out.Order = append(out.Order, t.Name)
			out.StartedMs[t.Name] = h.NowMs()
			return dagrun.Start{
				Workflow: "dagrunreal",
				Input:    string(leaf),
				Options:  cleat.ChildWorkflowOptions{ParentClosePolicy: cleat.ParentClosePolicyTerminate},
			}, nil
		},
		OnComplete: func(t *dagrun.Task, runID, result string, err error) dagrun.Disposition {
			if err != nil {
				return dagrun.Blocked
			}
			var r struct {
				FinalPhase string `json:"final_phase"`
			}
			_ = json.Unmarshal([]byte(result), &r)
			switch r.FinalPhase {
			case "failed":
				return dagrun.Blocked
			case "stop":
				return dagrun.Stop
			case "drain":
				return dagrun.Drain
			}
			return dagrun.Satisfied
		},
	}
	switch in.Cancel {
	case "poll":
		opts.Cancelled = func() bool {
			cancelled, _ := h.PollCancellation()
			return cancelled
		}
	case "signal":
		opts.Cancelled = func() bool {
			_, found, _ := h.PollSignal("dag-cancel")
			return found
		}
	}

	rep, err := d.Run(h, nil, opts)
	out.Status, out.Stopped = rep.Status, rep.Stopped
	if err != nil {
		out.Err = fmt.Sprintf("%v", err)
	}
	if in.SleepAfterMs > 0 {
		h.DurableSleep(time.Duration(in.SleepAfterMs) * time.Millisecond)
	}
	b, merr := json.Marshal(out)
	if merr != nil {
		return "", merr
	}
	return strings.TrimSpace(string(b)), nil
}
