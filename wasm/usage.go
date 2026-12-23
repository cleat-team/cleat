// Package wasm generates WASM import/export stubs and host adapter code
// for the cleat workflow transformer.
//
// Supported wasm compilation targets:
//   - "go"           — Standard Go wasip1 (go build with GOOS=wasip1 GOARCH=wasm)
//   - "rust"         — Rust via cargo + wasm32-wasip1
//   - "java"         — Java via Gradle + TeaVM
//   - "python"       — Python via componentize-py
//
// "assemblyscript" was a target until cleat#4023 removed it. DetectLanguage still recognises an AssemblyScript module, so that the engine
// can refuse it by name (engine.removedGuestLanguages) instead of running it as Go.
package wasm

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/cleat-team/cleat/internal/analyzer"
	"github.com/cleat-team/cleat/internal/closure"
)

// GoTarget identifies the standard Go WASM compilation target.
// Uses GOOS=wasip1 GOARCH=wasm go build.
const GoTarget = "go"

// PythonTarget identifies the Python WASM compilation target.
// Used by the Go build system to dispatch to the componentize-py pipeline.
const PythonTarget = "python"

// HostFunction identifies a host function that can be imported from the
// WASM host environment (e.g., "cleat_call", "cleat_sleep").
type HostFunction struct {
	ImportName string // snake_case name used in //go:wasmimport
	FieldName  string // the HostCallsOptions field name (e.g., "DurableCall")
}

