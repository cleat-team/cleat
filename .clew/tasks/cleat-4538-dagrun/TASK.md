cleat#4538: dagrun extension points (Done, Cancelled, OnStart, OnComplete with a Disposition, a Report), with a real-engine test

Build the change for cleat#4538 as the contract below describes. The issue is copied here as it stood when this task was written.

## The issue: #4538, dagrun: give the event-driven executor extension points (OnStart, OnComplete disposition, Done, Cancelled, a report), so orchestrators stop writing level loops

**Problem.** `cleat/dagrun`'s `ExecuteWithOptions` is an event-driven ready-queue scheduler: it starts a task as soon as its own parents are done. But it has no extension points (`ExecuteOptions` holds only `MaxParallelism`, `cleat/dagrun/dagrun.go:88-92`), so a real orchestrator can't use it, writes its own loop instead, and the simple loop to write is level by level. clew's `clew-decompose` does exactly this (`workflows/decompose/workflow.go:63`, "runs the DAG level by level"). So a subtask whose parents are done waits for its whole level.

**What a caller like clew-decompose needs, and dagrun can't do:**
- **A child's normal result can mean "failed".** clew's leaf tasks return `{"final_phase":"failed"|"blocked"|...}` as a result, not an error. dagrun treats any returned result as satisfied, so that child's dependents would run (`dagrun.go:256-266`).
- **One failure blocks only its own dependents.** dagrun turns any child error into an abort of the whole DAG.
- **Per-child start.** The caller builds each child's workflow name, input and *options*. clew needs `ParentClosePolicyTerminate`; `startChild` sets only `Priority` (`dagrun.go:276-295`).
- **Resume:** skip nodes an earlier run finished, and let them satisfy their dependents.
- **Cancellation:** poll before each start.
- **A per-task report** (done / failed / blocked / running / not started): clew reports an end event for every node that never started.

