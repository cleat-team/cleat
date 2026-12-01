package dagrun

import (
	"fmt"
	"sort"

	"github.com/cleat-team/cleat/cleat"
)

// Start says how to start one task's child workflow. OnStart returns it.
type Start struct {
	// Workflow is the child workflow's name. "" means t.WorkflowName, or t.Name
	// when that is empty too.
	Workflow string
	// Input is the child's input JSON. "" means "{}".
	Input string
	// Options are used as given. t.Priority is NOT merged in: set
	// Options.Priority if the child should carry it.
	Options cleat.ChildWorkflowOptions
}

// Disposition is what OnComplete says a task's end means.
//
// The zero value is Satisfied, so an OnComplete with a path that returns a
// Disposition it never assigned releases the task's dependents. Return a
// disposition on every path.
//
// Stop, Drain and Abort always record the TRIGGERING task as StatusFailed, even
// when its own result was a success. A caller cannot say "this child succeeded,
// now stop": the child is reported failed and its dependents not_started. A
// caller that reports an end for every task from the Report should keep its own
// record of that child's result.
type Disposition int

const (
	// Satisfied: the task is done (StatusDone) and its dependents may run.
	Satisfied Disposition = iota
	// Blocked: the task is StatusFailed. Its dependents, and theirs, are
	// StatusBlocked and never start. The rest of the DAG keeps running.
	Blocked
	// Stop: the task is StatusFailed. Start nothing more and return at once.
	// Children still running are left to their ParentClosePolicy, and are
	// reported StatusRunning. Report.Stopped is true.
	Stop
	// Drain: the task is StatusFailed. Start nothing more, await every running
	// child, and return. Report.Stopped is true.
	//
	// OnComplete IS called for each child that ends during the drain, in the
	// order AwaitAnyChild answers them, so the caller records every end. During
	// the drain Satisfied marks the task done and Blocked marks it failed with
	// its dependents blocked, but nothing is started, so a dependent that a
	// Satisfied released stays not_started. A further Drain does nothing, Stop
	// returns at once with the rest still running, and Abort returns its error.
	// Cancelled is not polled during a drain. A drain makes no kind of host call
	// the main loop does not make, so replaying it makes the same calls.
	Drain
	// Abort: the task is StatusFailed. Return an error at once; running
	// children are left to their ParentClosePolicy, as an error return does.
	Abort
)

// Status is where one task ended up in a Report.
type Status string

const (
	// StatusDone: the task was in Done, or OnComplete said Satisfied.
	StatusDone Status = "done"
	// StatusFailed: the task was started (or failed to start) and OnComplete
	// answered anything but Satisfied.
	StatusFailed Status = "failed"
	// StatusBlocked: never started, because an ancestor was classified Blocked.
	StatusBlocked Status = "blocked"
	// StatusRunning: started and not awaited when Run returned.
	StatusRunning Status = "running"
	// StatusNotStarted: never started, because Run stopped first.
	StatusNotStarted Status = "not_started"
)

// Report is what Run returns: where every task ended up.
type Report struct {
	// Status has one entry per task whenever validation passed, including when
	// Run returns an error. It is nil when validation failed.
	Status map[string]Status
	// Stopped is true when Cancelled answered true, or a disposition was Stop
	// or Drain.
	Stopped bool
}

