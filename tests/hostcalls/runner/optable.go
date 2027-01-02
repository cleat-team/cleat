//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// OpRow is one op of one SDK's script guest: the public method its arm calls, spelled as the SDK spells it (section 5.2). CompositeOnly is set when the
// op's own target is dispatched by a composite method, and names the adapter field that is composite-only: Go's `side_effect_recorded` op calls
// `SideEffect`, which asks `SideEffectRecorded` first. Reason is at least 16 characters on a composite-only row; the guard's SDK schema has no method
// field, so this table is the one place the method is recorded.
type OpRow struct {
	Op            string
	Method        string
	CompositeOnly string
	Reason        string
}

// OpTable is keyed by SDK. Go, Python, Rust, Java and C# are checked against their `<sdk>_surface()` in scripts/sdk-host-call-coverage.py; TypeScript
// is reported `n/a` by name, because that script does not measure it. (C# was `n/a` until cleat#4193 S6a gave the script a csharp_surface().)
// S4 and S5 add rows here.
var OpTable = map[string][]OpRow{
	"go": {
		{Op: "log", Method: "DurableLog"},
		{Op: "now", Method: "Now"},
		{Op: "random", Method: "Random"},
		{Op: "version", Method: "Version"},
		{Op: "min_version", Method: "MinVersion"},
		{Op: "workflow_id", Method: "WorkflowID"},
		{Op: "run_id", Method: "RunID"},
		{Op: "get_scope", Method: "GetScope"},
		{Op: "poll_cancellation", Method: "PollCancellation"},
		{Op: "poll_signal", Method: "PollSignal"},
		{Op: "poll_update", Method: "PollUpdate"},
		{Op: "poll_child", Method: "PollChild"},
		{Op: "side_effect_recorded", Method: "SideEffect", CompositeOnly: "SideEffectRecorded",
			Reason: "HostCallsImpl.SideEffect asks SideEffectRecorded first (cleat#4113); the lookup is a field of the adapter and not a method a workflow calls"},
		{Op: "side_effect", Method: "SideEffectWrite"},
		{Op: "call", Method: "DurableCall"},
		{Op: "call_retry", Method: "DurableCallWithRetry"},
		{Op: "call_heartbeat", Method: "DurableCallWithHeartbeat"},
		{Op: "send", Method: "DurableSend"},
		{Op: "schedule_invoke", Method: "ScheduleInvoke"},
		{Op: "signal", Method: "SignalWorkflow"},
		{Op: "child_workflow", Method: "ChildWorkflow"},
		{Op: "child_workflow_with_options", Method: "ChildWorkflowWithOptions"},
		{Op: "create_promise", Method: "CreatePromise"},
		{Op: "resolve_promise", Method: "ResolvePromise"},
		{Op: "reject_promise", Method: "RejectPromise"},
		{Op: "run_detached", Method: "RunDetached"},
		{Op: "start_detached", Method: "StartDetached"},
		{Op: "cron_create", Method: "ScheduleCron"},
		{Op: "cron_delete", Method: "DeleteCron"},
		{Op: "cron_list", Method: "ListCrons"},
		{Op: "plugin_call", Method: "PluginCall"},
		{Op: "plugin_call_streaming", Method: "PluginCallStreaming"},
		{Op: "service", Method: "DurableCall"},
		{Op: "defer", Method: "DurableDeferFunc"},
		// The K2 waits. Each method is the one whose arm reaches the host call with the argument as the case states it: DurableAwaitSignals and not
		// AwaitSignals (which refuses a timeout under 1 ms without a host call, cleat#1331), DurableSleepMs and not the Duration form (which only
		// forwards to it). AwaitPromise is the adapter field; AwaitPromiseMs is a method on the implementation only, so a script cannot call it.
		{Op: "sleep", Method: "DurableSleepMs"},
		{Op: "await_signals", Method: "DurableAwaitSignals"},
		{Op: "wait_for_event_resumable", Method: "WaitForEvent", CompositeOnly: "WaitForEventResumable",
			Reason: "HostCallsImpl.WaitForEvent dispatches the resumable hook first (wasm/usage.go:92); the hook is a field of the adapter and not a method a workflow calls"},
		{Op: "await_child", Method: "AwaitChild"},
		{Op: "await_all_children", Method: "AwaitAllChildren"},
		{Op: "await_any_child", Method: "AwaitAnyChild"},
		{Op: "await_promise", Method: "AwaitPromise"},
		// The K4 lifecycle calls. AcquireLock is the adapter field (AcquireLockMs is a method on the implementation only); SetScope, SetQueryState,
		// DeferPhase (cleat#5192) and RegisterUpdateHandler are `FieldName:` entries in wasm/adapter_metadata.go too.
		{Op: "continue_as_new", Method: "ContinueAsNew"},
		{Op: "continue_as_new_versioned", Method: "ContinueAsNewWithVersion"},
		{Op: "set_scope", Method: "SetScope"},
		{Op: "acquire_lock", Method: "AcquireLock"},
		{Op: "release_lock", Method: "ReleaseLock"},
		{Op: "set_query_state", Method: "SetQueryState"},
		{Op: "defer_phase", Method: "DeferPhase"},
		{Op: "register_update_handler", Method: "RegisterUpdateHandler"},
		{Op: "complete_update", Method: "CompleteUpdate"},
	},
	// Python's methods are the public methods of cleat_sdk.host_calls.HostCalls, which is what scripts/sdk-host-call-coverage.py's
	// python_surface() reads. `side_effect_recorded` is not composite-only here: that declaration exists because Go's surface subtracts
	// COMPOSITE_ONLY_ADAPTER_FIELDS, and Python has no such adaptation. `uuid` has a row because Python binds it (h.uuid).
	"python": {
		{Op: "log", Method: "log"},
		{Op: "now", Method: "now"},
		{Op: "random", Method: "random"},
		{Op: "version", Method: "version"},
		{Op: "min_version", Method: "min_version"},
		{Op: "workflow_id", Method: "current_workflow_id"},
		{Op: "run_id", Method: "current_run_id"},
		{Op: "get_scope", Method: "get_scope"},
		{Op: "uuid", Method: "uuid"},
		{Op: "poll_cancellation", Method: "poll_cancellation"},
		{Op: "poll_signal", Method: "poll_signal"},
		{Op: "poll_update", Method: "poll_update"},
		{Op: "poll_child", Method: "poll_child"},
		{Op: "side_effect_recorded", Method: "side_effect"},
		{Op: "side_effect", Method: "host_side_effect"},
		{Op: "call", Method: "call"},
		{Op: "call_retry", Method: "call_with_retry"},
		{Op: "call_heartbeat", Method: "call_with_heartbeat"},
		{Op: "send", Method: "send"},
		{Op: "schedule_invoke", Method: "schedule_invoke"},
		{Op: "signal", Method: "signal_workflow"},
		{Op: "child_workflow", Method: "child_workflow"},
		{Op: "child_workflow_with_options", Method: "child_workflow_with_options"},
		{Op: "create_promise", Method: "create_promise"},
		{Op: "resolve_promise", Method: "resolve_promise"},
		{Op: "reject_promise", Method: "reject_promise"},
		{Op: "run_detached", Method: "run_detached"},
		{Op: "cron_create", Method: "schedule_cron"},
		{Op: "cron_delete", Method: "delete_cron"},
		{Op: "cron_list", Method: "list_crons"},
		{Op: "fetch", Method: "host_fetch"},
		{Op: "plugin_call", Method: "plugin_call"},
		{Op: "plugin_call_streaming", Method: "plugin_call_streaming"},
		{Op: "service", Method: "call"},
		{Op: "defer", Method: "defer_func"},
		// The K2 waits, in their millisecond forms where the SDK has both: the seconds-based twins dispatch the same WIT function.
		{Op: "sleep", Method: "sleep_ms"},
		{Op: "await_signals", Method: "await_signals_ms"},
		{Op: "wait_for_event_resumable", Method: "wait_for_event_ms"},
		// The plain wait_for_event import, two ops for its two routes (cleat#5424). Both arms call wait_for_event_ms; what differs is where the binding is when they do.
		{Op: "wait_for_event", Method: "wait_for_event_ms"},
		{Op: "wait_for_event_in_handler", Method: "wait_for_event_ms"},
		{Op: "await_child", Method: "await_child"},
		{Op: "await_all_children", Method: "await_all_children"},
		{Op: "await_any_child", Method: "await_any_child"},
		{Op: "await_promise", Method: "await_promise_ms"},
		// The K4 lifecycle calls, the millisecond form of the lock where the SDK has both. `defer_phase` is the public `HostCalls.defer_phase` (cleat#5192); before that the binding was only a module function.
		{Op: "continue_as_new", Method: "continue_as_new"},
		{Op: "continue_as_new_versioned", Method: "continue_as_new_versioned"},
		{Op: "set_scope", Method: "set_scope"},
		{Op: "acquire_lock", Method: "acquire_lock_ms"},
		{Op: "release_lock", Method: "release_lock"},
		{Op: "set_query_state", Method: "set_query_state"},
		{Op: "defer_phase", Method: "defer_phase"},
		{Op: "register_update_handler", Method: "register_update_handler"},
		{Op: "complete_update", Method: "complete_update"},
	},
	// Java's methods are the public methods of cleat.HostCalls, which is what scripts/sdk-host-call-coverage.py's java_surface() reads. Where the SDK has a
	// seconds form and a millisecond form the arm calls the millisecond one, which dispatches the same host call and lets a case state its interval as the
	// call table does. `side_effect_recorded` is not composite-only: Java has no adaptation that subtracts a method (as Python has none).
	// `side_effect` is sideEffect(String), the direct write, and `defer_phase` is the public deferPhase (cleat#5242, #5243), never the static setDeferPhase the drain calls.
	"java": {
		{Op: "log", Method: "cleatLog"},
		{Op: "now", Method: "now"},
		{Op: "random", Method: "random"},
		{Op: "version", Method: "version"},
		{Op: "min_version", Method: "minVersion"},
		{Op: "workflow_id", Method: "currentWorkflowId"},
		{Op: "run_id", Method: "currentRunId"},
		{Op: "get_scope", Method: "getScope"},
		{Op: "uuid", Method: "uuid"},
		{Op: "json_parse", Method: "jsonParse"},
		{Op: "json_stringify", Method: "jsonStringify"},
		{Op: "fetch", Method: "cleatFetch"},
		{Op: "poll_cancellation", Method: "pollCancellationWithReason"},
		{Op: "interrupt_requested", Method: "interruptRequested"},
		{Op: "poll_signal", Method: "pollSignal"},
		{Op: "poll_update", Method: "pollUpdate"},
		{Op: "poll_child", Method: "pollChild"},
		{Op: "side_effect_recorded", Method: "sideEffectOnce"},
		{Op: "side_effect", Method: "sideEffect"},
		{Op: "defer_phase", Method: "deferPhase"},
		{Op: "call", Method: "call"},
		{Op: "call_retry", Method: "cleatCallWithRetry"},
		{Op: "call_heartbeat", Method: "cleatCallHeartbeat"},
		{Op: "send", Method: "cleatSend"},
		{Op: "schedule_invoke", Method: "scheduleInvokeMs"},
		{Op: "signal", Method: "signalWorkflow"},
		{Op: "child_workflow", Method: "childWorkflow"},
		{Op: "child_workflow_with_options", Method: "childWorkflowWithOptions"},
		{Op: "create_promise", Method: "createPromise"},
		{Op: "resolve_promise", Method: "resolvePromise"},
		{Op: "reject_promise", Method: "rejectPromise"},
		{Op: "run_detached", Method: "runDetached"},
		{Op: "start_detached", Method: "startDetached"},
		{Op: "cron_create", Method: "scheduleCron"},
		{Op: "cron_delete", Method: "deleteCron"},
		{Op: "cron_list", Method: "listCrons"},
		{Op: "plugin_call", Method: "pluginCall"},
		{Op: "plugin_call_streaming", Method: "pluginCallStreaming"},
		{Op: "service", Method: "call"},
		{Op: "defer", Method: "deferFunc"},
		{Op: "sleep", Method: "cleatSleepMs"},
		{Op: "await_signals", Method: "awaitSignalsMs"},
		{Op: "await_child", Method: "awaitChild"},
		{Op: "await_all_children", Method: "awaitAllChildren"},
		{Op: "await_any_child", Method: "awaitAnyChild"},
		{Op: "await_promise", Method: "awaitPromiseMs"},
		{Op: "continue_as_new", Method: "continueAsNew"},
		{Op: "continue_as_new_versioned", Method: "continueAsNewVersioned"},
		{Op: "set_scope", Method: "setScope"},
		{Op: "acquire_lock", Method: "acquireLockMs"},
		{Op: "release_lock", Method: "releaseLock"},
		{Op: "set_query_state", Method: "setQueryState"},
		{Op: "register_update_handler", Method: "registerUpdateHandler"},
		{Op: "complete_update", Method: "completeUpdate"},
	},
	// TypeScript's methods are the members of `Ctx` (packages/cleat-ts/index.ts) and of the group interfaces it extends (packages/cleat-ts/groups/*.ts), spelled
	// as the SDK spells them. scripts/sdk-host-call-coverage.py does not measure TypeScript, so CheckOpTable reports it `n/a` and
	// TestOpTableTypeScriptRowsAreTheGuestsArms reads the guest and those interfaces instead. `callRaw` and not `call`: `call` stringifies its request, so
	// it would re-encode the text a case names. `canonical` is json_stringify's binding and `sideEffect` is side_effect_recorded's (it asks the host for the
	// recorded value first, cleat#4113). `sleep`, `waitForSignal` and `awaitPromise` already take milliseconds. `continue_as_new_versioned` is `continueAsNew`
	// with a `version` option.
	"typescript": {
		{Op: "log", Method: "log"},
		{Op: "now", Method: "now"},
		{Op: "version", Method: "version"},
		{Op: "min_version", Method: "minVersion"},
		{Op: "workflow_id", Method: "workflowId"},
		{Op: "run_id", Method: "runId"},
		{Op: "get_scope", Method: "getScope"},
		{Op: "uuid", Method: "uuid"},
		{Op: "json_parse", Method: "jsonParse"},
		{Op: "fetch", Method: "fetch"},
		{Op: "json_stringify", Method: "canonical"},
		{Op: "poll_cancellation", Method: "cancellation"},
		{Op: "poll_signal", Method: "pollSignal"},
		{Op: "poll_child", Method: "pollChild"},
		{Op: "side_effect_recorded", Method: "sideEffect"},
		{Op: "side_effect", Method: "sideEffectWrite"},
		{Op: "random", Method: "random"},
		{Op: "call", Method: "callRaw"},
		{Op: "call_retry", Method: "callRetry"},
		{Op: "call_heartbeat", Method: "callHeartbeat"},
		{Op: "send", Method: "send"},
		{Op: "schedule_invoke", Method: "scheduleInvoke"},
		{Op: "signal", Method: "signalWorkflow"},
		{Op: "child_workflow_with_options", Method: "startChildWithOptions"},
		{Op: "create_promise", Method: "createPromise"},
		{Op: "resolve_promise", Method: "resolvePromise"},
		{Op: "reject_promise", Method: "rejectPromise"},
		{Op: "run_detached", Method: "runDetached"},
		{Op: "start_detached", Method: "startDetached"},
		{Op: "cron_create", Method: "scheduleCron"},
		{Op: "cron_delete", Method: "deleteCron"},
		{Op: "cron_list", Method: "listCrons"},
		{Op: "plugin_call", Method: "pluginCall"},
		{Op: "plugin_call_streaming", Method: "pluginCallStreaming"},
		{Op: "service", Method: "callRaw"},
		{Op: "defer", Method: "defer"},
		{Op: "sleep", Method: "sleep"},
		{Op: "await_signals", Method: "waitForSignal"},
		{Op: "await_all_children", Method: "awaitAll"},
		{Op: "await_any_child", Method: "awaitAny"},
		{Op: "await_promise", Method: "awaitPromise"},
		{Op: "continue_as_new", Method: "continueAsNew"},
		{Op: "continue_as_new_versioned", Method: "continueAsNew"},
		{Op: "set_scope", Method: "setScope"},
		{Op: "acquire_lock", Method: "acquireLock"},
		{Op: "release_lock", Method: "releaseLock"},
		{Op: "set_query_state", Method: "setQueryState"},
		{Op: "register_update_handler", Method: "registerUpdateHandler"},
	},
	// C#'s methods are the public methods of HostCalls (the partial class over packages/cleat-csharp/src/Bindings/HostCalls*.cs), which is what
	// scripts/sdk-host-call-coverage.py's csharp_surface() reads. Where the SDK has two spellings of one WIT function the row names the one whose arm
	// reaches the host call with the argument as the case states it: SleepMs and not Sleep(TimeSpan), AwaitSignalsMs and AwaitPromiseMs and not their
	// TimeSpan forms (which only convert), and AcquireLock, which has only the TimeSpan form (the arm passes TimeSpan.FromMilliseconds(ttl_ms), and the
	// SDK rounds a whole millisecond back up to itself). `side_effect_recorded` is not composite-only (see python): the row names SideEffect, whose
	// Func<string> overload asks the host's recorded lookup first (HostCalls.G.cs); `side_effect` is the same method name's string overload, the direct write
	// (cleat#5243), told apart by its argument: the arm test checks the call carries no lambda. `continue_as_new` and `continue_as_new_versioned` are two overloads
	// of ONE method name, told apart by their arity: the arm test checks the two-argument call. `defer_phase`'s row is the public DeferPhase (cleat#5206), never the internal
	// SetDeferPhase the drain calls. `start_detached` has no row because it is a core-only identity (`cleat_start_detached`, no WIT identity) the component leg never
	// runs, so it needs no declaration or arm here. `fetch` is Fetch: HostCalls.Fetch decodes the reply into FetchResponse, and the arm re-serialises that
	// into the worker's {status, headers, body} document, which the runner's fetcher fake answers (FetchAnswer, cleat#5223).
	"csharp": {
		{Op: "fetch", Method: "Fetch"},
		{Op: "log", Method: "Log"},
		{Op: "now", Method: "Now"},
		{Op: "random", Method: "Random"},
		{Op: "version", Method: "Version"},
		{Op: "min_version", Method: "MinVersion"},
		{Op: "workflow_id", Method: "WorkflowId"},
		{Op: "run_id", Method: "RunId"},
		{Op: "get_scope", Method: "GetScope"},
		{Op: "uuid", Method: "Uuid"},
		{Op: "poll_cancellation", Method: "PollCancellation"},
		{Op: "poll_signal", Method: "PollSignal"},
		{Op: "poll_update", Method: "PollUpdate"},
		{Op: "poll_child", Method: "PollChild"},
		{Op: "side_effect_recorded", Method: "SideEffect"},
		{Op: "side_effect", Method: "SideEffect"},
		{Op: "defer_phase", Method: "DeferPhase"},
		{Op: "call", Method: "Call"},
		{Op: "call_retry", Method: "CallWithRetry"},
		{Op: "call_heartbeat", Method: "CallWithHeartbeat"},
		{Op: "send", Method: "Send"},
		{Op: "schedule_invoke", Method: "ScheduleInvoke"},
		{Op: "signal", Method: "SignalWorkflow"},
		{Op: "child_workflow", Method: "ChildWorkflow"},
		{Op: "child_workflow_with_options", Method: "ChildWorkflowWithOptions"},
		{Op: "create_promise", Method: "CreatePromise"},
		{Op: "resolve_promise", Method: "ResolvePromise"},
		{Op: "reject_promise", Method: "RejectPromise"},
		{Op: "run_detached", Method: "RunDetached"},
		{Op: "cron_create", Method: "ScheduleCron"},
		{Op: "cron_delete", Method: "DeleteCron"},
		{Op: "cron_list", Method: "ListCrons"},
		{Op: "plugin_call", Method: "PluginCall"},
		{Op: "plugin_call_streaming", Method: "PluginCallStreaming"},
		{Op: "service", Method: "Call"},
		{Op: "defer", Method: "Defer"},
		{Op: "sleep", Method: "SleepMs"},
		{Op: "await_signals", Method: "AwaitSignalsMs"},
		{Op: "await_child", Method: "AwaitChild"},
		{Op: "await_all_children", Method: "AwaitAllChildren"},
		{Op: "await_any_child", Method: "AwaitAnyChild"},
		{Op: "await_promise", Method: "AwaitPromiseMs"},
		{Op: "continue_as_new", Method: "ContinueAsNew"},
		{Op: "continue_as_new_versioned", Method: "ContinueAsNew"},
		{Op: "set_scope", Method: "SetScope"},
		{Op: "acquire_lock", Method: "AcquireLock"},
		{Op: "release_lock", Method: "ReleaseLock"},
		{Op: "set_query_state", Method: "SetQueryState"},
		{Op: "register_update_handler", Method: "RegisterUpdateHandler"},
		{Op: "complete_update", Method: "CompleteUpdate"},
	},
	// Rust's methods are the public methods of cleat_sdk::HostCalls, which is what scripts/sdk-host-call-coverage.py's rust_surface() reads. Where the SDK
	// has two spellings of one host call the row names the one whose arm reaches it with the argument as the case states it: cleat_sleep_ms and not
	// cleat_sleep(Duration), await_signals_ms and await_promise_ms and acquire_lock_ms and schedule_invoke_ms and not their Duration forms (which only
	// convert). `call` is the public name and cleat_call forwards to it; the two ops `call` and `service` are separate arms so each is checked on its own.
	// call_retry is cleat_call_with_host_retry_json, the binding that dispatches core:cleat_call_retry and takes the request as the text the case gives (cleat#5235; cleat_call_with_retry_json loops in the SDK on code 6).
	// side_effect_recorded is side_effect_with, which asks the host's recorded lookup first and writes the value only on a fresh run (cleat#4113); it is
	// not composite-only (see python). `defer_phase` is the public HostCalls::defer_phase, which delegates to the module function set_defer_phase the
	// drain also calls (cleat#5242); `fetch` is cleat_fetch, whose FetchResult the arm re-serialises into the worker's document (FetchAnswer, cleat#5233);
	// `side_effect` is the direct write side_effect(&str) (cleat#5169, #5243); the waits are one method, wait_for_event_ms, and three ops: the resumable loop when it is called at the top level, and the plain import on the inert route and the handler route (cleat#5424). `interrupt_requested` is the method of the same name (cleat#5199); it answers a bool the arm
	// reports as 0 or 1.
	"rust": {
		{Op: "log", Method: "cleat_log"},
		{Op: "now", Method: "now"},
		{Op: "random", Method: "random"},
		{Op: "version", Method: "version"},
		{Op: "min_version", Method: "min_version"},
		{Op: "workflow_id", Method: "workflow_id"},
		{Op: "run_id", Method: "run_id"},
		{Op: "get_scope", Method: "get_scope"},
		{Op: "uuid", Method: "uuid"},
		{Op: "json_parse", Method: "json_parse"},
		{Op: "json_stringify", Method: "json_stringify"},
		{Op: "fetch", Method: "cleat_fetch"},
		{Op: "poll_cancellation", Method: "poll_cancellation"},
		{Op: "interrupt_requested", Method: "interrupt_requested"},
		{Op: "poll_signal", Method: "poll_signal"},
		{Op: "poll_update", Method: "poll_update"},
		{Op: "poll_child", Method: "poll_child"},
		{Op: "side_effect_recorded", Method: "side_effect_with"},
		{Op: "side_effect", Method: "side_effect"},
		{Op: "defer_phase", Method: "defer_phase"},
		{Op: "call", Method: "call"},
		{Op: "call_retry", Method: "cleat_call_with_host_retry_json"},
		{Op: "call_heartbeat", Method: "cleat_call_heartbeat"},
		{Op: "send", Method: "cleat_send"},
		{Op: "schedule_invoke", Method: "schedule_invoke_ms"},
		{Op: "signal", Method: "signal_workflow"},
		{Op: "child_workflow", Method: "child_workflow"},
		{Op: "child_workflow_with_options", Method: "child_workflow_with_options"},
		{Op: "create_promise", Method: "create_promise"},
		{Op: "resolve_promise", Method: "resolve_promise"},
		{Op: "reject_promise", Method: "reject_promise"},
		{Op: "run_detached", Method: "run_detached"},
		{Op: "start_detached", Method: "start_detached"},
		{Op: "cron_create", Method: "schedule_cron"},
		{Op: "cron_delete", Method: "delete_cron"},
		{Op: "cron_list", Method: "list_crons"},
		{Op: "plugin_call", Method: "plugin_call"},
		{Op: "plugin_call_streaming", Method: "plugin_call_streaming"},
		{Op: "service", Method: "call"},
		{Op: "defer", Method: "defer_func"},
		{Op: "sleep", Method: "cleat_sleep_ms"},
		{Op: "await_signals", Method: "await_signals_ms"},
		// wait_for_event_ms is the one public wait. Outside an update handler it runs the resumable loop (cleat_wait_for_event_resumable); inside one (or with
		// the dispatch set inert by set_external_dispatch) it takes the plain import. The ops are the routes, as for python (cleat#5424).
		{Op: "wait_for_event_resumable", Method: "wait_for_event_ms"},
		{Op: "wait_for_event", Method: "wait_for_event_ms"},
		{Op: "wait_for_event_in_handler", Method: "wait_for_event_ms"},
		{Op: "await_child", Method: "await_child"},
		{Op: "await_all_children", Method: "await_all_children"},
		{Op: "await_any_child", Method: "await_any_child"},
		{Op: "await_promise", Method: "await_promise_ms"},
		{Op: "continue_as_new", Method: "continue_as_new"},
		{Op: "continue_as_new_versioned", Method: "continue_as_new_versioned"},
		{Op: "set_scope", Method: "set_scope"},
		{Op: "acquire_lock", Method: "acquire_lock_ms"},
		{Op: "release_lock", Method: "release_lock"},
		{Op: "set_query_state", Method: "set_query_state"},
		{Op: "register_update_handler", Method: "register_update_handler"},
		{Op: "complete_update", Method: "complete_update"},
	},
}