// All host functions that map to HostCalls interface methods.
// Higher-level wrapper methods (e.g. AwaitSignals, DurableCallTyped)
// map to the same import as their underlying low-level method.
var hostFunctions = []HostFunction{
	// Core call methods
	{"cleat_call", "DurableCall"},
	{"cleat_call", "DurableCallTyped"},
	{"cleat_call", "DurableCallJSON"},
	{"cleat_call", "DurableCallWithOptions"},
	{"cleat_call", "DurableCallJSONWithOptions"},
	// ...and cleat_call_retry, because these are the ergonomic forms that carry
	// a RetryPolicy. Without these two lines the import is never wired for
	// them, so cleat/runtime.go's host-retry branch is unreachable and every
	// Go retry policy silently becomes an SDK-level loop that suspends once per
	// backoff -- N segments where Rust's identical policy is one, and not
	// dead-letterable where Rust's is. IMPROVEMENT-PLAN 3.88.
	//
	// A guest that uses these WITHOUT a RetryPolicy pays one unused import
	// entry; the host registers only what a module asks for
	// (wasmtimeBackend.skipIfNotNeeded), so the cost is the import list, not a
	// host function that runs.
	{"cleat_call_retry", "DurableCallWithOptions"},
	{"cleat_call_retry", "DurableCallJSONWithOptions"},
	{"cleat_call_heartbeat", "DurableCallWithHeartbeat"},
	// Sleep
	{"cleat_sleep", "DurableSleep"},
	{"cleat_sleep", "DurableSleepMs"},
	// Signals
	{"cleat_await_signals", "DurableAwaitSignals"},
	// IMPROVEMENT-PLAN 3.224: this row was missing, so a Go workflow calling
	// h.SignalWorkflow(...) compiled with no cleat_signal_workflow import at all.
	// Rust, Java and AssemblyScript all bound it; Go alone did not. The engine
	// half has always worked -- SignalWorkflow is the one signalling path that
	// does call DeliverSignal (engine/signaller.go) -- so this was the engine
	// able to deliver a signal between workflows and no Go guest able to ask.
	{"cleat_signal_workflow", "SignalWorkflow"},
	// IMPROVEMENT-PLAN 3.224, same omission: a Go workflow calling
	// h.ScheduleInvoke(...) compiled with no cleat_schedule_invoke import.
	// The three methods of IMPROVEMENT-PLAN 3.226: a public Go method and a
	// host export with no path between them. Every other SDK -- Python, Rust,
	// Java, AssemblyScript -- exposes all three; Go was the only one that did
	// not, which is what settled whether they were meant to be callable from a
	// workflow at all.
	{"cleat_send", "DurableSend"},
	{"cleat_resolve_promise", "ResolvePromise"},
	{"cleat_reject_promise", "RejectPromise"},
	{"cleat_schedule_invoke", "ScheduleInvoke"},
	{"cleat_await_signals", "AwaitSignals"},
	{"cleat_wait_for_event", "WaitForEvent"},
	{"cleat_wait_for_event_resumable", "WaitForEventResumable"}, // reached through WaitForEvent (cleat#4539)
	// Defer
	{"cleat_defer", "DurableDefer"},
	{"cleat_defer", "DurableDeferFunc"},
	// Logging
	{"cleat_log", "DurableLog"},
	{"cleat_log", "LogKV"},
	// Cancellation / signals
	{"cleat_poll_cancellation", "PollCancellation"},
	{"cleat_poll_signal", "PollSignal"},
	// Lifecycle
	{"cleat_continue_as_new", "ContinueAsNew"},
	{"cleat_continue_as_new_versioned", "ContinueAsNewWithVersion"},
	{"cleat_child_workflow", "ChildWorkflow"},
	{"cleat_child_workflow_with_options", "ChildWorkflowWithOptions"},
	{"cleat_child_workflow", "ChildWorkflowTyped"},
	{"cleat_await_child", "AwaitChild"},
	{"cleat_await_all_children", "AwaitAllChildren"},
	{"cleat_await_any_child", "AwaitAnyChild"},
	{"cleat_poll_child", "PollChild"},
	{"cleat_await_child", "AwaitChildTyped"},
	{"cleat_call_retry", "DurableCallWithRetry"},
	// Versioning
	{"cleat_version", "Version"},
	{"cleat_min_version", "MinVersion"},
	// State
	{"set_query_state", "SetQueryState"},
	// Promises
	{"cleat_create_promise", "CreatePromise"},
	{"cleat_await_promise", "AwaitPromise"},
	// Update handlers
	{"cleat_register_update_handler", "RegisterUpdateHandler"},
	{"cleat_poll_update", "PollUpdate"},
	{"cleat_complete_update", "CompleteUpdate"},
	// Virtual object scope. Absent from this table until 2026-09-09, which is
	// exactly why the Go SDK took no lock: HostCallsImpl.SetScope set three
	// local fields against a host call that was never generated, so
	// cleat_set_scope was not in the binary at all (IMPROVEMENT-PLAN 3.223,
	// #984). ClearScope shares the set_scope import -- clearing is the
	// documented empty-pair call, not a separate export.
	{"cleat_set_scope", "SetScope"},
	{"cleat_set_scope", "ClearScope"},
	{"cleat_get_scope", "GetScope"},
	{"plugin_call", "PluginCall"},
	{"plugin_call_streaming", "PluginCallStreaming"},
	// Fetch / HTTP methods (all map to durable_call import)
	{"cleat_call", "DurableFetch"},
	{"cleat_call", "DurableFetchJSON"},
	{"cleat_call", "FetchGet"},
	{"cleat_call", "FetchGetJSON"},
	// Detached execution. This row carried an EMPTY import name until the Go
	// signature changed -- tracked deliberately, because it took a closure and
	// a closure cannot cross the ABI. The consequence was that RunDetached
	// worked under localdev and cleattest, which populate the field directly,
	// and silently did nothing in every compiled workflow: the unwired branch
	// returned nil. A test double succeeding where production is a no-op is the
	// same shape as the signal defects in 0b/0c. The signature now matches the
	// host call and every other SDK, so the import is real.
	//
	// The empty-name row is described rather than quoted on purpose:
	// sdk_import_names_test.go scans this whole FILE for row literals, so a
	// literal in a comment is counted as a row and disagrees with the row count
	// taken from the slice itself.
	{"cleat_run_detached", "RunDetached"},
	// cleat#1154: the same work, returning the run id. Separate import name
	// because arity is part of an import's type -- see ABI.md 2.24a.
	{"cleat_start_detached", "StartDetached"},
	// Heartbeat variants
	{"cleat_call_heartbeat", "DurableCallTypedWithHeartbeat"},
	// Time
	{"cleat_now", "Now"},
	// Random
	{"cleat_random", "Random"},

	// Lock/concurrency key operations
	{"cleat_acquire_lock", "AcquireLock"},
	{"cleat_acquire_lock", "AcquireLockMs"},
	{"cleat_release_lock", "ReleaseLock"},
	// SideEffect
	{"cleat_side_effect", "SideEffect"},
	// cleat#4113: the lookup SideEffect makes first. Its field is wired from compositeRequires["SideEffect"], because the method the workflow
	// names is SideEffect and no workflow names this one.
	{"cleat_side_effect_recorded", "SideEffectRecorded"},
	// Identity
	{"cleat_workflow_id", "WorkflowID"},
	{"cleat_run_id", "RunID"},
	// Cron schedules
	{"cleat_schedule_cron", "ScheduleCron"},
	{"cleat_delete_cron", "DeleteCron"},
	{"cleat_list_crons", "ListCrons"},
	// cleat#5192: the low-level phase bracket, bound since that issue. The import is
	// still emitted unconditionally for the generated defer table.
	{"cleat_defer_phase", "DeferPhase"},
}