// Run executes the DAG like ExecuteWithOptions, with the hooks in opts, and
// reports where every task ended up. With no hooks set it makes the same host
// calls, in the same order, as ExecuteWithOptions always did, and
// ExecuteWithOptions is a call to it.
//
// input is what ExecuteWithOptions takes: the default start builds each
// child's input from it. A caller with an OnStart builds every input itself and
// passes nil.
//
// Every hook runs in the workflow, between host calls, so it must be
// deterministic: the same recorded answers must lead it to the same result on
// replay. A host call a hook makes is recorded where the executor calls the
// hook.
func (d *DAG) Run(h cleat.HostCalls, input any, opts ExecuteOptions) (Report, error) {
	if err := d.validate(); err != nil {
		return Report{}, err
	}
	if _, err := d.TopologicalSort(); err != nil {
		return Report{}, err
	}
	names := make([]string, 0, len(d.tasks))
	for name := range d.tasks {
		names = append(names, name)
	}
	sort.Strings(names)

	var doneNames []string
	for name := range opts.Done {
		if opts.Done[name] {
			doneNames = append(doneNames, name)
		}
	}
	sort.Strings(doneNames)
	for _, name := range doneNames {
		if d.tasks[name] == nil {
			return Report{}, fmt.Errorf("dag: Done names unknown task %q", name)
		}
	}
	if opts.OnStart == nil {
		// The default start hands a task without a WorkflowName the outputs of
		// its parents. A Done task has none, so the input would silently miss one.
		for _, name := range names {
			t := d.tasks[name]
			if opts.Done[name] || t.WorkflowName != "" {
				continue
			}
			parents := append([]string(nil), t.Parents...)
			sort.Strings(parents)
			for _, p := range parents {
				if opts.Done[p] {
					return Report{}, fmt.Errorf("dag: task %q would get parent_outputs without Done parent %q; set OnStart to build its input", name, p)
				}
			}
		}
	}

	d.outputs = make(map[string]string)

	perTaskInputs, _ := input.(map[string]RawMessage)
	if perTaskInputs == nil {
		// Also accept map[string]string as a convenience for callers holding
		// pre-encoded JSON strings.
		if strMap, ok := input.(map[string]string); ok {
			perTaskInputs = make(map[string]RawMessage, len(strMap))
			for k, v := range strMap {
				perTaskInputs[k] = RawMessage(v)
			}
		}
	}

	status := make(map[string]Status, len(d.tasks))
	unsatisfied := make(map[string]int, len(d.tasks))
	dependents := make(map[string][]string, len(d.tasks))
	for _, name := range names {
		task := d.tasks[name]
		unsatisfied[name] = len(task.Parents)
		for _, parent := range task.Parents {
			dependents[parent] = append(dependents[parent], name)
		}
	}

	var ready []*Task
	// satisfy releases the dependents of a finished task. A task that already
	// has a status (a Done one) is never queued.
	satisfy := func(name string) {
		for _, dep := range dependents[name] {
			unsatisfied[dep]--
			if unsatisfied[dep] == 0 {
				if _, has := status[dep]; !has {
					ready = insertSortedByPriority(ready, d.tasks[dep])
				}
			}
		}
	}
	// block marks every not-yet-decided descendant blocked. It stops at a task
	// that has a status, so a Done task is never blocked and passes no block on.
	var block func(name string)
	block = func(name string) {
		for _, dep := range dependents[name] {
			if _, has := status[dep]; !has {
				status[dep] = StatusBlocked
				block(dep)
			}
		}
	}

	for _, name := range doneNames {
		status[name] = StatusDone
	}
	for _, name := range names {
		if unsatisfied[name] == 0 {
			if _, has := status[name]; !has {
				ready = insertSortedByPriority(ready, d.tasks[name])
			}
		}
	}
	for _, name := range doneNames {
		satisfy(name)
	}

	maxParallel := opts.MaxParallelism
	if maxParallel <= 0 {
		maxParallel = len(d.tasks)
	}
	onComplete := opts.OnComplete
	if onComplete == nil {
		onComplete = func(_ *Task, _, _ string, err error) Disposition {
			if err != nil {
				return Abort
			}
			return Satisfied
		}
	}

	rep := Report{}
	running := make(map[string]*Task) // runID -> task
	draining := false

	finish := func() {
		for _, t := range running {
			status[t.Name] = StatusRunning
		}
		for _, name := range names {
			if _, has := status[name]; !has {
				status[name] = StatusNotStarted
			}
		}
		rep.Status = status
	}

	// apply acts on a disposition. It returns true, with the error to return,
	// when Run must return now. abortErr is the error an Abort returns; nil
	// means "aborted by OnComplete".
	apply := func(t *Task, disp Disposition, abortErr error) (bool, error) {
		switch disp {
		case Satisfied:
			status[t.Name] = StatusDone
			satisfy(t.Name)
		case Blocked:
			status[t.Name] = StatusFailed
			block(t.Name)
		case Stop:
			status[t.Name] = StatusFailed
			rep.Stopped = true
			return true, nil
		case Drain:
			status[t.Name] = StatusFailed
			rep.Stopped = true
			draining = true
		case Abort:
			status[t.Name] = StatusFailed
			if abortErr == nil {
				abortErr = fmt.Errorf("dag: task %q: aborted by OnComplete", t.Name)
			}
			return true, abortErr
		default:
			status[t.Name] = StatusFailed
			return true, fmt.Errorf("dag: task %q: OnComplete returned unknown disposition %d", t.Name, int(disp))
		}
		return false, nil
	}

	for len(ready) > 0 || len(running) > 0 {
		// Start as many ready tasks as the parallelism limit allows, unless a
		// Drain said to start nothing more.
		for !draining && len(ready) > 0 && len(running) < maxParallel {
			task := ready[0]
			ready = ready[1:]

			if opts.Cancelled != nil && opts.Cancelled() {
				rep.Stopped = true
				finish()
				return rep, nil
			}

			var (
				runID    string
				err      error
				abortErr error
			)
			st, err := d.startFor(task, input, perTaskInputs, opts.OnStart)
			if err != nil {
				abortErr = err
				if opts.OnStart != nil {
					abortErr = fmt.Errorf("dag: task %q: OnStart: %w", task.Name, err)
				}
			} else {
				runID, err = h.ChildWorkflowWithOptions(st.Workflow, st.Input, st.Options)
				if err != nil {
					abortErr = fmt.Errorf("dag: failed to start child workflow %s: %v", task.Name, err)
				}
			}
			if err != nil {
				if stop, rerr := apply(task, onComplete(task, "", "", err), abortErr); stop {
					finish()
					return rep, rerr
				}
				continue
			}
			running[runID] = task
		}

		if len(running) == 0 {
			break
		}

		// Collect the run IDs for AwaitAnyChild, sorted. The engine compares
		// them as a set and polls them in sorted order, so the order the guest
		// passes is not recorded; sorting makes the guest's own call the same
		// on every run.
		runIDs := make([]string, 0, len(running))
		for rid := range running {
			runIDs = append(runIDs, rid)
		}
		sort.Strings(runIDs)

		completedRunID, result, awaitErr := h.AwaitAnyChild(runIDs)
		task := running[completedRunID]
		if task == nil {
			finish()
			if awaitErr != nil {
				return rep, fmt.Errorf("dag: await any child failed: %w", awaitErr)
			}
			return rep, fmt.Errorf("dag: internal error: completed child %q not found in running set", completedRunID)
		}
		delete(running, completedRunID)

		var abortErr error
		if awaitErr != nil {
			// Name the task: AwaitAnyChild returns the run ID alongside the
			// error, and a bare "await any child failed" does not say which of
			// twenty tasks it was. %w so a caller can still match the child's
			// own error.
			abortErr = fmt.Errorf("dag: task %q failed: %w", task.Name, awaitErr)
		} else {
			d.outputs[task.Name] = result
		}
		if stop, rerr := apply(task, onComplete(task, completedRunID, result, awaitErr), abortErr); stop {
			finish()
			return rep, rerr
		}
	}

	finish()
	return rep, nil
}

// startFor builds the Start for a task: from OnStart when set, else the start
// ExecuteWithOptions always made. The error from the default path is an
// input-building error and is returned unwrapped.
func (d *DAG) startFor(task *Task, defaultInput any, perTaskInputs map[string]RawMessage, onStart func(*Task) (Start, error)) (Start, error) {
	var st Start
	if onStart != nil {
		var err error
		if st, err = onStart(task); err != nil {
			return Start{}, err
		}
	} else {
		inputJSON, err := d.taskInput(task, defaultInput, perTaskInputs)
		if err != nil {
			return Start{}, err
		}
		st.Input = string(inputJSON)
		st.Options = cleat.ChildWorkflowOptions{Priority: task.Priority}
	}
	if st.Workflow == "" {
		st.Workflow = task.WorkflowName
		if st.Workflow == "" {
			st.Workflow = task.Name
		}
	}
	if st.Input == "" {
		st.Input = "{}"
	}
	return st, nil
}