**Proposal** (backward compatible: nil hooks reproduce today's behaviour, Satisfied on a result and Abort on an error):
```go
type ExecuteOptions struct {
	MaxParallelism int
	Done       map[string]bool                                         // finished by an earlier run: not started, satisfy dependents
	Cancelled  func() bool                                             // polled before each start (e.g. h.PollCancellation)
	OnStart    func(t *Task) (Start, error)                            // Start{Workflow, Input, Options ChildWorkflowOptions}
	OnComplete func(t *Task, runID, result string, err error) Disposition // also called when OnStart/start fails (runID "")
}
// Satisfied: dependents may run. Blocked: block dependents transitively, keep running the rest.
// Stop: start nothing more and return (running children follow their ParentClosePolicy).
// Drain: start nothing more, await the running children, then return. Abort: return an error.
func (d *DAG) Run(h cleat.HostCalls, opts ExecuteOptions) (Report, error) // Report{Status map[string]Status, Stopped bool}
```

**Feasibility, measured.** I prototyped this as a copy of dagrun's scheduler plus the hooks, and ran it on a `release/v0.6.0` worker (`70e51029`). It needs no engine change and no new host calls: only `ChildWorkflowWithOptions`, `AwaitAnyChild` and `PollCancellation`. `AwaitAnyChild` compares its run IDs as a set and polls them in sorted order (`engine/children.go:536-620`), and every hook runs between host calls in an order fixed by the recorded answers, so replay is deterministic.

| Scenario | Result |
|---|---|
| An 11-node, clew-shaped DAG: unequal roots, a child returning `final_phase:"failed"` with transitive dependents, an erroring child, a `Done` root | `after_fast` started at +1.1 s while its level-mate `slow` ran until +10.0 s. The failed child's two dependents, including one that also depended on a done node, were `blocked`. The erroring child blocked its dependent and didn't abort the DAG. The `Done` root was skipped and its dependent started at once. |
| The same, with the worker killed and restarted at +4 s | Identical statuses and start order; done at +12.1 s. |
| A cooperative `POST /cancel` at +1 s | `Cancelled()` was true before the next start: 1 done, 2 not started, `stopped=true`. |
| `MaxParallelism=2` over 4 roots | Started in pairs. |

The worker log has 0 divergence lines. Not prototyped: `Drain`, and checking that running children are terminated on `Stop` (that's existing close-policy behaviour).

**Also needed: a real-engine test.** dagrun's executor is tested today only against `cleattest`, plus one engine unit test of `AwaitAnyChild` set order (`engine/children_test.go:869`). Nothing runs it on a worker across suspends and a restart. The prototype's scenarios would make a good integration test.

**Small cleanups found on the way:**
- `Task.Fn` and `TaskContext` aren't used by `ExecuteWithOptions`, which starts children by `WorkflowName`/`Name`. Document that, or drop them.

Consumer: clew-decompose, cleat-team/clew#765.


## For this task

**Deliverable: one PR to `develop`** (`Closes #4538`; milestone 0.7.0) that gives `cleat/dagrun`'s event-driven executor the extension points the issue proposes, with the tests the issue asks for. Its consumer, a clew workflow, adopts it in a later, separate change: **this task changes nothing outside this repository.**

**What to build:**
1. **The hooks, as the issue proposes** (re-read `cleat/dagrun/dagrun.go` at your head: the line numbers in the issue are from another commit): `Done`, `Cancelled`, `OnStart` and `OnComplete` on `ExecuteOptions`, the `Disposition` values `Satisfied`, `Blocked`, `Stop`, `Drain` and `Abort`, and a `Report` with a per-task status and a `Stopped` flag, returned by a `Run` on the DAG. **`ExecuteWithOptions` keeps working and keeps its signature.** The prototype below is **a starting point**: it is a copy of the scheduler with the hooks, MEASURED only on the issue's four scenarios, on another release. It does not implement `Drain`, and it is not the code: read it against the real scheduler, and say where you differ and why.
2. **Nil hooks reproduce today's behaviour exactly, and a test pins it.** Write this test **first**, run it on the code **before** your change and show it green (MEASURED), then show it green after. It pins what is observable: the order children start in, the inputs they get, what the executor returns for a result and for an error (an error aborts the whole DAG), and the host calls made, in order (use the recording the test harness gives you). **It must also pin what `ExecuteWithOptions` does with a child that returns `final_phase:"failed"` as a NORMAL result:** today that counts as satisfied and the child's dependents run (the issue says so; read `dagrun.go` to confirm and mark it READ). That is the behaviour the hooks change, so nil hooks must keep it, and a reviewer will look for this case: name the test. A "pins today's behaviour" test that was never run on today's code is UNMEASURED.
3. **`Drain` is built and tested.** The prototype did not do it, so it is UNMEASURED until you measure it. Meaning, from the issue: start nothing more, await the running children, then return. **Decide, document and test** (a) whether `OnComplete` is called for each child that ends during the drain (it should be, so the caller can record each end) and what a disposition returned then means, (b) the order, and (c) that a replay of a drained run makes the same calls. Say what you decided and why.
4. **`Stop` terminates running children through the existing close policy, and a test shows it on a real engine.** The issue marks this as not verified. Read how a child's `ParentClosePolicy` takes effect when the parent closes, then measure: start children with `ParentClosePolicyTerminate`, `Stop` while some are running, let the parent finish, and read the children's end states from the engine. If it does not terminate them, that is a finding: say so in the PR, do not paper over it.
5. **The real-engine integration test the issue asks for.** The executor is tested today only against the test double and one engine unit test of `AwaitAnyChild`'s set order. Add a test that runs on a **worker**, across suspends, with these scenarios from the issue (all MEASURED by the prototype on another release; you measure them on this code): an 11-node DAG shaped like a decomposition (unequal roots; a child whose normal result means "failed", with transitive dependents; a child that returns an error; a `Done` root); **the same with the worker killed and restarted partway** (identical statuses and start order); **a cooperative cancel** (the next start does not happen; `Stopped` is true); and **`MaxParallelism` of 2 over 4 roots** (started in pairs). Read how the repository's existing worker-level tests start a worker and kill it, and reuse that. **Do not start MySQL or SQL Server.**
6. **`Task.Fn` and `TaskContext`:** the issue notes `ExecuteWithOptions` does not use them. **Decide: document or drop, and say which, with the reason.** Search the whole repository, including plugins and the examples, for users first, and list what you found (READ).
7. **The host calls dagrun declares.** `dagrun` is compiled into the guest, and the file declares the host calls it uses (the `//cleat:require` line near the top: read what it means and who checks it). The new code uses `ChildWorkflowWithOptions`; make sure the declaration is exactly right, and **show a build of a guest that uses the new path** (MEASURED). An over-declared or under-declared list is a defect the build or the engine reports.
8. **Docs:** the package's doc comment and the reference page that describes `dagrun`, with an example of a caller that uses the hooks; one `changelog.d` fragment.

**Out of scope:** any engine change (the issue says none is needed: **if you find one is, stop, make no engine change, and say so in the PR body under "Not done"**); any new host call; the consumer in the other repository; very large DAGs (the issue notes about 2 history records per node: you may say what you measured, you need not build for it).

**The prototype** (a Go file, a copy of dagrun's scheduler plus the hooks, for reading; it does not compile in this tree as it stands and is not the code to commit):

```go
// Package dagx prototypes the extension points proposed for cleat/dagrun's
// event-driven executor (ExecuteWithOptions), so that a caller like
// clew-decompose can use it instead of its own level loop:
//
//   - OnStart: build each child's workflow name, input and options
//     (ParentClosePolicy, Priority, ...), instead of dagrun's fixed input.
//   - OnComplete: classify each child's end, including a NORMAL result that
//     means "failed", as Satisfied, Blocked, Stop or Abort.
//   - Done: nodes an earlier run finished; they satisfy their dependents and
//     are not started.
//   - Cancelled: polled before every start.
//
// The scheduler is dagrun's: a ready queue in (priority, name) order, started
// up to MaxParallelism, AwaitAnyChild over the running set, and dependents
// enqueued as soon as their own parents are satisfied. Every hook runs in the
// workflow, between host calls, in an order fixed by the recorded
// AwaitAnyChild answers, so replay is deterministic.
//
//cleat:require ChildWorkflowWithOptions,AwaitAnyChild
package dagx

import (
	"fmt"
	"sort"

	"github.com/cleat-team/cleat/cleat"
)

type Task struct {
	Name     string
	Parents  []string
	Priority int
}

type Start struct {
	Workflow string
	Input    string
	Options  cleat.ChildWorkflowOptions
}

type Disposition int

const (
	Satisfied Disposition = iota // dependents may run
	Blocked                      // this task did not finish: block its dependents, keep running the rest
	Stop                         // start nothing more; return now (running children are left to their ParentClosePolicy)
	Abort                        // return an error
)

type Status string

const (
	StatusDone       Status = "done"        // satisfied (ran, or was in Done)
	StatusFailed     Status = "failed"      // ran (or could not start) and was classified Blocked
	StatusBlocked    Status = "blocked"     // never started: an ancestor did not finish
	StatusRunning    Status = "running"     // started, not awaited when the executor stopped
	StatusNotStarted Status = "not_started" // never started: the executor stopped first
)

type Options struct {
	MaxParallelism int
	Done           map[string]bool
	Cancelled      func() bool
	OnStart        func(t *Task) (Start, error)
	// OnComplete gets the child's result, or the error AwaitAnyChild returned
	// for it, or the error OnStart / ChildWorkflowWithOptions returned (then
	// runID is ""). Nil means dagrun's behaviour: Satisfied on a result,
	// Abort on an error.
	OnComplete func(t *Task, runID, result string, err error) Disposition
}

type Report struct {
	Status  map[string]Status
	Stopped bool     // Cancelled() answered true, or OnComplete said Stop
	Order   []string // start order, for the record
}

func less(a, b *Task) bool {
	if a.Priority != b.Priority {
		return a.Priority < b.Priority
	}
	return a.Name < b.Name
}

func Execute(h cleat.HostCalls, tasks []*Task, o Options) (Report, error) {
	byName := map[string]*Task{}
	for _, t := range tasks {
		byName[t.Name] = t
	}
	unsatisfied := map[string]int{}
	dependents := map[string][]string{}
	for _, t := range tasks {
		for _, p := range t.Parents {
			if byName[p] == nil {
				return Report{}, fmt.Errorf("dagx: %s has unknown parent %s", t.Name, p)
			}
			unsatisfied[t.Name]++
			dependents[p] = append(dependents[p], t.Name)
		}
	}
	for k := range dependents {
		sort.Strings(dependents[k])
	}
	rep := Report{Status: map[string]Status{}}
	var ready []*Task
	push := func(t *Task) {
		i := sort.Search(len(ready), func(i int) bool { return less(t, ready[i]) })
		ready = append(ready, nil)
		copy(ready[i+1:], ready[i:])
		ready[i] = t
	}
	var satisfy func(name string)
	satisfy = func(name string) {
		for _, d := range dependents[name] {
			unsatisfied[d]--
			if unsatisfied[d] == 0 {
				if o.Done[d] {
					rep.Status[d] = StatusDone
					satisfy(d)
				} else {
					push(byName[d])
				}
			}
		}
	}
	var block func(name string)
	block = func(name string) {
		for _, d := range dependents[name] {
			if _, seen := rep.Status[d]; !seen {
				rep.Status[d] = StatusBlocked
				block(d)
			}
		}
	}
	// Roots, in a fixed order; Done roots satisfy their dependents at once.
	sorted := append([]*Task(nil), tasks...)
	sort.Slice(sorted, func(i, j int) bool { return less(sorted[i], sorted[j]) })
	for _, t := range sorted {
		if unsatisfied[t.Name] == 0 {
			if o.Done[t.Name] {
				rep.Status[t.Name] = StatusDone
			} else {
				push(t)
			}
		}
	}
	for _, t := range sorted {
		if unsatisfied[t.Name] == 0 && o.Done[t.Name] {
			satisfy(t.Name)
		}
	}
	maxPar := o.MaxParallelism
	if maxPar <= 0 {
		maxPar = len(tasks)
	}
	onComplete := o.OnComplete
	if onComplete == nil {
		onComplete = func(_ *Task, _, _ string, err error) Disposition {
			if err != nil {
				return Abort
			}
			return Satisfied
		}
	}
	running := map[string]*Task{}
	// apply returns true when the executor must stop.
	apply := func(t *Task, d Disposition, err error) (bool, error) {
		switch d {
		case Satisfied:
			rep.Status[t.Name] = StatusDone
			satisfy(t.Name)
		case Blocked:
			rep.Status[t.Name] = StatusFailed
			block(t.Name)
		case Stop:
			rep.Status[t.Name] = StatusFailed
			rep.Stopped = true
			return true, nil
		default:
			if err == nil {
				err = fmt.Errorf("dagx: %s: aborted", t.Name)
			}
			return true, fmt.Errorf("dagx: task %q: %w", t.Name, err)
		}
		return false, nil
	}
	finish := func() {
		for _, t := range running {
			rep.Status[t.Name] = StatusRunning
		}
		for _, t := range tasks {
			if _, ok := rep.Status[t.Name]; !ok {
				rep.Status[t.Name] = StatusNotStarted
			}
		}
	}
	for len(ready) > 0 || len(running) > 0 {
		for len(ready) > 0 && len(running) < maxPar {
			t := ready[0]
			ready = ready[1:]
			if o.Cancelled != nil && o.Cancelled() {
				rep.Stopped = true
				finish()
				return rep, nil
			}
			st := Start{Workflow: t.Name, Input: "{}", Options: cleat.ChildWorkflowOptions{Priority: t.Priority}}
			var err error
			if o.OnStart != nil {
				st, err = o.OnStart(t)
			}
			var runID string
			if err == nil {
				runID, err = h.ChildWorkflowWithOptions(st.Workflow, st.Input, st.Options)
			}
			if err != nil {
				if stop, aerr := apply(t, onComplete(t, "", "", err), err); stop {
					finish()
					return rep, aerr
				}
				continue
			}
			rep.Order = append(rep.Order, t.Name)
			running[runID] = t
		}
		if len(running) == 0 {
			break
		}
		ids := make([]string, 0, len(running))
		for id := range running {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		runID, result, err := h.AwaitAnyChild(ids)
		t := running[runID]
		if t == nil {
			finish()
			return rep, fmt.Errorf("dagx: AwaitAnyChild answered %q, not a running child: %v", runID, err)
		}
		delete(running, runID)
		if stop, aerr := apply(t, onComplete(t, runID, result, err), err); stop {
			finish()
			return rep, aerr
		}
	}
	finish()
	return rep, nil
}
```

## Acceptance

- The change the task describes is made, and **nothing else**: the PR says which files it touched and why each is needed.
- Each new test is shown **red on the code before your change and green after**: name the test, the command, and the failing line you saw. A red for an unrelated reason proves nothing.
- Every claim in the PR body is READ, MEASURED or UNMEASURED, with its place or command.
- The pre-push guards above were run, and the PR body lists each with its result line.
- Every container you started is gone (`docker ps -a` shows none of yours), and the PR body says so.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled (below);
  - a user-visible change needs a `changelog.d` fragment, anything else a `no-changelog: <reason>` line.
- **Develop only.** The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.
- **This machine is shared.** Never run `go clean -cache`, `-modcache` or any prune. Never touch a container you did not create, and never a `ws1-*`, `ws-cleat-*` or `wt*` container. **Start at most one database container at a time, PostgreSQL only,** name it `cleat-<this task id>-<random>`, and remove it with `docker rm -f -v` when you are done, and on every exit path. **Disk gate: do not start the container if free disk is below 55 GiB** (read it with `df -k /System/Volumes/Data`), **and if it falls below 50 GiB while the container runs, remove the container and stop**, and say so in the PR body. Say in the PR body what you created and that you removed it. No MySQL or SQL Server container, no matter what a test would like.
- No `.github/workflows/` edit: the token can't push one.
- Commits keep their `Signed-off-by` line. Add no other trailer.

## How claims are marked, and how the review treats an unmarked one

Every statement in the PR body, in a code comment you add, and in a test's name or comment that says what the system does is labelled one of:

- **READ**: you read it in the code at the head you branched from, and you name the file and the function or line;
- **MEASURED**: you ran it, and you say the date, the command, and what it printed (the failing line, then the passing line);
- **UNMEASURED**: you did not run it, and you say what would measure it.

**A claim without one of these labels is a BLOCKER in review.** So is a MEASURED that names no command, and a READ that names no place. A "the test fails without the fix" that you did not see fail is UNMEASURED, not MEASURED.

## How the review gate works, so you can finish in one round

Two reviewers read the PR. A round loops back to you only when any reviewer raises a **BLOCKER**, or when the reviewers together raise **more than 3 SHOULD_FIX**. Up to 3 SHOULD_FIX pass and are carried forward. A task that is still blocked after 3 rounds is escalated to a person and stops. So: fix **every** BLOCKER in the round it is raised, with the change the reviewer asked for or with an argument the reviewer can check, and do not leave more than 3 SHOULD_FIX open. Do not answer a BLOCKER with a longer explanation of the same unmarked claim.

## Run these before the FIRST push

CI scans the whole tree, and a targeted `go test` does not. Before the first push, run all of these on your branch and put each command and its result line in the PR body:

1. `scripts/ci-check.sh`;
2. `scripts/check-plan-references.py --self-test` and `scripts/check-plan-references.py` (the Lint job's "Plan cross-reference guard"; a document or comment that names a file, test or section that does not exist fails it);
3. `scripts/check-skips.sh`, `scripts/check-skip-budget.sh` and `scripts/check-test-only-code.sh`;
4. the repository's pinned lint, at the version the Lint job pins (read it from the job);
5. every package whose test files you touched, whole (`go test ./<pkg>/ -count=1`), not only `-run` of your new test;
6. **for any test that ranges over `registeredBackends` or is written for one dialect:** run it once per dialect that you can run **with only that dialect's DSN set**, read the skip names it prints, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit. A test that skips in the multi-database job skips there for a reason you must name.

A guard you could not run is UNMEASURED: say so, and say why.