// UsageInfo records which host functions are actually called by the
// cleat closure and provides lookup helpers for code generation.
type UsageInfo struct {
	Used map[string]bool // keyed by ImportName

	// Funcs lists the HostFunction descriptors that are actually used,
	// in a stable order (by ImportName).
	Funcs []HostFunction

	// Children records child workflow names detected in the AST.
	// Keys are the first argument string literals of h.ChildWorkflow(name, ...),
	// h.ChildWorkflowWithOptions(name, ...), and h.ChildWorkflowTyped(name, ...).
	Children map[string]bool

	// UnresolvedChildren lists the child-start call sites whose name the scan
	// could not reduce to a compile-time constant string (cleat#3500). Such a
	// child is absent from Children, so nothing pins it: under `--channel
	// frozen` it would resolve to MAX(version) at runtime while the metadata
	// still said "frozen". A constant -- a literal, a named const, a constant
	// expression -- IS resolved and lands in Children, so only a name computed
	// at run time (a variable, a parameter, a call) appears here.
	UnresolvedChildren []UnresolvedChild

	// Plugins records the plugin names the workflow passes as constants to a plugin call (cleat#4526):
	// h.PluginCall("audit-log", ...), a typed client's Call, cleat.PluginCallTyped, WaitForEvent.
	Plugins map[string]bool

	// UnresolvedPlugins lists the plugin call sites whose plugin name the scan could not reduce to a
	// constant. Such a plugin is absent from Plugins, so no deploy check covers it.
	UnresolvedPlugins []UnresolvedPlugin

	// Exposure is the value of the package-level `//cleat:exposure` directive,
	// verbatim and UNVALIDATED (cleat#1986 slice 2c). Empty means the source
	// declared nothing, which is NOT the same as declaring `auth`.
	//
	// Validating here would need this package to know the closed set, which
	// lives in engine -- above this one. So the raw string is carried and the
	// build path, which can see both, refuses an unknown value with a message
	// naming the accepted ones. A build must not stamp a class the database's
	// CHECK will reject at deploy, and it must not silently drop one either.
	Exposure string

	// ExposureConflict is non-empty when the target package declares two
	// DIFFERENT exposure classes; it names them, sorted, comma-separated. The
	// build path refuses on a non-empty value and nothing else reads it.
	//
	// Last-one-wins was the alternative and it is the wrong shape here. The
	// sibling directive merges as a UNION (//cleat:require adds imports), and a
	// union is safe because the worst case is an unnecessary import. A class is
	// single-valued, so any merge rule PICKS, and the pick can be the looser of
	// the two -- a fail-open in the exact field this feature protects, decided
	// by which file sorts last. See collectExposure.
	ExposureConflict string

	// OpaqueHostCalls lists the places the workflow reaches a dependency function that hands the host-call
	// runtime to code the build cannot read (cleat#3803). The build cannot say which host calls that code
	// makes, so it refuses rather than emit a module that may fail at run time. Empty for every function in
	// the SDK today; see TestNoSDKFunctionHandsTheRuntimeToCodeTheBuildCannotRead.
	OpaqueHostCalls []OpaqueHostCall
}

// OpaqueHostCall is one such place.
type OpaqueHostCall struct {
	Pos    string // where the workflow references the dependency function
	Callee string // that function
	Inside string // the call inside the dependency the build cannot follow
	Call   string // that call as written
	Why    string
}

func (u *UsageInfo) addOpaque(o OpaqueHostCall) {
	for _, have := range u.OpaqueHostCalls {
		if have.Callee == o.Callee && have.Inside == o.Inside {
			return
		}
	}
	u.OpaqueHostCalls = append(u.OpaqueHostCalls, o)
}

// AnalyzeUsage scans every function in the cleat closure and returns
// which HostCalls methods are called.
func AnalyzeUsage(result *analyzer.AnalysisResult, cr *closure.Result) *UsageInfo {
	info := &UsageInfo{
		Used:     make(map[string]bool),
		Children: make(map[string]bool),
		Plugins:  make(map[string]bool),
	}

	// Build the set of functions in the cleat closure.
	durableSet := make(map[string]bool)
	for name := range cr.DurableLeaves {
		durableSet[name] = true
	}
	for name := range cr.DurableClosure {
		durableSet[name] = true
	}

	// Scan each durable function for HostCalls field calls.
	for _, fd := range result.Funcs {
		if !durableSet[fd.FullyQualifiedName()] {
			continue
		}
		collectHostCallsCalls(result, fd, info)
	}

	// Incorporate //cleat:require directives from source comments.
	collectRequirements(result, info)

	// And the //cleat:exposure declaration, same mechanism (cleat#1986 2c).
	collectExposure(result, info)

	// Build the stable ordered list of used functions.
	for _, hf := range hostFunctions {
		if info.Used[hf.ImportName] {
			info.Funcs = append(info.Funcs, hf)
		}
	}

	return info
}