// NoArm is, per SDK, the ops that deliberately have no arm. Four reasons, and an entry's comment says which: (1) the op is a K3 call-table row whose binding
// does not dispatch the host call (an arm would be a fabricated `ok`, section 3.4), (2) the binding answers a different JSON type by design (TypeScript's `random` until cleat#5219, which made it a `bigint` and gave the guest an arm; no SDK is listed for it now), or (3) the binding is the SDK's own drain bracket and not a workflow-facing call, so the
// guest deliberately has no arm (`defer_phase` on TypeScript, cleat#5239; Rust, Java and C# bind it publicly since cleat#5242 and #5206, and have an arm), or (4) the binding never dispatches the import, a recorded permanent departure (the plain `wait_for_event` ops on Go, Java and TypeScript, whose `permanent:` inventory entries give the cites). Until cleat#5190 aligned the import, `continue_as_new_versioned` on Go was a further kind (now gone): a guest that imported it could not
// be instantiated, so one arm would have made every Go tuple UNMEASURED; Go has the arm now and the op is no longer listed. Each is declared in the SDK's `expected_unsupported`. `fetch` has no arm on Go (the Go
// guest's comment says so), but is not listed for Go here: Go's `core:cleat_fetch` is a `permanent:` record of its own, and Python's `fetch` row is
// `host_fetch` (the `fetch()` method routes through call("http", "fetch") and is the durable-call row's op). Rust, Java and C# had `fetch` listed here
// until cleat#5233 and #5223, when their arms began re-serialising the typed reply into the worker's document; no SDK lists it now.
var NoArm = map[string][]string{
	// Go and Java (and TypeScript below) list both plain waits as a fourth kind of entry: the binding never dispatches the import, a recorded permanent
	// departure (cleat#5181 for Go, cleat#4539 for Java and TypeScript). Go's module still imports cleat_wait_for_event, because its resumable arm calls
	// HostCalls.WaitForEvent, so unsupportedSteps reads this list on a core leg too (it is what names a defer-body step of the plain op).
	"go": {"uuid", "json_parse", "json_stringify", "interrupt_requested", "wait_for_event", "wait_for_event_in_handler"},
	// Rust has an arm for every op it binds: `defer_phase` and `side_effect` have arms since cleat#5242 and #5243, so it has no NoArm entry (as Python has none).
	// TypeScript: no public member dispatches the op's own identity alone. `ctx.child` starts a child AND awaits it (so neither child_workflow nor
	// await_child has a member that is only that call), `dispatchUpdates` polls AND completes an update (poll_update and complete_update likewise), and
	// the plugin's interrupt handler polls the interrupt flag without any `__cleat_*` global (packages/cleat-ts/host-calls.json names none). Each is
	// declared in the SDK's `expected_unsupported`, and all but interrupt_requested's reason names the intended path (cleat#5200, #5201). `defer_phase` is the
	// drain-bracket case (cleat#5239): drainDefers calls __cleat_defer_phase around each drain, and no Ctx member does, so the guest has no arm for it.
	// `side_effect` and `random` are not listed since cleat#5243 and #5219: `ctx.sideEffectWrite` dispatches only the write, and `ctx.random()` answers a
	// `bigint`, which the guest emits as a number.
	// `wait_for_event_resumable` is listed for the same reason as `await_child`: the module links the whole runtime, so its import set would say the guest
	// can dispatch it, and the guest has no arm yet (cleat#5437: the core timeout halves depart, and an SDK-produced departure cannot be a tier-1 known failure), so a stopped run would read as a failure where the declared gap says `unsupported`.
	"typescript": {"child_workflow", "await_child", "poll_update", "complete_update", "interrupt_requested", "defer_phase", "wait_for_event_resumable", "wait_for_event", "wait_for_event_in_handler"},

	// C# lists the waits, which have no arm yet (cleat#5424): `defer_phase` has an arm since cleat#5206 (the public DeferPhase) and `side_effect` since
	// cleat#5243 (HostCalls.SideEffect(string), the direct write), but `WaitForEventMs` is bound (HostCalls.Wait.cs) and the guest does not call it. A component
	// guest has no import set, so unsupportedSteps reads this list for a defer-body step: without the entry the scaffold tuples of the resumable wait
	// would read "X did not enter the host" (a failure) where the declared gap says `unsupported`.
	"csharp": {"wait_for_event_resumable", "wait_for_event", "wait_for_event_in_handler"},
	// Java lists the plain waits only (a permanent departure: HostCalls.java declares the import and no longer calls it, cleat#4539). `interrupt_requested`
	// has an arm since cleat#5210 (the public interruptRequested), and `defer_phase` and `side_effect` have arms since cleat#5242 and #5243 (the public
	// deferPhase and sideEffect).
	"java": {"wait_for_event", "wait_for_event_in_handler"},
}

