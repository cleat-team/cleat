//go:build cgo

package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// This file is the evidence for the K1 fakes (schedules, fetch and plugin): for each fake, the op answered when the case selects the store, the
// engine's own refusal when it does not, and the boundary access recorded. The ops are driven through hand-built text modules that import the host
// function, because neither script guest has an arm for any of them yet -- S3b/S3c write the cases.
//
// The schedule, fetch and plugin calls are the same six identities K1's store-serviced rows name: durable-schedule-cron, durable-delete-cron,
// durable-list-crons, fetch, plugin-call and plugin-call-streaming.

const (
	fetchMethod = "GET"
	fetchURL    = "https://example.test/a"
)

// fetchWat imports cleat_fetch and returns; the argument layout is the import's own (engine/imports.go:895-897).
const fetchWat = `(module
  (import "env" "cleat_fetch" (func $fetch (param i32 i32 i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) "GET")
  (data (i32.const 32) "https://example.test/a")
  (data (i32.const 96) "{}")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $fetch (i32.const 16) (i32.const 3) (i32.const 32) (i32.const 22) (i32.const 0) (i32.const 0) (i32.const 96) (i32.const 2) (i32.const 512) (i32.const 1024)))
    (i64.const 0)))`

// scheduleCronWat imports cleat_schedule_cron and calls it once for workflow "w", the runner's own workflow id.
const scheduleCronWat = `(module
  (import "env" "cleat_schedule_cron" (func $cron (param i32 i32 i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) "w")
  (data (i32.const 32) "*/5 * * * *")
  (data (i32.const 64) "UTC")
  (data (i32.const 96) "{}")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $cron (i32.const 16) (i32.const 1) (i32.const 32) (i32.const 11) (i32.const 64) (i32.const 3) (i32.const 96) (i32.const 2) (i32.const 256) (i32.const 64)))
    (i64.const 0)))`

// listCronsWat imports cleat_list_crons.
const listCronsWat = `(module
  (import "env" "cleat_list_crons" (func $list (param i32 i32) (result i64)))
  (memory (export "memory") 1)
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $list (i32.const 512) (i32.const 256)))
    (i64.const 0)))`

// deleteCronWat imports cleat_delete_cron and deletes the id the engine derives for a schedule_cron at step 0 of workflow "w" with no tenant.
// The literal here is a build-time convenience; the test derives the id and checks the call agrees, so a drift in the derivation reddens a test
// rather than silently deleting nothing.
func deleteCronWat(id string) string {
	return fmt.Sprintf(`(module
  (import "env" "cleat_delete_cron" (func $del (param i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) %q)
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $del (i32.const 16) (i32.const %d)))
    (i64.const 0)))`, id, len(id))
}

// pluginCallWat imports plugin_call or plugin_call_streaming with the named function, under the plugin name the runner's fakes register.
func pluginCallWat(importName, function string) string {
	return fmt.Sprintf(`(module
  (import "env" %q (func $plugin (param i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) %q)
  (data (i32.const 64) %q)
  (data (i32.const 96) "{}")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $plugin (i32.const 16) (i32.const %d) (i32.const 64) (i32.const %d) (i32.const 96) (i32.const 2) (i32.const 512) (i32.const 1024)))
    (i64.const 0)))`, importName, PluginName, function, len(PluginName), len(function))
}

// childWat imports cleat_child_workflow twice, so one run starts two children.
const childWat = `(module
  (import "env" "cleat_child_workflow" (func $child (param i32 i32 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) "kid")
  (data (i32.const 32) "{}")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $child (i32.const 16) (i32.const 3) (i32.const 32) (i32.const 2) (i32.const 512) (i32.const 128)))
    (drop (call $child (i32.const 16) (i32.const 3) (i32.const 32) (i32.const 2) (i32.const 1024) (i32.const 128)))
    (i64.const 0)))`

// answerOf is the string the host wrote back for the named import, taken from the trace (the engine records it for a core identity). It is how a
// refusal is read: a failed durable step is not an engine error, it is an answer.
func answerOf(t *testing.T, out Observed, name string) string {
	t.Helper()
	for _, d := range out.Raw {
		if d.Kind == "dispatch" && strings.HasSuffix(d.Identity, ":"+name) {
			if d.Answer != nil {
				return *d.Answer
			}
			return ""
		}
	}
	t.Fatalf("no dispatch for %s in %v", name, out.Raw)
	return ""
}