// compositeRequires maps an SDK wrapper method to the imports its
// implementation needs.
//
// It is deliberately NOT part of hostFunctions. That table is bidirectional:
// info.Funcs is built from it, and every entry emits an adapter FIELD named
// FieldName implemented by ImportName's body. Adding a wrapper there invents a
// field -- {"cleat_call", "DurableCallWithHeartbeat"} emitted a
// DurableCallWithHeartbeat closure carrying a heartbeatIntervalMs parameter
// that cleat_call's body never reads, and the generated guest failed to compile
// with "declared and not used". Wrappers are SDK-level; they need the inner
// IMPORT wired and no field of their own.
//
// Why any of this is needed: AnalyzeUsage scans the user's AST for
// h.<Method>(...) and does not follow into the SDK, so a wrapper implemented in
// terms of another host call contributes no import. The inner adapter field
// then stays nil and HostCallsImpl's nil branch returns a zero value -- in a
// compiled workflow, with no build or deploy error. h.NewUUID() returned
// 00000000-0000-4000-8000-000000000000 in every workflow, and a body of
// h.Log(...) plus h.Call(...) compiled with no host calls wired at all. See #775.
//
// TestEveryCompositeHostCallHasAnImportRow derives this from the SDK source and
// fails when a wrapper is added without an entry.
var compositeRequires = map[string][]string{
	// NowMs is not a composite in the h.Method(...) sense -- it invokes the
	// `now` CLOSURE FIELD directly, exactly as Now() does -- which is why
	// TestEveryCompositeHostCallHasAnImportRow does not see it: that scan looks
	// for h.<Uppercase>(, and this calls h.now(). Without a row here a workflow
	// whose only host call is h.NowMs() compiled with ZERO host functions and
	// the method returned 0, an epoch timestamp, silently.
	//
	// cleat_now is enough: info.Funcs is hostFunctions filtered by Used, so
	// marking the import used pulls in {"cleat_now", "Now"} and the emitted Now
	// field is what populates h.now. IMPROVEMENT-PLAN 3.234.
	"NowMs": {"cleat_now"},
	// HostCallsImpl.SideEffect asks the host whether the value is recorded before it runs the user's function (cleat#4113).
	"SideEffect": {"cleat_side_effect_recorded"},
	// HostCallsImpl.SideEffectWrite is the write itself, with no lookup (cleat#5169).
	"SideEffectWrite": {"cleat_side_effect"},
	"NewUUID":         {"cleat_random"},
	"NewUUIDv7":       {"cleat_random", "cleat_now"},
	"UUID":            {"cleat_workflow_id"},
	"Log":             {"cleat_log"},
	"Call":            {"cleat_call"},
	"AwaitCondition":  {"cleat_await_signals", "cleat_now", "cleat_complete_update", "cleat_log", "cleat_poll_update"},
	// WaitForEvent's claim/register/re-claim loop is composed in
	// cleat/runtime_signals.go from PluginCall, AwaitSignals and NowMs, so a
	// workflow that calls it reaches all three -- plugin_call for the claim,
	// and AwaitCondition's own set for the wait it loops on. Without this row
	// AnalyzeUsage (which does not follow into the SDK) generates none of them,
	// the adapter fields stay nil, and WaitForEvent returns a ZERO VALUE at run
	// time in a compiled workflow: the failure #775 records, present in the
	// shipped artefact rather than at build time.
	"WaitForEvent":           {"cleat_wait_for_event_resumable", "plugin_call", "cleat_await_signals", "cleat_now", "cleat_complete_update", "cleat_log", "cleat_poll_update"},
	"AwaitSignalsWithQuorum": {"cleat_await_signals", "cleat_poll_update", "cleat_complete_update", "cleat_log"},
	// Delegates to AwaitPromise, which is the dispatch point, so it reaches the
	// update imports too. Merged into the existing row rather than added as a
	// second one -- a duplicate map key does not override, it fails to compile,
	// which is how this was caught.
	"AwaitPromiseMs": {"cleat_await_promise", "cleat_poll_update", "cleat_complete_update", "cleat_log"},

	// SendSignalAndWait and ReplyToSignal are composites, not host calls:
	// the reply channel is a promise and its ID is the correlation ID, so
	// request/reply needs no ABI of its own (IMPROVEMENT-PLAN 3.220). Each
	// row is the transitive set its method actually reaches -- send, create
	// the reply promise, await it; reply by resolving it.
	"SendSignalAndWait": {"cleat_create_promise", "cleat_signal_workflow", "cleat_await_promise", "cleat_poll_update", "cleat_complete_update", "cleat_log"},
	// DispatchUpdates polls, runs the handler, and completes -- plus DurableLog
	// on the two paths where the host hands back something this SDK cannot use.
	"AwaitChildTyped": {"cleat_complete_update", "cleat_log", "cleat_poll_update"},
	"DispatchUpdates": {"cleat_poll_update", "cleat_complete_update", "cleat_log"},
	// completeOrLog is runUpdate's single exit: it completes the request and
	// calls DurableLog when the completion itself fails. Those four call sites
	// discarded the error with `_ =` until IMPROVEMENT-PLAN 3.245, so there was
	// nothing here to declare -- adding the log is what gave this method an
	// inner import, and TestEveryCompositeHostCallHasAnImportRow caught it on
	// the same commit.
	//
	// Reached only through DispatchUpdates, whose row above already carries
	// both names, so this is belt-and-braces rather than a live gap. It is
	// declared anyway because the guard's question is per-method: a future
	// caller reaching completeOrLog by another route would otherwise compile
	// with cleat_log unwired and log nothing.
	"completeOrLog": {"cleat_complete_update", "cleat_log"},
	// EVERY SUSPENSION POINT IS A DISPATCH POINT, so each one transitively
	// needs the update imports. This is not bookkeeping: without these rows the
	// closure analysis omits cleat_poll_update from a workflow whose only
	// suspension is a sleep, and the call the SDK makes there fails to link.
	//
	// The cost is real and worth naming -- a workflow that never uses updates
	// still imports both calls, because the dispatch point is unconditional.
	// See cleat.HostCallsImpl.DispatchUpdates for why it has to be.
	"DurableSleep":                  {"cleat_poll_update", "cleat_complete_update", "cleat_log"},
	"DurableSleepMs":                {"cleat_poll_update", "cleat_complete_update", "cleat_log"},
	"AwaitSignals":                  {"cleat_poll_update", "cleat_complete_update", "cleat_log"},
	"AwaitPromise":                  {"cleat_poll_update", "cleat_complete_update", "cleat_log"},
	"AwaitChild":                    {"cleat_poll_update", "cleat_complete_update", "cleat_log"},
	"AwaitAllChildren":              {"cleat_poll_update", "cleat_complete_update", "cleat_log"},
	"AwaitAnyChild":                 {"cleat_poll_update", "cleat_complete_update", "cleat_log"},
	"ReplyToSignal":                 {"cleat_resolve_promise"},
	"PollSignals":                   {"cleat_poll_signal"},
	"ChildWorkflowWithOptions":      {"cleat_child_workflow"},
	"DurableCallWithHeartbeat":      {"cleat_call"},
	"DurableCallTypedWithHeartbeat": {"cleat_call"},
	// DurableCallWithOptions sleeps between retry attempts, so a workflow that
	// sets a RetryPolicy and never calls DurableSleep itself would compile with
	// cleat_sleep unwired and back off for no time at all.
	"DurableCallWithOptions":      {"cleat_sleep", "cleat_poll_update", "cleat_complete_update", "cleat_log"},
	"DurableCallTypedWithOptions": {"cleat_call", "cleat_call_retry", "cleat_sleep", "cleat_complete_update", "cleat_log", "cleat_poll_update"},
	"DurableCallJSONWithOptions":  {"cleat_sleep", "cleat_complete_update", "cleat_log", "cleat_poll_update"},
}

