// Package dagrun provides a Directed Acyclic Graph composition model for
// workflows. It allows you to define workflows as a DAG of tasks with
// explicit parent-child dependencies, then execute them using an event-driven
// scheduler built on AwaitAnyChild.
//
// Each task becomes a child workflow. As children complete, newly-unblocked
// dependents are started immediately — the scheduler does not wait for an
// entire topological level to finish before starting the next level.
//
// Run is the same scheduler with hooks: Done (tasks an earlier run finished),
// Cancelled (polled before each start), OnStart (the caller builds each child's
// workflow, input and options) and OnComplete, which classifies a child's end as
// Satisfied, Blocked, Stop, Drain or Abort. It returns a Report with a status for
// every task. ExecuteWithOptions is a call to Run, and with no hook set the two
// make the same host calls in the same order. The running children's run IDs
// are handed to AwaitAnyChild sorted; the engine compares them as a set.
//
// Task.Fn and TaskContext stay because they are exported API: AddTask takes a
// TaskFunc and existing callers pass one, and LoadFromJSON derives WorkflowName
// from a spec's fn name. The executor starts every child by WorkflowName or Name
// and never calls Fn; within this repository only the package's tests call it.
//
// Cancelled written with PollCancellation did not see a cancel after a resume
// on a worker that does not keep the run resident: the first poll after the
// resume, made at the end of recorded history before any recording call had
// run, answered "not cancelled" because the engine was still in replay mode there
// (measured 2026-12-01, cmd/cleat-worker's TestADagRunReportsEveryTaskOnARealWorker;
// fixed by cleat#4691, which reads the store at the end of history and records a
// true answer). A Cancelled that polls a signal with PollSignal stopped
// in every case: PollSignal records no event, and its answer is derived from
// recorded state. See docs/reference/sdk-api.md.
//
// This is a pure library built on existing HostCalls primitives
// (ChildWorkflowWithOptions, AwaitAnyChild). No new WASM imports, no schema
// changes.
//
// dagrun lives in the cleat/ module (guest-side SDK) rather than the root
// module's plugins/dag, and that split is deliberate, not cosmetic.
// TaskContext.H is passed through to every user-written task body, and a
// task body can legitimately call any cleat.HostCalls method — DurableCall,
// Sleep, signals, all of it — not just the two this package itself calls.
// That means TaskContext cannot be narrowed to a small interface without
// breaking callers (the package's tests exercise Task.Fn, and examples/dag
// now passes nil task functions and relies only on the workflow-level Execute).
// So this package needs the full cleat.HostCalls, which makes it
// guest-side code, which belongs in the guest-side module. plugins/dag (the
// root module) keeps only the host-side half: DAGSpec/TaskSpec parsing and
// structural validation, used by `cleat dag validate` and code generation,
// which need no SDK import at all. See plugins/dag's package doc for that
// half and why cmd/cleat only ever needed it.
//
// THIS DIRECTIVE IS LOAD-BEARING AND WAS INERT UNTIL cleat#1617. DAG.Run
// calls h.ChildWorkflowWithOptions and h.AwaitAnyChild, both on a HostCalls the workflow handed in -- so a workflow
// that uses a DAG never NAMES either call, and the usage scan that walks the
// workflow's own source finds neither. This line is what wires them.
//
// It had no effect from here until collectRequirements learned to read
// imported packages: it read only the workflow's own package, which is the one
// place a library's directive can never be. A DAG workflow built clean,
// deployed clean, imported neither host call, and died on its first task with
// "the HostCalls runtime was not initialized".
//
// Since cleat#3803 the build also reads the bodies of the functions a workflow calls (analyzer.DepHostCalls), so a
// workflow that calls DAG.Execute gets these two imports that way as well. This line stays: it declares what the
// package needs whether or not the body scan can attribute a call to it, and
// TestARequiredHostCallIsReadFromAnImportedPackage reads it by itself.
//
//cleat:require ChildWorkflowWithOptions,AwaitAnyChild
package dagrun

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/cleat-team/cleat/cleat"
)