// scheduleIDForRun re-derives the id the engine gives a schedule_cron: engine/schedules.go:56-60's
// "cron-" + hex(sha256(tenantID \x00 workflowID \x00 step)[:10]). The runner sets no tenant and runs as workflow "w".
func scheduleIDForRun(t *testing.T, history []engine.EventRecord) string {
	t.Helper()
	for _, rec := range history {
		if rec.EventType != engine.EventTypeScheduleCron {
			continue
		}
		sum := sha256.Sum256([]byte("" + "\x00" + "w" + "\x00" + strconv.Itoa(rec.Step)))
		return "cron-" + hex.EncodeToString(sum[:10])
	}
	t.Fatalf("the run recorded no schedule_cron event: %v", history)
	return ""
}

func eventOf(t *testing.T, history []engine.EventRecord, kind engine.EventType) engine.EventRecord {
	t.Helper()
	for _, rec := range history {
		if rec.EventType == kind {
			return rec
		}
	}
	t.Fatalf("the run recorded no %s event: %v", kind, history)
	return engine.EventRecord{}
}

// --- fetcher ---

func TestFetcherFakeAnswersAndRecords(t *testing.T) {
	ctx := context.Background()
	f := NewFetcher()
	f.Responses = map[string]string{"GET " + fetchURL: `{"n":1}`}
	out, err := Run(ctx, mustWat(t, fetchWat), Input{Nonce: "k1", Fetcher: f})
	if err != nil {
		t.Fatal(err)
	}
	if out.Err != "" {
		t.Fatalf("the run errored: %s", out.Err)
	}
	if got := answerOf(t, out, "cleat_fetch"); got != `{"n":1}` {
		t.Errorf("the guest was answered %q, want the canned response", got)
	}
	if got := out.Accesses; !slices.Equal(got, []Access{{"fetch", "get", fetchURL}}) {
		t.Errorf("accesses %v, want one fetch of %s", got, fetchURL)
	}
	if rec := eventOf(t, out.History, engine.EventTypeFetch); rec.FetchResponse != `{"n":1}` || rec.Err != "" {
		t.Errorf("the fetch event = %+v, want the canned response and no error", rec)
	}
}

func TestFetcherFakeFailureMode(t *testing.T) {
	ctx := context.Background()
	f := NewFetcher()
	f.Fail = map[string]error{"GET " + fetchURL: errors.New("egress denied")}
	out, err := Run(ctx, mustWat(t, fetchWat), Input{Nonce: "k1", Fetcher: f})
	if err != nil {
		t.Fatal(err)
	}
	if got := answerOf(t, out, "cleat_fetch"); got != "egress denied" {
		t.Errorf("the guest was answered %q, want the injected failure", got)
	}
	if rec := eventOf(t, out.History, engine.EventTypeFetch); rec.Err != "egress denied" {
		t.Errorf("the fetch event's error is %q, want egress denied", rec.Err)
	}
	if got := out.Accesses; !slices.Equal(got, []Access{{"fetch", "get", fetchURL}}) {
		t.Errorf("a failed fetch must still be one access: %v", got)
	}
}