// collectRequirements scans the workflow's package AND every non-stdlib
// package it imports for //cleat:require directives, adding the listed host
// functions to info.Used.
//
// Directive format:
//
//	//cleat:require ChildWorkflowWithOptions,AwaitAnyChild
//
// The directive names HostCallsOptions field names (not import names). They
// are resolved to import names via the hostFunctions table.
//
// IT READ THE TARGET PACKAGE ALONE UNTIL cleat#1617, and that is the whole
// defect. A library that makes host calls on the caller's behalf is exactly
// the thing that needs this directive -- the workflow's own source never
// mentions the call, so no amount of scanning the workflow finds it -- and the
// library is by definition an IMPORTED package. So the directive was ignored
// in precisely the case it exists for.
//
// cleat/dagrun had written one, correctly naming what it needs, sitting in the
// one place that could not act on it. `cleat build` exited 0, the module
// imported neither cleat_child_workflow_with_options nor cleat_await_any_child,
// and the workflow died on its first task with "the HostCalls runtime was not
// initialized". A reader checking "does dagrun declare its imports?" found a
// line saying yes.
//
// WHY EVERY NON-STDLIB PACKAGE AND NOT JUST THE cleat SDK. A user's own helper
// package, in their own module, is invisible to the old scan for the identical
// reason -- LoadPackages retains only what matched the build pattern. Scoping
// this to cleat's module would fix cleat's SDK and leave every user who splits
// workflows across two packages with the same silent failure.
//
// The direction is safe: a directive can only ADD an import, and only one that
// is already in the hostFunctions table. An import nothing calls costs a line
// in the module; a missing one is a workflow that dies at run time.
func collectRequirements(result *analyzer.AnalysisResult, info *UsageInfo) {
	fieldToImport := make(map[string]string)
	for _, hf := range hostFunctions {
		fieldToImport[hf.FieldName] = hf.ImportName
	}

	scan := func(pkg *analyzer.Package) {
		if pkg == nil {
			return
		}
		for _, file := range pkg.Files {
			for _, cg := range file.Comments {
				for _, c := range cg.List {
					text := c.Text
					const prefix = "//cleat:require "
					if !strings.HasPrefix(text, prefix) {
						continue
					}
					rest := text[len(prefix):]
					for _, field := range strings.Split(rest, ",") {
						field = strings.TrimSpace(field)
						if importName, ok := fieldToImport[field]; ok {
							info.Used[importName] = true
						}
					}
				}
			}
		}
	}

	scan(result.TargetPkg)
	for _, pkg := range result.ImportedPkgs {
		scan(pkg)
	}
}