// RawMessage is a raw JSON-encoded value.
//
// This is an alias rather than a defined type, so map[string]RawMessage and
// map[string]json.RawMessage are the same type and callers outside this
// package can construct either.
type RawMessage = json.RawMessage

// Task represents a single node in the DAG.
type Task struct {
	Name    string
	Parents []string
	// Fn is kept for callers that run the task body themselves. The executor
	// never calls it: it starts a child workflow named WorkflowName, or Name.
	Fn           func(ctx *TaskContext) (string, error)
	Priority     int
	WorkflowName string // the workflow name to call (from spec Fn); empty means use Name
	Description  string // from DAG spec, for task creation
	Contract     string // from DAG spec, for task creation
}

// TaskContext provides the task with HostCalls and access to parent outputs.
//
// It is for callers that run a task body themselves (the package's own test
// double; generated code only passes a function to AddTask). The executor starts every child by
// WorkflowName/Name and never calls Task.Fn, so a TaskContext is never built
// by Run or ExecuteWithOptions.
type TaskContext struct {
	H            cleat.HostCalls
	Input        any
	ParentOutput func(parentName string) (string, error)
}

// DAG is a directed acyclic graph of tasks.
type DAG struct {
	tasks   map[string]*Task
	outputs map[string]string // results from the last Execute call
}

// ExecuteOptions controls DAG execution behavior. The zero value, and any nil
// hook, reproduces what ExecuteWithOptions did before the hooks existed:
// every returned result is Satisfied and every error is an Abort.
type ExecuteOptions struct {
	// MaxParallelism limits the number of child workflows that may run
	// concurrently. 0 means unlimited (all ready tasks are started at once).
	MaxParallelism int

	// Done names tasks an earlier run finished. They are not started, are
	// reported StatusDone, and satisfy their dependents whatever the state of
	// their own parents. They have NO output: Output(name) is "" and they are
	// absent from any parent_outputs. A name that is not a task is an error,
	// returned before any host call. With OnStart nil, Run refuses a Done set
	// that would hand a dependent (one without a WorkflowName) a parent_outputs
	// missing a Done parent; set OnStart to build that input yourself.
	Done map[string]bool

	// Cancelled is polled before each start, and only then: not for Done tasks
	// and not while draining. Call the host method INSIDE the closure, as in
	// func() bool { _, found, _ := h.PollSignal("cancel"); return found }: the
	// build finds the host call by reading the call expression, and a missing
	// import makes the poll answer false without saying so. Prefer PollSignal to
	// h.PollCancellation(), which missed a cancel after a resume before cleat#4691
	// (see the package doc).
	Cancelled func() bool

	// OnStart builds a task's child workflow. nil means the start
	// ExecuteWithOptions always made: the workflow named WorkflowName or Name,
	// an input built from Run's input, and options {Priority: task.Priority}.
	OnStart func(t *Task) (Start, error)

	// OnComplete classifies a task's end. It gets the child's result, or the
	// error AwaitAnyChild returned for it, or the error OnStart or the child
	// start returned (then runID is ""). nil means Satisfied on a result and
	// Abort on an error. Satisfied on an error releases the task's dependents
	// with no output from it, so a default parent_outputs lacks that parent.
	OnComplete func(t *Task, runID, result string, err error) Disposition
}

// NewDAG creates a new empty DAG.
func NewDAG() *DAG {
	return &DAG{tasks: make(map[string]*Task)}
}

// AddTask adds a task to the DAG. parents lists the names of tasks that must
// complete before this task starts. Root tasks have no parents.
// priority is an optional scheduling priority (0 = highest, lower values = higher priority).
func (d *DAG) AddTask(name string, parents []string, fn func(ctx *TaskContext) (string, error), priority ...int) *DAG {
	p := 0
	if len(priority) > 0 {
		p = priority[0]
	}
	d.tasks[name] = &Task{Name: name, Parents: parents, Fn: fn, Priority: p}
	return d
}

