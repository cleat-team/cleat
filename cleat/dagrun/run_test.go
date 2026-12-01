package dagrun

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/cleat"
)

func execRun(d *DAG, h cleat.HostCalls, in any, o ExecuteOptions) error {
	_, err := d.Run(h, in, o)
	return err
}

// TestRunWithNilHooksMatchesThePinnedLogs holds Run to the literals recorded
// from ExecuteWithOptions on the code before the hooks existed. It does not
// compare against ExecuteWithOptions at this head: that is now a call to Run
// and could not disagree.
func TestRunWithNilHooksMatchesThePinnedLogs(t *testing.T) {
	names := make([]string, 0, len(pinScenarios))
	for n := range pinScenarios {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		t.Run(n, func(t *testing.T) { runPin(t, n, execRun) })
	}
}

// hookDAG builds the tasks a hook test needs from "name<-parent,parent"
// specs. A name starting with "p1:" has priority 1.
func hookDAG(specs ...string) *DAG {
	d := NewDAG()
	for _, s := range specs {
		name, parents, _ := strings.Cut(s, "<-")
		prio := 0
		if strings.HasPrefix(name, "p1:") {
			name = strings.TrimPrefix(name, "p1:")
			prio = 1
		}
		var ps []string
		if parents != "" {
			ps = strings.Split(parents, ",")
		}
		pinTask(d, name, ps, prio, "")
	}
	return d
}

// hooked wires logging hooks that append to the host's own log, so the
// interleaving of hook calls and host calls is part of what a test asserts.
func hooked(rh *recordingHost, o ExecuteOptions, classify func(t *Task, result string, err error) Disposition) ExecuteOptions {
	o.OnStart = func(t *Task) (Start, error) {
		rh.logf("hook:OnStart %s", t.Name)
		return Start{Input: `{"n":"` + t.Name + `"}`, Options: cleat.ChildWorkflowOptions{ParentClosePolicy: "TERMINATE", Priority: 7}}, nil
	}
	o.OnComplete = func(t *Task, runID, result string, err error) Disposition {
		rh.logf("hook:OnComplete %s run=%q err=%v", t.Name, runID, err)
		return classify(t, result, err)
	}
	return o
}

func satisfyAll(*Task, string, error) Disposition { return Satisfied }

func wantStatus(t *testing.T, rep Report, want map[string]Status) {
	t.Helper()
	if !reflect.DeepEqual(rep.Status, want) {
		t.Errorf("status = %v\nwant     %v", rep.Status, want)
	}
}

// startsOf returns the task names in the order they were started, read from
// the "hook:OnStart" lines.
func startsOf(rh *recordingHost) []string {
	var out []string
	for _, l := range rh.log {
		if n, ok := strings.CutPrefix(l, "hook:OnStart "); ok {
			out = append(out, n)
		}
	}
	return out
}