// fieldImports is the FieldName -> imports lookup the usage scan runs on.
//
// Package-level so a test can exercise the real lookup rather than a rebuilt
// copy of it: a test that constructs its own map and then checks the map
// contains what it just put there cannot fail, which is what the first version
// of TestEveryHostFunctionRowReachesTheUsageScan did.
func fieldImports() map[string][]string {
	m := make(map[string][]string, len(hostFunctions))
	for _, hf := range hostFunctions {
		m[hf.FieldName] = append(m[hf.FieldName], hf.ImportName)
	}
	return m
}

// collectExposure reads the package-level `//cleat:exposure <class>` directive
// (cleat#1986 slice 2c) -- the source-level declaration of a workflow's exposure
// class.
//
// It is a //cleat: directive rather than an attribute on the entry point, for
// the reason collectRequirements above gives. `@cleatEntry` is a real decorator
// on the AssemblyScript path, where that toolchain's own transform reads it; on
// the Go path it is documentation. The Go loader classifies an entry point in
// analyzer.IsEntryPoint from exportedness, a receiver and generics -- it never
// consults a comment -- so an exposure written as an annotation there would
// compile, stamp nothing, and be silently ignored, which is the failure mode
// cleat#1617 records for the sibling directive.
//
// TARGET PACKAGE ONLY, and this is where it deliberately parts company with
// collectRequirements. //cleat:require is TRANSITIVE because the need is
// physical: a library makes a host call on the caller's behalf, so the compiled
// artifact really does need that import whoever named it. Exposure is not
// transitive in that way -- it is a policy statement about the DEFINITION being
// deployed, and cleat#1986 declares it "in the workflow source". Reading
// ImportedPkgs here would hand a dependency the choice of its importers'
// exposure, and the direction that goes wrong is FAIL-OPEN: a library declaring
// `public` would loosen every workflow that imports it, silently, in the field
// this feature exists to protect. A package that wants a different class is a
// package that is a deployment unit, and that is what `cleat build` is pointed
// at. TestAnImportedPackagesExposureIsNotInherited is the negative control.
//
// ONE CLASS PER PACKAGE. Two different classes are reported through
// ExposureConflict instead of resolved; see that field for why picking is the
// wrong merge for a single-valued declaration. A repeated IDENTICAL declaration
// is not a conflict -- two files may both state the class the package has.
func collectExposure(result *analyzer.AnalysisResult, info *UsageInfo) {
	// Guarded like the sibling's closure: a caller can reach AnalyzeUsage with a
	// result that loaded no target package, and the guard is what keeps that a
	// no-op rather than a panic.
	if result.TargetPkg == nil {
		return
	}

	const prefix = "//cleat:exposure "
	declared := make(map[string]bool)

	// TrimSpace before the prefix test, unlike collectRequirements: a trailing
	// \r on a CRLF file would otherwise leave the value as "internal\r", which
	// validates as neither class and fails the build with a confusing message.
	// It also rules out a value-less `//cleat:exposure`, which trims to the bare
	// directive and does not match the space-terminated prefix.
	for _, file := range result.TargetPkg.Files {
		for _, cg := range file.Comments {
			for _, c := range cg.List {
				text := strings.TrimSpace(c.Text)
				if !strings.HasPrefix(text, prefix) {
					continue
				}
				value := strings.TrimSpace(text[len(prefix):])
				if value == "" {
					continue
				}
				declared[value] = true
				info.Exposure = value
			}
		}
	}

	if len(declared) > 1 {
		values := make([]string, 0, len(declared))
		for v := range declared {
			values = append(values, v)
		}
		sort.Strings(values)
		info.Exposure = ""
		info.ExposureConflict = strings.Join(values, ", ")
	}
}

