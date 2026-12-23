//go:build cgo

package csharp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// Group F of cleat#4080's host-call coverage: durable-send, durable-schedule-invoke, durable-schedule-cron, durable-delete-cron and
// durable-list-crons, each driven through the real engine and wasmtime backend by a named entry of the conformance component
// (packages/cleat-csharp/conformance/GroupF.cs). Nothing here claims C# is supported.

// fakeScheduleStore is the part of the workflow store the cron calls use. The rest of the interface is the embedded nil value: a call to
// anything else panics, which is the right answer for a test that did not expect it.
type fakeScheduleStore struct {
	engine.WorkflowStore
	mu      sync.Mutex
	byName  map[string]engine.Schedule
	listErr error
	// deleteErr fails DeleteSchedule when set (cleat#5176).
	deleteErr error
	createFn  func(engine.Schedule) error
}

func newFakeScheduleStore() *fakeScheduleStore {
	return &fakeScheduleStore{byName: map[string]engine.Schedule{}}
}

func (f *fakeScheduleStore) CreateSchedule(_ context.Context, s engine.Schedule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createFn != nil {
		if err := f.createFn(s); err != nil {
			return err
		}
	}
	f.byName[s.Name] = s
	return nil
}

func (f *fakeScheduleStore) ListSchedules(context.Context) ([]engine.Schedule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]engine.Schedule, 0, len(f.byName))
	for _, s := range f.byName {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *fakeScheduleStore) DeleteSchedule(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if _, ok := f.byName[name]; !ok {
		return engine.ErrScheduleNotFound
	}
	delete(f.byName, name)
	return nil
}

