package dagrun

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/cleat-team/cleat/cleat"
)

// scriptedEnd is how a scripted child ends: a result, or an error that
// AwaitAnyChild hands back together with the child's run ID.
type scriptedEnd struct {
	result string
	err    error
}

// recordingHost is a cleat.HostCalls built from cleat.HostCallsOptions that
// logs every call the executor makes, in order, and lets a test script the
// order children finish in.
//
// It exists because neither double the package already had can pin the
// executor. dagTestHost drops ChildWorkflowWithOptions' options and returns a
// task's error from the START, so the branch that receives a child's error
// from AwaitAnyChild is unreachable on it. cleattest resolves every child at
// start and always answers the lowest sorted run ID, so "a later-started child
// finishes first" cannot be scripted, and it keeps no call log.
type recordingHost struct {
	log []string

	runs    int
	runTask map[string]string // run ID -> task key

	// finish is the order tasks end in. AwaitAnyChild answers the first entry
	// that has a started, not yet answered run among the ids it was given.
	finish   []string
	answered map[string]bool
	ends     map[string]scriptedEnd // task key -> how it ends; absent = a result naming the task

	startErr map[string]error // task key -> the error starting it returns
	polls    []bool           // scripted PollCancellation answers; false once exhausted
	pollN    int

	// unknownAnswer, when set, is the run ID AwaitAnyChild answers instead.
	unknownAnswer string
}

func newRecordingHost(finish ...string) *recordingHost {
	return &recordingHost{
		runTask:  map[string]string{},
		finish:   finish,
		answered: map[string]bool{},
		ends:     map[string]scriptedEnd{},
		startErr: map[string]error{},
	}
}

func (r *recordingHost) logf(format string, a ...any) {
	r.log = append(r.log, fmt.Sprintf(format, a...))
}

// taskKey names the task a start belongs to: the wrapped input's "task" field
// when there is one, else the workflow name (a WorkflowName task gets its raw
// input, which carries no task field).
func taskKey(workflow, input string) string {
	var w struct {
		Task string `json:"task"`
	}
	if json.Unmarshal([]byte(input), &w) == nil && w.Task != "" {
		return w.Task
	}
	return workflow
}

func (r *recordingHost) hostCalls() cleat.HostCalls {
	return cleat.NewHostCalls(cleat.HostCallsOptions{
		ChildWorkflowWithOptions: func(name, input string, version int, pcp string, prio int) (string, error) {
			r.logf("start %s %s v=%d pcp=%s prio=%d", name, input, version, pcp, prio)
			key := taskKey(name, input)
			if err := r.startErr[key]; err != nil {
				return "", err
			}
			r.runs++
			id := fmt.Sprintf("run-%d", r.runs)
			r.runTask[id] = key
			return id, nil
		},
		AwaitAnyChild: func(ids []string) (string, string, error) {
			sorted := append([]string(nil), ids...)
			sort.Strings(sorted)
			r.logf("await [%s]", strings.Join(sorted, " "))
			if r.unknownAnswer != "" {
				return r.unknownAnswer, "{}", nil
			}
			for _, want := range r.finish {
				for _, id := range sorted {
					if r.runTask[id] != want || r.answered[id] {
						continue
					}
					r.answered[id] = true
					end, ok := r.ends[want]
					if !ok {
						end = scriptedEnd{result: fmt.Sprintf(`{"r":%q}`, want)}
					}
					if end.err != nil {
						return id, "", end.err
					}
					return id, end.result, nil
				}
			}
			return "", "", fmt.Errorf("recordingHost: no scripted finish for ids %v", sorted)
		},
		PollCancellation: func() (bool, string) {
			ans := false
			if r.pollN < len(r.polls) {
				ans = r.polls[r.pollN]
			}
			r.pollN++
			r.logf("poll -> %v", ans)
			return ans, ""
		},
	})
}