// collectHostCallsCalls walks a function body and records which HostCalls
// methods are called.
func collectHostCallsCalls(result *analyzer.AnalysisResult, fd *analyzer.FuncDecl, info *UsageInfo) {
	if fd.Ast.Body == nil || fd.Pkg.Info == nil {
		return
	}

	// Field name to imports. A SLICE, because the relation is one-to-many and a
	// map[string]string silently keeps only the last row.
	//
	// DurableCallWithOptions and DurableCallJSONWithOptions each have two rows
	// -- {cleat_call, ...} and {cleat_call_retry, ...} -- and cleat_call is
	// declared first, so the flattened map dropped it. A workflow whose only
	// durable call was h.DurableCallWithOptions then linked no cleat_call and
	// emitted no DurableCall field, and HostCallsImpl's own implementation
	// delegates to h.DurableCall -- which was nil. The call failed at RUN time
	// with "the HostCalls runtime was not initialized", a message that names
	// the entry point and points away from the binding. cleat#1005.
	//
	// It was invisible in any workflow that also called h.DurableCall for its
	// own reasons, because that marked the import used by another route.
	fieldToImport := fieldImports()

	// useHostCall records the imports a HostCalls method needs. Both routes to a host call use it: a method
	// the workflow names itself, and one a dependency function makes on its behalf (below).
	useHostCall := func(fieldName string) {
		for _, importName := range fieldToImport[fieldName] {
			if importName != "" {
				info.Used[importName] = true
			}
		}
		// Wrappers implemented over another host call. See compositeRequires.
		for _, importName := range compositeRequires[fieldName] {
			info.Used[importName] = true
		}
	}

	// Host calls made by functions the workflow merely invokes (cleat#3803, cleat#3805).
	//
	// This scan finds imports by spotting HostCalls methods in WORKFLOW source. A call inside an SDK function
	// -- cleat.NewPromiseTyped, Promise.Await, SagaTyped.Run, Selector.Select -- is invisible to that, and
	// the failure is silent: the module builds, imports nothing, and dies at run time with "the HostCalls
	// runtime was not initialized". This used to be answered by a hand list of "Type.Method" names, which a
	// package-level function or a method on a generic type could never be in. The summary is read from the
	// function's own body instead (analyzer.DepHostCalls), so there is no list to forget to extend.
	for _, ref := range result.DepReferences(fd) {
		for _, m := range ref.Summary.Methods {
			useHostCall(m)
		}
		if ref.Summary.PluginCall {
			info.Used["plugin_call"] = true
			info.Used["plugin_call_streaming"] = true
		}
		for _, n := range ref.Summary.PluginNames {
			info.Plugins[n] = true
		}
		for _, u := range ref.Summary.PluginUnresolved {
			info.UnresolvedPlugins = append(info.UnresolvedPlugins, UnresolvedPlugin{
				File: filepath.Base(fd.Pkg.Fset.Position(ref.Pos).Filename),
				Call: ref.Fn.Pkg().Name() + "." + ref.Fn.Name(),
				Expr: "plugin chosen inside it (" + u.Call + ")",
			})
		}
		for _, o := range ref.Summary.Opaque {
			info.addOpaque(OpaqueHostCall{
				Pos:    fd.Pkg.Fset.Position(ref.Pos).String(),
				Callee: ref.Fn.FullName(),
				Inside: o.Pos,
				Call:   o.Callee,
				Why:    o.Why,
			})
		}
	}

	// Plugin names (cleat#4526). Every call that names a plugin is read, and every method VALUE that could be
	// called with one later is recorded as unresolved: `pc := h.PluginCall` names nothing the build can read.
	calledSel := map[*ast.SelectorExpr]bool{}
	ast.Inspect(fd.Ast.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				calledSel[sel] = true
			}
		}
		return true
	})
	fileBase := func(pos token.Pos) string { return filepath.Base(fd.Pkg.Fset.Position(pos).Filename) }
	ast.Inspect(fd.Ast.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if site, ok := result.PluginCallSite(fd.Pkg, fd.Ast.Body, x); ok {
				if site.Resolved {
					info.Plugins[site.Name] = true
				} else {
					info.UnresolvedPlugins = append(info.UnresolvedPlugins, UnresolvedPlugin{File: fileBase(x.Pos()), Call: site.Call, Expr: site.Expr})
				}
			}
		case *ast.SelectorExpr:
			if !calledSel[x] {
				if site, ok := analyzer.MethodValuePluginSite(fd.Pkg, x); ok {
					info.UnresolvedPlugins = append(info.UnresolvedPlugins, UnresolvedPlugin{File: fileBase(x.Pos()), Call: site.Call, Expr: site.Expr})
				}
			}
		}
		return true
	})

	ast.Inspect(fd.Ast.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		selExpr, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		sel, ok := fd.Pkg.Info.Selections[selExpr]
		if !ok {
			return true
		}
		if !analyzer.HostCallsMethod(sel) {
			// Check for PluginCaller methods — map to plugin_call imports.
			if analyzer.PluginCallerMethod(sel) {
				info.Used["plugin_call"] = true
				info.Used["plugin_call_streaming"] = true
			}
			return true
		}
		fieldName := selExpr.Sel.Name
		useHostCall(fieldName)

		// Extract the child workflow name from the first argument.
		if fieldName == "ChildWorkflow" || fieldName == "ChildWorkflowWithOptions" || fieldName == "ChildWorkflowTyped" {
			if len(call.Args) > 0 {
				if name, ok := constantChildName(fd.Pkg, call.Args[0]); ok {
					info.Children[name] = true
				} else {
					info.UnresolvedChildren = append(info.UnresolvedChildren, UnresolvedChild{
						Pos:    fd.Pkg.Fset.Position(call.Args[0].Pos()).String(),
						Method: fieldName,
						Expr:   types.ExprString(call.Args[0]),
					})
				}
			}
		}
		return true
	})
}