// ArmImports is ImportsOf's answer narrowed to the bindings the SDK's script guest has an arm for. A Go module links only what it calls, so its import
// set already says which identities it can dispatch (section 5.4); a TypeScript module links the whole runtime, 55 identities whatever the guest calls, so
// the same set would say the guest can dispatch child_workflow, await_child, poll_update, complete_update and interrupt_requested, and a stopped run
// with no arm for one would read as "X did not enter the host" (a failure) or `unarmed` (UNMEASURED) instead of `unsupported`. NoArm names exactly those
// ops, and TestOpTableTypeScriptRowsAreTheGuestsArms pins that the guest has no `case` for any of them, so removing their identities is the same
// statement made from the guest's side. An SDK with no NoArm entry gets its imports back unchanged.
func ArmImports(tree guard.Tree, sdk string, imports map[string]bool) map[string]bool {
	out := make(map[string]bool, len(imports))
	for name := range imports {
		out[name] = true
	}
	for _, op := range NoArm[sdk] {
		for _, row := range tree.Calls.Calls {
			if slices.Contains(row.Ops, op) && row.Identities.Core != "" {
				delete(out, row.Identities.Core)
			}
		}
	}
	return out
}

// Surface is what scripts/sdk-host-call-coverage.py computes: the method surface of each SDK it measures, and the Go adapter fields that are
// composite-only (COMPOSITE_ONLY_ADAPTER_FIELDS).
type Surface struct {
	Methods   map[string][]string `json:"methods"`
	Composite []string            `json:"composite"`
}