// Tasks returns a copy of all tasks in the DAG.
func (d *DAG) Tasks() map[string]*Task {
	out := make(map[string]*Task, len(d.tasks))
	for k, v := range d.tasks {
		out[k] = v
	}
	return out
}

// Task returns the named task, or nil if not found.
func (d *DAG) Task(name string) *Task {
	return d.tasks[name]
}

// Output returns the output of the named task after Execute completes.
// Returns the task output and true, or empty string and false if the task
// has no output (either because Execute has not been called or the task
// name is unknown).
func (d *DAG) Output(name string) (string, bool) {
	if d.outputs == nil {
		return "", false
	}
	val, ok := d.outputs[name]
	return val, ok
}

// Execute runs the DAG using the provided HostCalls and input.
// It delegates to ExecuteWithOptions with default options.
//
// input can be:
//   - map[string]RawMessage — per-task inputs keyed by task name
//   - any other value — used as the input for all tasks
func (d *DAG) Execute(h cleat.HostCalls, input any) error {
	return d.ExecuteWithOptions(h, input, ExecuteOptions{})
}

// ExecuteWithOptions runs the DAG with the given options using an
// event-driven scheduler.
//
// Tasks are topologically sorted for validation only. Execution is
// event-driven: ready tasks (all parents satisfied) are started as child
// workflows, and AwaitAnyChild is used to block until at least one
// completes. When a child completes, any newly-unblocked dependents are
// immediately added to the ready queue. This allows DAG execution to
// proceed as fast as dependencies are satisfied, rather than waiting for
// an entire topological level to finish.
//
// MaxParallelism limits how many child workflows may be in-flight at once.
// When 0 (default), all ready tasks are started at once.
//
// input can be:
//   - map[string]RawMessage — per-task inputs keyed by task name
//   - any other value — used as the input for all tasks
func (d *DAG) ExecuteWithOptions(h cleat.HostCalls, input any, opts ExecuteOptions) error {
	_, err := d.Run(h, input, opts)
	return err
}

// sortTasksByPriority sorts tasks by priority (lower = higher priority),
// with name as tiebreaker for determinism.
// Safe to call with a nil or empty slice; nil entries sort to the end.
func sortTasksByPriority(tasks []*Task) {
	sort.Slice(tasks, func(i, j int) bool {
		return taskOrderLess(tasks[i], tasks[j])
	})
}

// insertSortedByPriority inserts a task into a priority-sorted slice.
// Safe to call with a nil or empty tasks slice.
func insertSortedByPriority(tasks []*Task, task *Task) []*Task {
	if task == nil {
		return tasks
	}
	i := sort.Search(len(tasks), func(i int) bool {
		return taskOrderLess(task, tasks[i])
	})
	tasks = append(tasks, nil)
	copy(tasks[i+1:], tasks[i:])
	tasks[i] = task
	return tasks
}

// taskOrderLess is taskLess extended to tolerate nil entries, which sort last.
// (Priority, Name) is a total order, so the sort needs no stability guarantee.
func taskOrderLess(a, b *Task) bool {
	if a == nil || b == nil {
		return a != nil && b == nil
	}
	return taskLess(a, b)
}

// taskLess returns true if a should come before b (lower priority = higher precedence).
func taskLess(a, b *Task) bool {
	if a.Priority != b.Priority {
		return a.Priority < b.Priority
	}
	return a.Name < b.Name
}

// taskInput returns the JSON input for a task, using per-task inputs when
// available. When task.WorkflowName is set, the input is passed through as
// raw JSON without wrapping — the target workflow receives its native input
// format. Otherwise the input is wrapped with task name, input, and parent
// outputs via buildTaskInput.
func (d *DAG) taskInput(task *Task, defaultInput any, perTaskInputs map[string]RawMessage) ([]byte, error) {
	if task.WorkflowName != "" {
		// Pass raw input through — the target workflow expects its own format.
		if raw, ok := perTaskInputs[task.Name]; ok {
			return raw, nil
		}
		// No per-task input; marshal the default input directly.
		if defaultInput != nil {
			if raw, ok := defaultInput.(RawMessage); ok {
				return raw, nil
			}
			return marshalToJSON(defaultInput)
		}
		return []byte("{}"), nil
	}
	// No WorkflowName set — wrap in {task, input, parent_outputs}.
	inp := defaultInput
	if raw, ok := perTaskInputs[task.Name]; ok {
		inp = raw
	}
	return d.buildTaskInput(task, inp)
}