// UnresolvedPlugin is one plugin call whose plugin name the build cannot know (cleat#4526).
type UnresolvedPlugin struct {
	File string // base name of the source file; no line, so a whitespace edit does not change the artifact
	Call string // the call as written, without its arguments
	Expr string // the expression the name could not be read from
}

// UnresolvedChild is one child-start call whose name the build cannot know.
type UnresolvedChild struct {
	Pos    string // file:line:col of the name argument
	Method string // ChildWorkflow, ChildWorkflowWithOptions or ChildWorkflowTyped
	Expr   string // the argument as written
}

// constantChildName reduces a child-name argument to its string value when the
// type checker knows it at compile time.
//
// Asking the checker rather than matching *ast.BasicLit is what makes a named
// constant resolve: until cleat#3500 only a literal at the call site did, so a
// workflow naming its children through `const childName = "..."` produced no
// pin and no warning. types.TypeAndValue.Value is set for every constant
// expression -- literal, named const, concatenation of constants -- and nil for
// anything evaluated at run time, so the same call separates the two.
//
// A raw-string literal also resolves correctly here, where the previous
// strings.Trim of double quotes left its backticks in the name.
func constantChildName(pkg *analyzer.Package, arg ast.Expr) (string, bool) {
	if pkg != nil && pkg.Info != nil {
		if tv, ok := pkg.Info.Types[arg]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
			return constant.StringVal(tv.Value), true
		}
	}
	// No type information for this node: fall back to the literal, the one
	// form that needs none.
	if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		if name, err := strconv.Unquote(lit.Value); err == nil {
			return name, true
		}
	}
	return "", false
}

// Count returns the number of used host functions.
func (u *UsageInfo) Count() int {
	return len(u.Funcs)
}

// AllUsage returns a UsageInfo naming every host function this package knows
// how to generate an adapter for.
//
// Exported for engine/guest_buffer_matches_the_host_test.go, which asserts that
// every adapter allocating an output buffer also grows it (cleat#1312). That
// check has to see ALL of them: generating from one fixture's usage would
// silently exempt whatever that fixture happens not to call, which is the shape
// of gap the test exists to close.
func AllUsage() *UsageInfo {
	u := &UsageInfo{Used: map[string]bool{}, Children: map[string]bool{}, Plugins: map[string]bool{}}
	for _, fn := range hostFunctions {
		if u.Used[fn.ImportName] {
			continue
		}
		u.Used[fn.ImportName] = true
		u.Funcs = append(u.Funcs, fn)
	}
	return u
}