const surfaceProgram = `
import importlib.util, json, sys
spec = importlib.util.spec_from_file_location("sdk_host_call_coverage", sys.argv[1])
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
print(json.dumps({
    "methods": {name: sorted(entry[0]()) for name, entry in module.SDKS.items()},
    "composite": sorted(module.COMPOSITE_ONLY_ADAPTER_FIELDS),
}))
`

// LoadSurface imports scripts/sdk-host-call-coverage.py by path, as `python3 -I`, and returns its surfaces. An absent python3 or a script that does
// not load is an error the caller reports as UNMEASURED or skips by name; it is never an empty surface.
func LoadSurface(ctx context.Context, root string) (Surface, error) {
	out, err := exec.CommandContext(ctx, "python3", "-I", "-c", surfaceProgram, filepath.Join(root, "scripts", "sdk-host-call-coverage.py")).Output() //nolint:gosec // G204: fixed interpreter ("python3"), arguments passed as an array, no shell; -I isolates it from the caller's environment and the only variable argument is a path inside this repo joined onto a root the caller passes in. The program itself is the const above.
	if err != nil {
		return Surface{}, fmt.Errorf("python3 -I scripts/sdk-host-call-coverage.py: %w", err)
	}
	var s Surface
	if err := json.Unmarshal(out, &s); err != nil {
		return Surface{}, fmt.Errorf("scripts/sdk-host-call-coverage.py printed %q: %w", strings.TrimSpace(string(out)), err)
	}
	if len(s.Methods["go"]) == 0 {
		return Surface{}, fmt.Errorf("scripts/sdk-host-call-coverage.py computed an empty Go surface")
	}
	return s, nil
}