func (f *fakeScheduleStore) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n []string
	for k := range f.byName {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

func withScheduleStore(f *fakeScheduleStore) []engine.EngineOption {
	return []engine.EngineOption{engine.WithWorkflowStore(f)}
}

func cronInput(workflow, expr, tz, input string) string {
	b, _ := json.Marshal(map[string]any{"workflow": workflow, "expr": expr, "tz": tz, "input": input})
	return string(b)
}

// recordOf returns the one history record of this type, failing if there is not exactly one.
func recordOf(t *testing.T, res conformanceResult, typ engine.EventType) engine.EventRecord {
	t.Helper()
	var got []engine.EventRecord
	for _, r := range res.History {
		if r.EventType == typ {
			got = append(got, r)
		}
	}
	if len(got) != 1 {
		t.Fatalf("history has %d %s record(s), want exactly 1: %+v", len(got), typ, res.History)
	}
	return got[0]
}

// A replay does not send again and answers from the record. The control is that the fresh run recorded one send.
func TestCSharpGroupFSendReplayReadsTheRecordAndSendsNothing(t *testing.T) {
	in := `{"service":"mail","operation":"send","request":{"n":1}}`
	fresh := runConformanceEntry(t, "f_send", entryRun{WorkflowID: "wf-f-1", Input: in})
	recordOf(t, fresh, engine.EventTypeDurableSend)
	replay := runConformanceEntry(t, "f_send", entryRun{WorkflowID: "wf-f-1", Input: in, Replay: fresh.History})
	if mustFinish(t, replay)["sent"] != true {
		t.Fatal("the replay did not complete")
	}
	if len(replay.Calls) != 0 {
		t.Errorf("the replay reached the service %v, want nothing sent", replay.Calls)
	}
}

// A replay of a send over a history whose record at that step is a different call is a divergence, which the host reports with status 1.
func TestCSharpGroupFSendReplayDivergenceIsAnError(t *testing.T) {
	in := `{"service":"mail","operation":"send","request":{}}`
	fresh := runConformanceEntry(t, "f_send", entryRun{WorkflowID: "wf-f-2", Input: in})
	hist := append([]engine.EventRecord(nil), fresh.History...)
	for i := range hist {
		if hist[i].EventType == engine.EventTypeDurableSend {
			hist[i].EventType = engine.EventTypeCall
		}
	}
	res := runConformanceEntry(t, "f_send", entryRun{WorkflowID: "wf-f-2", Input: in, Replay: hist})
	if res.Err == nil || !strings.Contains(res.Err.Error(), "send failed: host status code 1") {
		t.Errorf("err = %v result = %q, want the run to fail with the send's host status named", res.Err, res.Result)
	}
}

// A sub-millisecond delay is rounded UP, and zero is allowed.
func TestCSharpGroupFScheduleInvokeRoundsUpAndAllowsZero(t *testing.T) {
	for _, tc := range []struct {
		delay string
		want  int64
	}{{"0.2", 1}, {"0", 0}, {"1500.4", 1501}} {
		res := runConformanceEntry(t, "f_schedule_invoke", entryRun{Input: `{"service":"s","operation":"o","request":{},"delayMs":` + tc.delay + `}`})
		mustFinish(t, res)
		if got := recordOf(t, res, engine.EventTypeDurableScheduleInvoke).DurationMs; got != tc.want {
			t.Errorf("delay %s ms reached the host as %d, want %d", tc.delay, got, tc.want)
		}
	}
}

// A negative delay would be read by the host as a huge unsigned one, and a delay past about 292 years wraps the host's nanosecond arithmetic
// negative, which would deliver at once. Both are refused before the host.
func TestCSharpGroupFScheduleInvokeRefusesADelayTheHostCannotCount(t *testing.T) {
	for _, d := range []string{"-1", "1e13"} {
		res := runConformanceEntry(t, "f_schedule_invoke", entryRun{Input: `{"service":"s","operation":"o","request":{},"delayMs":` + d + `}`})
		if m := mustFinish(t, res); m["invalid"] != "delay" {
			t.Errorf("delay %s ms: got %v, want the SDK to refuse it", d, m)
		}
		for _, r := range res.History {
			if r.EventType == engine.EventTypeDurableScheduleInvoke {
				t.Errorf("delay %s ms reached the host and was recorded: %+v", d, r)
			}
		}
	}
}

// Each refusal is the HOST's text raised as an error (cron / schedule_cron), and nothing is stored: the control is the previous test.
func TestCSharpGroupFCronCreateRefusalsAreErrorsAndStoreNothing(t *testing.T) {
	for _, tc := range []struct {
		name, workflow, expr, tz, input, want string
	}{
		// The dispatcher refuses an invalid NAME before the engine runs, as a permanent call failure rather than a store-level text.
		{"empty name", "", "0 0 * * *", "UTC", "{}", "not a valid name"},
		{"bad expression", "nightly", "not a cron", "UTC", "{}", "schedule_cron"},
		{"bad zone", "nightly", "0 0 * * *", "Mars/Olympus", "{}", "schedule_cron"},
		{"input not JSON", "nightly", "0 0 * * *", "UTC", "{oops", "input is not valid JSON"},
	} {
		st := newFakeScheduleStore()
		m := mustFinish(t, runConformanceEntry(t, "f_cron_create", entryRun{Input: cronInput(tc.workflow, tc.expr, tc.tz, tc.input), Options: withScheduleStore(st)}))
		if m["failed"] != true || !strings.HasPrefix(fmt.Sprint(m["type"]), "CleatCall") || m["service"] != "cron" || m["operation"] != "schedule_cron" {
			t.Errorf("%s: got %v, want a CleatCall exception for cron/schedule_cron", tc.name, m)
			continue
		}
		if !strings.Contains(fmt.Sprint(m["message"]), tc.want) {
			t.Errorf("%s: message = %q, want it to contain %q", tc.name, m["message"], tc.want)
		}
		if len(st.byName) != 0 {
			t.Errorf("%s: the store holds %v after a refusal", tc.name, st.names())
		}
	}
}

func TestCSharpGroupFCronCreateAStoreFailureIsAnError(t *testing.T) {
	st := newFakeScheduleStore()
	st.createFn = func(engine.Schedule) error { return errors.New("the schedule table is locked") }
	m := mustFinish(t, runConformanceEntry(t, "f_cron_create", entryRun{Input: cronInput("nightly", "0 0 * * *", "UTC", "{}"), Options: withScheduleStore(st)}))
	if m["failed"] != true || !strings.Contains(fmt.Sprint(m["message"]), "the schedule table is locked") {
		t.Errorf("got %v, want the store's failure raised", m)
	}
}

// create, list, delete, list, delete again, list: the second delete of a schedule that is gone succeeds (a retry must not fail the workflow).
func TestCSharpGroupFCronCycleListsCreatesDeletesAndToleratesASecondDelete(t *testing.T) {
	st := newFakeScheduleStore()
	res := runConformanceEntry(t, "f_cron_cycle", entryRun{WorkflowID: "wf-f-4", Input: cronInput("nightly", "30 2 * * 1", "Europe/Paris", `{"a":true}`), Options: withScheduleStore(st)})
	m := mustFinish(t, res)
	id := m["id"].(string)
	want := []any{map[string]any{"id": id, "workflow": "nightly", "expr": "30 2 * * 1", "tz": "Europe/Paris", "input": `{"a":true}`, "enabled": true}}
	for key, w := range map[string]any{"before": []any{}, "afterCreate": want, "afterDelete": []any{}, "afterSecondDelete": []any{}} {
		if fmt.Sprint(m[key]) != fmt.Sprint(w) {
			t.Errorf("%s = %v, want %v", key, m[key], w)
		}
	}
	if len(st.byName) != 0 {
		t.Errorf("the store still holds %v", st.names())
	}
}

// The host used to answer a failed list with its error text in the place of the JSON (the import was `-> string`, cleat#5177); it is
// err(failed) now and the SDK raises it. Either way an SDK that treated a failure as "no schedules" would tell a workflow that
// deletes-then-recreates its cron that it has none.
func TestCSharpGroupFListCronsAStoreFailureIsAnErrorNotAnEmptyList(t *testing.T) {
	st := newFakeScheduleStore()
	st.listErr = errors.New("the schedule table is down")
	m := mustFinish(t, runConformanceEntry(t, "f_list_crons", entryRun{Options: withScheduleStore(st)}))
	if m["failed"] != true || !strings.Contains(fmt.Sprint(m["message"]), "the schedule table is down") {
		t.Errorf("got %v, want a CleatCallException carrying the host's text", m)
	}
	if m["schedules"] != nil {
		t.Errorf("got schedules %v for a failed list", m["schedules"])
	}
}

// A retired schedule is listed with enabled=false. Without one in the store, a list that hard-wired enabled=true would pass every other test.
func TestCSharpGroupFListCronsReportsARetiredScheduleAsDisabled(t *testing.T) {
	st := newFakeScheduleStore()
	retired := time.Now()
	st.byName["a-live"] = engine.Schedule{Name: "a-live", DefName: "w1", CronExpression: "0 0 * * *", Input: json.RawMessage(`{}`)}
	st.byName["b-retired"] = engine.Schedule{Name: "b-retired", DefName: "w2", CronExpression: "0 1 * * *", Input: json.RawMessage(`{}`), DisabledAt: &retired}
	list := mustFinish(t, runConformanceEntry(t, "f_list_crons", entryRun{Options: withScheduleStore(st)}))["schedules"].([]any)
	if len(list) != 2 {
		t.Fatalf("list = %v, want both schedules, ordered by id", list)
	}
	live, gone := list[0].(map[string]any), list[1].(map[string]any)
	if live["id"] != "a-live" || live["enabled"] != true || gone["id"] != "b-retired" || gone["enabled"] != false {
		t.Errorf("live = %v, retired = %v, want enabled true then false", live, gone)
	}
}