// buildTaskInput constructs the wrapped JSON input for a child workflow task.
func (d *DAG) buildTaskInput(task *Task, input any) ([]byte, error) {
	wrapped := map[string]any{
		"task":           task.Name,
		"input":          input,
		"parent_outputs": d.buildParentOutputs(task, d.outputs),
	}
	return marshalToJSON(wrapped)
}

func (d *DAG) buildParentOutputs(task *Task, outputs map[string]string) map[string]string {
	result := make(map[string]string)
	for _, parent := range task.Parents {
		if output, ok := outputs[parent]; ok {
			result[parent] = output
		}
	}
	return result
}

// marshalToJSON encodes a task input value to JSON.
//
// Map keys are emitted in sorted order by encoding/json. That matters: this
// produces the input recorded in event history and replayed later, so a
// non-deterministic key order would surface as a spurious replay divergence.
// An earlier hand-rolled encoder existed here purely to keep encoding/json out
// of TinyGo builds, and it serialised maps in Go's randomised iteration order.
func marshalToJSON(v any) ([]byte, error) {
	switch val := v.(type) {
	case RawMessage:
		// Pass raw JSON through untouched; an empty value means "no input".
		if len(val) == 0 {
			return []byte("{}"), nil
		}
		return val, nil
	case nil:
		return []byte("{}"), nil
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("dag: cannot marshal %T to JSON: %w", v, err)
		}
		return b, nil
	}
}

// validate checks that all parent references exist and there are no cycles.
func (d *DAG) validate() error {
	for name, task := range d.tasks {
		for _, parent := range task.Parents {
			if _, ok := d.tasks[parent]; !ok {
				return fmt.Errorf("dag: task %s references unknown parent %s", name, parent)
			}
		}
	}
	return nil
}

// TopologicalSort returns tasks grouped by level (Kahn's algorithm).
//
// Within each level, tasks are ordered by priority (lower first), then by
// name: the same order the executor starts ready tasks in. The order does not
// depend on map iteration, so it is identical between a workflow run and its
// replay. A workflow that starts one child per task in level order can rely on
// that: replay hands back the recorded child run IDs in the original order,
// and a level that came out in a different order would pair each run ID with
// another task's name without reporting a divergence.
func (d *DAG) TopologicalSort() ([][]*Task, error) {
	inDegree := make(map[string]int)
	children := make(map[string][]string)

	for name := range d.tasks {
		inDegree[name] = 0
	}
	for name, task := range d.tasks {
		for _, parent := range task.Parents {
			inDegree[name]++
			children[parent] = append(children[parent], name)
		}
	}

	var levels [][]*Task
	var queue []*Task

	// Start with root tasks (in-degree 0).
	for name, degree := range inDegree {
		if degree == 0 {
			queue = append(queue, d.tasks[name])
		}
	}
	sortTasksByPriority(queue)

	for len(queue) > 0 {
		levels = append(levels, queue)
		var nextQueue []*Task

		for _, task := range queue {
			for _, child := range children[task.Name] {
				inDegree[child]--
				if inDegree[child] == 0 {
					nextQueue = append(nextQueue, d.tasks[child])
				}
			}
		}
		sortTasksByPriority(nextQueue)
		queue = nextQueue
	}

	// Check for cycles.
	for _, degree := range inDegree {
		if degree > 0 {
			return nil, fmt.Errorf("dag: cycle detected involving tasks: %v", inDegree)
		}
	}

	return levels, nil
}