// CheckOpTable checks every op's method against the SDK's surface (section 6.6). Violations are by text.
func CheckOpTable(table map[string][]OpRow, s Surface) []string {
	var out []string
	sdks := make([]string, 0, len(table))
	for sdk := range table {
		sdks = append(sdks, sdk)
	}
	slices.Sort(sdks)
	for _, sdk := range sdks {
		methods, measured := s.Methods[sdk]
		if !measured {
			out = append(out, fmt.Sprintf("n/a: %s is not measured by scripts/sdk-host-call-coverage.py", sdk))
			continue
		}
		for _, row := range table[sdk] {
			inSurface := slices.Contains(methods, row.Method)
			switch {
			case row.CompositeOnly != "":
				if !slices.Contains(s.Composite, row.CompositeOnly) {
					out = append(out, fmt.Sprintf("composite-only %s (%s, op %s) is not in COMPOSITE_ONLY_ADAPTER_FIELDS", row.CompositeOnly, sdk, row.Op))
				}
				if sdk != "go" {
					out = append(out, fmt.Sprintf("composite-only applies only to an SDK whose surface subtracts that set (go), not %s (op %s)", sdk, row.Op))
				}
				if len(row.Reason) < 16 {
					out = append(out, fmt.Sprintf("composite-only %s (%s, op %s) needs a reason of at least 16 characters", row.CompositeOnly, sdk, row.Op))
				}
				if !inSurface {
					out = append(out, fmt.Sprintf("method %s (%s, op %s) is not in the surface scripts/sdk-host-call-coverage.py computes", row.Method, sdk, row.Op))
				}
			case !inSurface && slices.Contains(s.Composite, row.Method):
				out = append(out, fmt.Sprintf("method %s (%s, op %s) is not in the surface; it is in COMPOSITE_ONLY_ADAPTER_FIELDS: declare composite-only and the composite method the arm calls", row.Method, sdk, row.Op))
			case !inSurface:
				out = append(out, fmt.Sprintf("method %s (%s, op %s) is not in the surface scripts/sdk-host-call-coverage.py computes", row.Method, sdk, row.Op))
			}
		}
	}
	return out
}