func TestFetchUnselectedKeepsTheRefusal(t *testing.T) {
	out, err := Run(context.Background(), mustWat(t, fetchWat), Input{Nonce: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	want := "cleat_fetch is disabled: this engine has no Fetcher. A cleat-worker serves cleat_fetch only when started with " +
		"--enable-workflow-fetch (off by default; docs/operations/egress-policy.md); an embedding host supplies " +
		"engine.WithFetcher(...). Workflow w attempted GET " + fetchURL
	if got := answerOf(t, out, "cleat_fetch"); got != want {
		t.Errorf("the refusal the guest saw is\n  %q\nwant\n  %q", got, want)
	}
	if len(out.Accesses) != 0 {
		t.Errorf("no store selected, so nothing may be recorded: %v", out.Accesses)
	}
}

// --- workflow store: the cron path ---

func TestScheduleCronFakeCreatesAndRecords(t *testing.T) {
	ctx := context.Background()
	store := NewWorkflowStore()
	out, err := Run(ctx, mustWat(t, scheduleCronWat), Input{Nonce: "k1", WorkflowStore: store})
	if err != nil {
		t.Fatal(err)
	}
	if out.Err != "" {
		t.Fatalf("the run errored: %s", out.Err)
	}
	id := scheduleIDForRun(t, out.History)
	if got := answerOf(t, out, "cleat_schedule_cron"); got != id {
		t.Errorf("the guest was given schedule id %q; the engine derives %q", got, id)
	}
	// ListSchedules runs before CreateSchedule on this path (engine/schedules.go:174 then :193), so a cron case's first schedule_store access is
	// `list` -- the ordering S3c asserts.
	want := []Access{{"schedule_store", "list", ""}, {"schedule_store", "create", id}}
	if got := out.Accesses; !slices.Equal(got, want) {
		t.Errorf("accesses %v, want %v", got, want)
	}
	if got := store.Schedules(); len(got) != 1 || got[0].Name != id {
		t.Errorf("the store holds %v, want one schedule named %s", got, id)
	}
}

func TestListCronsFakeRecordsTheRead(t *testing.T) {
	ctx := context.Background()
	store := NewWorkflowStore()
	if err := store.CreateSchedule(ctx, engine.Schedule{Name: "cron-a", DefName: "w", CronExpression: "* * * * *"}); err != nil {
		t.Fatal(err)
	}
	out, err := Run(ctx, mustWat(t, listCronsWat), Input{Nonce: "k1", WorkflowStore: store})
	if err != nil {
		t.Fatal(err)
	}
	if out.Err != "" {
		t.Fatalf("the run errored: %s", out.Err)
	}
	if got := out.Accesses; !slices.Equal(got, []Access{{"schedule_store", "list", ""}}) {
		t.Errorf("accesses %v, want one list with an empty key", got)
	}
	if rec := eventOf(t, out.History, engine.EventTypeListCrons); !strings.Contains(rec.CronResult, "cron-a") {
		t.Errorf("the list_crons event holds %q, want it to name the seeded schedule", rec.CronResult)
	}
}

func TestDeleteCronFakeRecordsTheDelete(t *testing.T) {
	ctx := context.Background()
	store := NewWorkflowStore()
	// A schedule_cron event at step 0 of workflow "w" has a fixed id; seed a row under it so the delete removes something.
	id := scheduleIDForRun(t, []engine.EventRecord{{EventType: engine.EventTypeScheduleCron, Step: 0}})
	if err := store.CreateSchedule(ctx, engine.Schedule{Name: id}); err != nil {
		t.Fatal(err)
	}
	out, err := Run(ctx, mustWat(t, deleteCronWat(id)), Input{Nonce: "k1", WorkflowStore: store})
	if err != nil {
		t.Fatal(err)
	}
	if out.Err != "" {
		t.Fatalf("the run errored: %s", out.Err)
	}
	if got := out.Accesses; !slices.Equal(got, []Access{{"schedule_store", "delete", id}}) {
		t.Errorf("accesses %v, want one delete of %s", got, id)
	}
	if got := store.Schedules(); len(got) != 0 {
		t.Errorf("the store still holds %v", got)
	}
}

// TestDeleteCronMissingIsSuccess: the engine treats ErrScheduleNotFound as the success a retry should see (engine/schedules.go:263-266), so a
// delete of a name nobody created is not a failure -- and it is still an access.
func TestDeleteCronMissingIsSuccess(t *testing.T) {
	id := scheduleIDForRun(t, []engine.EventRecord{{EventType: engine.EventTypeScheduleCron, Step: 0}})
	out, err := Run(context.Background(), mustWat(t, deleteCronWat(id)), Input{Nonce: "k1", WorkflowStore: NewWorkflowStore()})
	if err != nil {
		t.Fatal(err)
	}
	if rec := eventOf(t, out.History, engine.EventTypeDeleteCron); rec.Err != "" {
		t.Errorf("deleting a schedule nobody created failed: %q", rec.Err)
	}
	if got := out.Accesses; !slices.Equal(got, []Access{{"schedule_store", "delete", id}}) {
		t.Errorf("accesses %v, want the delete recorded either way", got)
	}
}

func TestCronUnselectedKeepsTheRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		wasm   []byte
		kind   engine.EventType
		want   string
		answer bool // whether the engine also writes the refusal to the guest's buffer
	}{
		{"schedule_cron", mustWat(t, scheduleCronWat), engine.EventTypeScheduleCron, `no workflow store configured: workflow w cannot schedule "w"`, true},
		{"list_crons", mustWat(t, listCronsWat), engine.EventTypeListCrons, "no workflow store configured: workflow w cannot list schedules", true},
		// delete_cron answers with the error CODE alone and writes no text (engine/schedules.go:281-284), so the recorded event is the only place
		// the refusal exists. That is the engine's behaviour, not a gap in the fake, and S3c asserts the row's code, not a message.
		{"delete_cron", mustWat(t, deleteCronWat("cron-0123456789")), engine.EventTypeDeleteCron, `no workflow store configured: workflow w cannot delete schedule "cron-0123456789"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Run(ctx, tc.wasm, Input{Nonce: "k1"})
			if err != nil {
				t.Fatal(err)
			}
			if got := eventOf(t, out.History, tc.kind).Err; got != tc.want {
				t.Errorf("the recorded refusal is\n  %q\nwant\n  %q", got, tc.want)
			}
			if tc.answer {
				if got := answerOf(t, out, "cleat_"+tc.name); got != tc.want {
					t.Errorf("the refusal the guest saw is\n  %q\nwant\n  %q", got, tc.want)
				}
			}
			if len(out.Accesses) != 0 {
				t.Errorf("no store selected, so nothing may be recorded: %v", out.Accesses)
			}
		})
	}
}

// --- plugin ---

func TestPluginCallFakeAnswersAndRecords(t *testing.T) {
	ctx := context.Background()
	out, err := Run(ctx, mustWat(t, pluginCallWat("plugin_call", PluginEcho)), Input{Nonce: "k1", Plugins: NewPlugins()})
	if err != nil {
		t.Fatal(err)
	}
	if out.Err != "" {
		t.Fatalf("the run errored: %s", out.Err)
	}
	if got := answerOf(t, out, "plugin_call"); got != PluginEchoOutput {
		t.Errorf("the guest was answered %q, want %q", got, PluginEchoOutput)
	}
	if got := out.Accesses; !slices.Equal(got, []Access{{"plugin", "call", PluginName + "/" + PluginEcho}}) {
		t.Errorf("accesses %v, want one plugin.call of %s/%s", got, PluginName, PluginEcho)
	}
	if rec := eventOf(t, out.History, engine.EventTypePluginCall); rec.PluginOutput != PluginEchoOutput || rec.PluginError != "" {
		t.Errorf("the plugin_call event = %+v, want the canned output and no error", rec)
	}
}

func TestPluginCallFakeFailureByFunctionName(t *testing.T) {
	out, err := Run(context.Background(), mustWat(t, pluginCallWat("plugin_call", PluginFail)), Input{Nonce: "k1", Plugins: NewPlugins()})
	if err != nil {
		t.Fatal(err)
	}
	if got := answerOf(t, out, "plugin_call"); got != PluginFailError {
		t.Errorf("the guest was answered %q, want %q", got, PluginFailError)
	}
	if got := out.Accesses; !slices.Equal(got, []Access{{"plugin", "call", PluginName + "/" + PluginFail}}) {
		t.Errorf("accesses %v, want the failed call recorded too", got)
	}
}

func TestPluginStreamFakeYieldsChunksAndRecords(t *testing.T) {
	out, err := Run(context.Background(), mustWat(t, pluginCallWat("plugin_call_streaming", PluginChunks)), Input{Nonce: "k1", Plugins: NewPlugins()})
	if err != nil {
		t.Fatal(err)
	}
	if out.Err != "" {
		t.Fatalf("the run errored: %s", out.Err)
	}
	var chunks []engine.EventRecord
	for _, rec := range out.History {
		if rec.EventType == engine.EventTypePluginCallStreamChunk {
			chunks = append(chunks, rec)
		}
	}
	if len(chunks) != 2 {
		t.Fatalf("the run recorded %d stream chunks, want 2: %v", len(chunks), out.History)
	}
	if chunks[0].PluginOutput != "a" || chunks[0].StreamFinish || chunks[1].PluginOutput != "b" || !chunks[1].StreamFinish {
		t.Errorf("chunks %q/%t and %q/%t, want a (unfinished) then b (finished)", chunks[0].PluginOutput, chunks[0].StreamFinish, chunks[1].PluginOutput, chunks[1].StreamFinish)
	}
	if got := out.Accesses; !slices.Equal(got, []Access{{"plugin", "stream", PluginName + "/" + PluginChunks}}) {
		t.Errorf("accesses %v, want one plugin.stream of %s/%s", got, PluginName, PluginChunks)
	}
}

func TestPluginUnselectedKeepsTheRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ importName, function, want string }{
		{"plugin_call", PluginEcho,
			"plugin function " + PluginName + "/" + PluginEcho + " not available: no plugin registry configured. Check that the plugin is deployed and its version satisfies the workflow's plugin_deps."},
		{"plugin_call_streaming", PluginChunks, "plugin_call_streaming: no plugin stream registry configured"},
	} {
		t.Run(tc.importName, func(t *testing.T) {
			out, err := Run(ctx, mustWat(t, pluginCallWat(tc.importName, tc.function)), Input{Nonce: "k1"})
			if err != nil {
				t.Fatal(err)
			}
			if got := answerOf(t, out, tc.importName); got != tc.want {
				t.Errorf("the refusal the guest saw is\n  %q\nwant\n  %q", got, tc.want)
			}
			if len(out.Accesses) != 0 {
				t.Errorf("no store selected, so nothing may be recorded: %v", out.Accesses)
			}
		})
	}
}

// --- the panicking stubs ---

// TestWorkflowStoreStubPanicsNamingTheMethod is the invariant the embedded-nil shape cannot hold: a promoted call on a nil embedded interface
// panics as a bare nil-pointer dereference whose recovered value does not name the method (measured, exploration section 2.3).
func TestWorkflowStoreStubPanicsNamingTheMethod(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("GetChildCount returned instead of panicking: a zero would silently disable the child quota")
		}
		if got := fmt.Sprint(r); !strings.Contains(got, "GetChildCount") {
			t.Errorf("the panic names no method: %q", got)
		}
	}()
	_, _ = NewWorkflowStore().GetChildCount(context.Background(), "w")
}

// TestWorkflowStoreStubPanicReachesTheRunner drives that panic through Run: the only way there is a real engine option (a child quota), so the
// stub is reached by the engine rather than by a test calling the fake. The method name survives into Observed.Err.
func TestWorkflowStoreStubPanicReachesTheRunner(t *testing.T) {
	out, err := Run(context.Background(), mustWat(t, childWat), Input{
		Nonce:         "k1",
		WorkflowStore: NewWorkflowStore(),
		Extra:         []engine.EngineOption{engine.WithMaxQuotaChildren(1)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Err, "GetChildCount") {
		t.Errorf("Observed.Err = %q, want it to name GetChildCount", out.Err)
	}
}

// --- the child id fix ---

// TestChildStartsMintDistinctIDs: the engine passes childID == "" (engine/children.go:247) and Postgres mints a uuid for it
// (engine/store_children.go:90-92). The fake used to return "" and write every start onto one row and one key; two starts in one run must now
// produce two ids.
func TestChildStartsMintDistinctIDs(t *testing.T) {
	children := NewChildStore()
	out, err := Run(context.Background(), mustWat(t, childWat), Input{Nonce: "k1", Children: children})
	if err != nil {
		t.Fatal(err)
	}
	if out.Err != "" {
		t.Fatalf("the run errored: %s", out.Err)
	}
	want := []string{"start child-kid-1", "start child-kid-2"}
	if !slices.Equal(children.Writes, want) {
		t.Fatalf("child writes %v, want %v (two starts on one row is the defect)", children.Writes, want)
	}
	if got := children.Log.Entries("child"); len(got) != 2 || got[0].Key == got[1].Key {
		t.Errorf("child accesses %v, want two distinct keys", got)
	}
}