func hasLogPrefix(rh *recordingHost, prefix string) bool {
	for _, l := range rh.log {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

func TestRunBlockedBlocksOnlyTransitiveDependents(t *testing.T) {
	// fails <- fast; blocked_a <- fails; blocked_b <- blocked_a, prior (Done);
	// slow is unrelated and keeps running; after_fast <- fast.
	d := hookDAG("slow", "fast", "prior", "after_fast<-fast", "fails<-fast", "blocked_a<-fails", "blocked_b<-blocked_a,prior")
	rh := newRecordingHost("fast", "after_fast", "fails", "slow")
	rh.ends["fails"] = scriptedEnd{result: `{"final_phase":"failed"}`}
	opts := hooked(rh, ExecuteOptions{Done: map[string]bool{"prior": true}}, func(t *Task, r string, err error) Disposition {
		if strings.Contains(r, `"failed"`) {
			return Blocked
		}
		return Satisfied
	})
	rep, err := d.Run(rh.hostCalls(), nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, rep, map[string]Status{
		"slow": StatusDone, "fast": StatusDone, "prior": StatusDone, "after_fast": StatusDone,
		"fails": StatusFailed, "blocked_a": StatusBlocked, "blocked_b": StatusBlocked,
	})
	if got, want := startsOf(rh), []string{"fast", "slow", "after_fast", "fails"}; !reflect.DeepEqual(got, want) {
		t.Errorf("start order = %v, want %v", got, want)
	}
	if rep.Stopped {
		t.Error("Stopped = true")
	}
}

func TestRunAnErroringChildClassifiedBlockedDoesNotAbort(t *testing.T) {
	d := hookDAG("errs", "ok", "after_errs<-errs")
	rh := newRecordingHost("errs", "ok")
	rh.ends["errs"] = scriptedEnd{err: errBoom}
	opts := hooked(rh, ExecuteOptions{}, func(t *Task, r string, err error) Disposition {
		if err != nil {
			return Blocked
		}
		return Satisfied
	})
	rep, err := d.Run(rh.hostCalls(), nil, opts)
	if err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	wantStatus(t, rep, map[string]Status{"errs": StatusFailed, "ok": StatusDone, "after_errs": StatusBlocked})
	if !hasLogPrefix(rh, `hook:OnComplete errs run="run-1" err=boom`) {
		t.Errorf("OnComplete did not get the child's own error:\n%s", strings.Join(rh.log, "\n"))
	}
}

func TestRunDoneRootIsNotStartedAndReleasesItsDependentAtOnce(t *testing.T) {
	d := hookDAG("prior", "after_prior<-prior")
	rh := newRecordingHost("after_prior")
	rep, err := d.Run(rh.hostCalls(), nil, hooked(rh, ExecuteOptions{Done: map[string]bool{"prior": true}}, func(*Task, string, error) Disposition { return Satisfied }))
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, rep, map[string]Status{"prior": StatusDone, "after_prior": StatusDone})
	want := []string{
		"hook:OnStart after_prior",
		`start after_prior {"n":"after_prior"} v=0 pcp=TERMINATE prio=7`,
		"await [run-1]",
		`hook:OnComplete after_prior run="run-1" err=<nil>`,
	}
	if !reflect.DeepEqual(rh.log, want) {
		t.Errorf("log:\n%s\nwant:\n%s", strings.Join(rh.log, "\n"), strings.Join(want, "\n"))
	}
	if _, ok := d.Output("prior"); ok {
		t.Error("a Done task has an output")
	}
}

func TestRunDoneUnderAFailedParentIsStillDone(t *testing.T) {
	// d is Done, and its parent bad fails: d stays done, and a task that
	// depends on both is released by d alone only if bad were satisfied, so it
	// is blocked by bad. A task under d alone still runs.
	d := hookDAG("bad", "d<-bad", "under_d<-d", "both<-bad,d")
	rh := newRecordingHost("bad", "under_d")
	rh.ends["bad"] = scriptedEnd{result: `{"final_phase":"failed"}`}
	opts := hooked(rh, ExecuteOptions{Done: map[string]bool{"d": true}}, func(t *Task, r string, err error) Disposition {
		if strings.Contains(r, "failed") {
			return Blocked
		}
		return Satisfied
	})
	rep, err := d.Run(rh.hostCalls(), nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, rep, map[string]Status{"bad": StatusFailed, "d": StatusDone, "under_d": StatusDone, "both": StatusBlocked})
}

func TestRunDoneWithAnUnknownNameIsAnErrorBeforeAnyHostCall(t *testing.T) {
	d := hookDAG("a")
	rh := newRecordingHost("a")
	rep, err := d.Run(rh.hostCalls(), nil, ExecuteOptions{Done: map[string]bool{"zz": true, "yy": true}})
	if err == nil || err.Error() != `dag: Done names unknown task "yy"` {
		t.Fatalf("err = %v", err)
	}
	if len(rh.log) != 0 {
		t.Errorf("host calls before the error: %v", rh.log)
	}
	if rep.Status != nil {
		t.Errorf("Status = %v, want nil on a validation error", rep.Status)
	}
}

func TestRunRefusesDoneWhenTheDefaultStartWouldDropAParentOutput(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		d := hookDAG("prior", "next<-prior")
		rh := newRecordingHost("next")
		_, err := d.Run(rh.hostCalls(), nil, ExecuteOptions{Done: map[string]bool{"prior": true}})
		want := `dag: task "next" would get parent_outputs without Done parent "prior"; set OnStart to build its input`
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %s", err, want)
		}
		if len(rh.log) != 0 {
			t.Errorf("host calls before the refusal: %v", rh.log)
		}
	})
	t.Run("a WorkflowName task is allowed", func(t *testing.T) {
		d := hookDAG("prior", "next<-prior")
		d.tasks["next"].WorkflowName = "wf-next"
		rh := newRecordingHost("wf-next")
		if _, err := d.Run(rh.hostCalls(), RawMessage(`{"raw":1}`), ExecuteOptions{Done: map[string]bool{"prior": true}}); err != nil {
			t.Fatal(err)
		}
		if want := `start wf-next {"raw":1} v=0 pcp= prio=0`; rh.log[0] != want {
			t.Errorf("log[0] = %q, want %q", rh.log[0], want)
		}
	})
	t.Run("an OnStart caller is allowed", func(t *testing.T) {
		d := hookDAG("prior", "next<-prior")
		rh := newRecordingHost("next")
		opts := hooked(rh, ExecuteOptions{Done: map[string]bool{"prior": true}}, func(*Task, string, error) Disposition { return Satisfied })
		if _, err := d.Run(rh.hostCalls(), nil, opts); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRunCancelledIsPolledBeforeEachStartAndOnlyThen(t *testing.T) {
	d := hookDAG("prior", "a", "b<-a", "c<-b", "after_prior<-prior")
	rh := newRecordingHost("a", "after_prior", "b", "c")
	answers := []bool{false, false, false, false}
	n := 0
	opts := hooked(rh, ExecuteOptions{Done: map[string]bool{"prior": true}}, satisfyAllT)
	opts.Cancelled = func() bool {
		a := answers[n]
		n++
		rh.logf("hook:Cancelled -> %v", a)
		return a
	}
	rep, err := d.Run(rh.hostCalls(), nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	// Every "start" is immediately preceded by hook:Cancelled and hook:OnStart,
	// and nothing else polls.
	for i, l := range rh.log {
		if strings.HasPrefix(l, "start ") {
			if i < 2 || rh.log[i-2] != "hook:Cancelled -> false" || !strings.HasPrefix(rh.log[i-1], "hook:OnStart ") {
				t.Errorf("start at %d not preceded by Cancelled, OnStart: %v", i, rh.log[max(0, i-2):i+1])
			}
		}
	}
	if n != 4 {
		t.Errorf("Cancelled polled %d times, want 4 (one per started task, none for the Done one)", n)
	}
	wantStatus(t, rep, map[string]Status{"prior": StatusDone, "a": StatusDone, "after_prior": StatusDone, "b": StatusDone, "c": StatusDone})

	// A true answer: the popped task is not_started, the running one running.
	d = hookDAG("a", "slow", "b<-a")
	rh = newRecordingHost("a", "slow", "b")
	n = 0
	answers = []bool{false, false, true}
	opts = hooked(rh, ExecuteOptions{}, satisfyAllT)
	opts.Cancelled = func() bool {
		a := answers[n]
		n++
		rh.logf("hook:Cancelled -> %v", a)
		return a
	}
	rep, err = d.Run(rh.hostCalls(), nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Stopped {
		t.Error("Stopped = false")
	}
	// a and slow started; a finishes; b is popped and the poll says cancel.
	wantStatus(t, rep, map[string]Status{"a": StatusDone, "slow": StatusRunning, "b": StatusNotStarted})
}

func satisfyAllT(*Task, string, error) Disposition { return Satisfied }

func TestRunOnStartBuildsNameInputAndOptions(t *testing.T) {
	d := hookDAG("p1:a", "b")
	d.tasks["b"].WorkflowName = "wf-b"
	rh := newRecordingHost("custom", "wf-b")
	opts := ExecuteOptions{OnStart: func(t *Task) (Start, error) {
		switch t.Name {
		case "a":
			return Start{Workflow: "custom", Input: `{"k":1}`, Options: cleat.ChildWorkflowOptions{ParentClosePolicy: "TERMINATE", Priority: 3}}, nil
		}
		return Start{}, nil // every default
	}}
	if _, err := d.Run(rh.hostCalls(), nil, opts); err != nil {
		t.Fatal(err)
	}
	want := []string{
		// b has priority 0 so starts first; empty Workflow/Input take the defaults,
		// and the task's own Priority is NOT merged in.
		`start wf-b {} v=0 pcp= prio=0`,
		`start custom {"k":1} v=0 pcp=TERMINATE prio=3`,
	}
	if !reflect.DeepEqual(rh.log[:2], want) {
		t.Errorf("log = %v, want %v", rh.log[:2], want)
	}
}

func TestRunStartFailureReachesOnCompleteWithAnEmptyRunID(t *testing.T) {
	refused := errors.New("refused")
	cases := []struct {
		name      string
		onStart   bool // the OnStart returns the error, else the host start does
		disp      Disposition
		wantErr   string
		wantState Status
	}{
		{"host start, Blocked", false, Blocked, "", StatusFailed},
		{"host start, Abort", false, Abort, `dag: failed to start child workflow x: refused`, StatusFailed},
		{"OnStart, Blocked", true, Blocked, "", StatusFailed},
		{"OnStart, Abort", true, Abort, `dag: task "x": OnStart: refused`, StatusFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := hookDAG("x", "y<-x")
			rh := newRecordingHost("")
			var gotRun string
			var gotErr error
			opts := ExecuteOptions{
				OnStart: func(t *Task) (Start, error) {
					if c.onStart {
						return Start{}, refused
					}
					return Start{Input: `{"task":"` + t.Name + `"}`}, nil
				},
				OnComplete: func(t *Task, runID, result string, err error) Disposition {
					gotRun, gotErr = runID, err
					return c.disp
				},
			}
			if !c.onStart {
				rh.startErr["x"] = refused
			}
			rep, err := d.Run(rh.hostCalls(), nil, opts)
			if c.wantErr == "" && err != nil || c.wantErr != "" && (err == nil || err.Error() != c.wantErr) {
				t.Fatalf("err = %v, want %q", err, c.wantErr)
			}
			if gotRun != "" || !errors.Is(gotErr, refused) || gotErr != refused {
				t.Errorf("OnComplete got run=%q err=%v, want \"\" and the raw error", gotRun, gotErr)
			}
			if rep.Status["x"] != c.wantState {
				t.Errorf("x = %s", rep.Status["x"])
			}
			if c.disp == Blocked && rep.Status["y"] != StatusBlocked {
				t.Errorf("y = %s, want blocked", rep.Status["y"])
			}
		})
	}
}

func TestRunStopReturnsAtOnceLeavingRunningChildrenRunning(t *testing.T) {
	d := hookDAG("trigger", "long", "after<-trigger")
	rh := newRecordingHost("trigger")
	opts := hooked(rh, ExecuteOptions{}, func(t *Task, r string, err error) Disposition { return Stop })
	rep, err := d.Run(rh.hostCalls(), nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	// The trigger's own result was a success, and it is still reported failed.
	wantStatus(t, rep, map[string]Status{"trigger": StatusFailed, "long": StatusRunning, "after": StatusNotStarted})
	if !rep.Stopped {
		t.Error("Stopped = false")
	}
	if n := strings.Count(strings.Join(rh.log, "\n"), "await"); n != 1 {
		t.Errorf("awaits = %d, want 1: Stop must not wait", n)
	}
}

func TestRunZeroDispositionIsSatisfied(t *testing.T) {
	d := hookDAG("a", "b<-a")
	rh := newRecordingHost("a", "b")
	opts := ExecuteOptions{OnComplete: func(*Task, string, string, error) Disposition {
		var unset Disposition
		return unset
	}}
	rep, err := d.Run(rh.hostCalls(), nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, rep, map[string]Status{"a": StatusDone, "b": StatusDone})
}

func TestRunDrainAwaitsEveryRunningChildAndCallsOnCompleteForEach(t *testing.T) {
	// trigger drains; l1 and l2 are running; after_l1 is released by l1.
	build := func() *DAG { return hookDAG("trigger", "l1", "l2", "after_l1<-l1") }
	classify := func(second Disposition) func(t *Task, r string, err error) Disposition {
		return func(t *Task, r string, err error) Disposition {
			switch t.Name {
			case "trigger":
				return Drain
			case "l1":
				return second
			}
			return Satisfied
		}
	}
	t.Run("satisfied during a drain starts nothing", func(t *testing.T) {
		rh := newRecordingHost("trigger", "l2", "l1")
		rep, err := build().Run(rh.hostCalls(), nil, hooked(rh, ExecuteOptions{}, classify(Satisfied)))
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, rep, map[string]Status{"trigger": StatusFailed, "l1": StatusDone, "l2": StatusDone, "after_l1": StatusNotStarted})
		if !rep.Stopped {
			t.Error("Stopped = false")
		}
		var ends []string
		for _, l := range rh.log {
			if strings.HasPrefix(l, "hook:OnComplete") {
				ends = append(ends, strings.Fields(l)[1])
			}
		}
		if want := []string{"trigger", "l2", "l1"}; !reflect.DeepEqual(ends, want) {
			t.Errorf("OnComplete order = %v, want the scripted finish order %v", ends, want)
		}
		if got := len(startsOf(rh)); got != 3 {
			t.Errorf("started %d tasks, want 3: nothing starts during a drain", got)
		}
		if hasLogPrefix(rh, "poll") {
			t.Error("PollCancellation called during a drain")
		}
	})
	t.Run("blocked during a drain blocks dependents", func(t *testing.T) {
		rh := newRecordingHost("trigger", "l1", "l2")
		rep, err := build().Run(rh.hostCalls(), nil, hooked(rh, ExecuteOptions{}, classify(Blocked)))
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, rep, map[string]Status{"trigger": StatusFailed, "l1": StatusFailed, "l2": StatusDone, "after_l1": StatusBlocked})
	})
	t.Run("stop during a drain returns with the rest running", func(t *testing.T) {
		rh := newRecordingHost("trigger", "l1", "l2")
		rep, err := build().Run(rh.hostCalls(), nil, hooked(rh, ExecuteOptions{}, classify(Stop)))
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, rep, map[string]Status{"trigger": StatusFailed, "l1": StatusFailed, "l2": StatusRunning, "after_l1": StatusNotStarted})
	})
	t.Run("abort during a drain returns its error", func(t *testing.T) {
		rh := newRecordingHost("trigger", "l1", "l2")
		rep, err := build().Run(rh.hostCalls(), nil, hooked(rh, ExecuteOptions{}, classify(Abort)))
		if err == nil || err.Error() != `dag: task "l1": aborted by OnComplete` {
			t.Fatalf("err = %v", err)
		}
		wantStatus(t, rep, map[string]Status{"trigger": StatusFailed, "l1": StatusFailed, "l2": StatusRunning, "after_l1": StatusNotStarted})
	})
	t.Run("a drain with nothing running and tasks ready does not await", func(t *testing.T) {
		// The only running child drains on a failed start path: x's start fails
		// and OnComplete says Drain, so y (ready) is never started and no await
		// is made on an empty set.
		d := hookDAG("x", "y")
		rh := newRecordingHost("y")
		rh.startErr["x"] = errors.New("refused")
		opts := hooked(rh, ExecuteOptions{MaxParallelism: 1}, func(t *Task, r string, err error) Disposition { return Drain })
		rep, err := d.Run(rh.hostCalls(), nil, opts)
		if err != nil {
			t.Fatal(err)
		}
		if hasLogPrefix(rh, "await") {
			t.Errorf("awaited with nothing running: %v", rh.log)
		}
		wantStatus(t, rep, map[string]Status{"x": StatusFailed, "y": StatusNotStarted})
	})
}

// TestRunDrainReplaysToTheSameCalls shows a drained run is a pure function of
// the recorded AwaitAnyChild answers and the hooks: a second run, served the
// answers the first one recorded, makes the same calls, and presenting the run
// IDs to the host in another arrival order changes nothing, because the
// executor sorts them.
func TestRunDrainReplaysToTheSameCalls(t *testing.T) {
	run := func(finish ...string) []string {
		rh := newRecordingHost(finish...)
		d := hookDAG("trigger", "l1", "l2", "after_l1<-l1")
		_, err := d.Run(rh.hostCalls(), nil, hooked(rh, ExecuteOptions{}, func(t *Task, r string, err error) Disposition {
			if t.Name == "trigger" {
				return Drain
			}
			return Satisfied
		}))
		if err != nil {
			t.Fatal(err)
		}
		return rh.log
	}
	first := run("trigger", "l2", "l1")
	second := run("trigger", "l2", "l1")
	if !reflect.DeepEqual(first, second) {
		t.Errorf("replay differs:\n%s\n---\n%s", strings.Join(first, "\n"), strings.Join(second, "\n"))
	}
	// The same, with ids given to the host in reverse: it sorts before logging,
	// so the log would differ if the executor's ids were not sorted already.
	rh := newRecordingHost("trigger", "l2", "l1")
	var seen [][]string
	hc := cleat.NewHostCalls(cleat.HostCallsOptions{
		ChildWorkflowWithOptions: func(name, input string, v int, pcp string, prio int) (string, error) {
			rh.runs++
			id := fmt.Sprintf("run-%d", rh.runs)
			rh.runTask[id] = taskKey(name, input)
			return id, nil
		},
		AwaitAnyChild: func(ids []string) (string, string, error) {
			seen = append(seen, append([]string(nil), ids...))
			return rh.hostCalls().AwaitAnyChild(ids)
		},
	})
	d := hookDAG("trigger", "l1", "l2", "after_l1<-l1")
	if _, err := d.Run(hc, nil, hooked(rh, ExecuteOptions{}, func(t *Task, r string, err error) Disposition {
		if t.Name == "trigger" {
			return Drain
		}
		return Satisfied
	})); err != nil {
		t.Fatal(err)
	}
	for _, ids := range seen {
		if !sort.StringsAreSorted(ids) {
			t.Errorf("AwaitAnyChild got unsorted ids %v", ids)
		}
	}
	if len(seen) == 0 {
		t.Fatal("no await seen")
	}
}

func TestRunAbortOnAResultAndUnknownDispositionErrors(t *testing.T) {
	d := hookDAG("a", "b<-a")
	rh := newRecordingHost("a")
	_, err := d.Run(rh.hostCalls(), nil, ExecuteOptions{OnComplete: func(*Task, string, string, error) Disposition { return Abort }})
	if err == nil || err.Error() != `dag: task "a": aborted by OnComplete` {
		t.Errorf("err = %v", err)
	}
	rh = newRecordingHost("a")
	_, err = d.Run(rh.hostCalls(), nil, ExecuteOptions{OnComplete: func(*Task, string, string, error) Disposition { return Disposition(42) }})
	if err == nil || err.Error() != `dag: task "a": OnComplete returned unknown disposition 42` {
		t.Errorf("err = %v", err)
	}
}

// TestRunReportHasAStatusForEveryTask runs Run over a spread of outcomes and
// checks the report names every task each time, including on an error return.
func TestRunReportHasAStatusForEveryTask(t *testing.T) {
	cases := map[string]Disposition{"satisfied": Satisfied, "blocked": Blocked, "stop": Stop, "drain": Drain, "abort": Abort}
	for name, disp := range cases {
		t.Run(name, func(t *testing.T) {
			d := hookDAG("a", "b", "c<-a", "d<-c,b")
			rh := newRecordingHost("a", "b", "c", "d")
			rep, _ := d.Run(rh.hostCalls(), nil, ExecuteOptions{OnComplete: func(t *Task, _, _ string, _ error) Disposition {
				if t.Name == "a" {
					return disp
				}
				return Satisfied
			}})
			if len(rep.Status) != len(d.tasks) {
				t.Errorf("%d statuses for %d tasks: %v", len(rep.Status), len(d.tasks), rep.Status)
			}
		})
	}
}
