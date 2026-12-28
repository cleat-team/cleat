package engine

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// WASI preview1 has no policy of its own: a host either offers the whole
// interface or none of it. cleat offered the whole of it -- 46 functions, to
// every guest, on both backends -- while 16 are demanded by any shipped guest
// and the unreachable remainder includes the entire path_* and sock_* families.
// cleat#1381 asked which of them a durable-execution guest should be able to
// reach; the answer recorded there is an allowlist, and this table is it.
//
// WHAT BOUNDED THE UNUSED FUNCTIONS BEFORE THIS TABLE, and why it was not a
// policy: path_* and sock_* need a file descriptor to act on and cleat
// provisions none -- no WithFSConfig on wazero, no PreopenDir on wasmtime. So
// path_open failed for want of a preopened directory rather than because
// anything refused it. That is containment by configuration, one line away from
// being lost: a preopen added for a plugin would silently open a family of
// calls nobody had reasoned about. The functions were already bound; only their
// inputs were empty.
//
// A GUEST CAN CALL ONLY WHAT IT IMPORTS, which is what makes the refusals
// cheap: refusing a function no guest imports is unobservable. It is also why
// the refusal is a TRAP ON CALL rather than a refusal to load -- a guest that
// merely declares an import it never reaches keeps working.
//
// THE ALLOWLIST IS THE 16 FUNCTIONS SHIPPED GUESTS DEMAND, and the refused 30
// are exactly the ones nothing demands. cleat#1381 proposed refusing a
// seventeenth, poll_oneoff; that was implemented, measured, and reverted. Its
// entry below records why, and it is the one piece of this table worth reading
// before changing anything.
type wasiBucket int

const (
	// wasiDeterministic: same inputs, same result, no external state. Passed
	// through to the backend's own WASI implementation.
	wasiDeterministic wasiBucket = iota

	// wasiIntercepted: replaced by a recorded, replayable source. cleat#1300.
	wasiIntercepted

	// wasiFatal: refused loudly, because there is no replayable meaning.
	wasiFatal
)

func (b wasiBucket) String() string {
	switch b {
	case wasiDeterministic:
		return "deterministic"
	case wasiIntercepted:
		return "intercepted"
	case wasiFatal:
		return "fatal"
	}
	return "unknown"
}

// wasiPolicyEntry is one function's bucket and the reason it is in it. The
// reason is not decoration: the buckets for args_*, environ_* and fd_read are
// statements about cleat's CONFIGURATION rather than about the functions, and a
// reader who cannot tell those apart from the genuine ones will move the wrong
// entry when the configuration changes.
type wasiPolicyEntry struct {
	bucket wasiBucket
	reason string
}

// wasiPreview1Policy is the stated list. Every function the host offers must
// appear here exactly once; TestTheWasiPolicyCoversEveryOfferedFunction fails
// if the offered set and this table's keys differ in either direction, so a
// dependency bump that adds a 47th function turns red rather than defaulting it
// to something by accident.
var wasiPreview1Policy = map[string]wasiPolicyEntry{
	// ---- demanded by shipped guests, and allowed (15) ----------------------
	"args_get": {wasiDeterministic,
		"cleat sets no args, so this returns empty. A fact about the configuration, " +
			"not about the function: it stops being true the moment anything passes argv."},
	"args_sizes_get": {wasiDeterministic, "as args_get."},
	"clock_time_get": {wasiIntercepted,
		"realtime is replaced by the durable clock; monotonic is REAL elapsed time with a floor, " +
			"not replayed and not synthetic (cleat#1300 removed the step-per-read counter). " +
			"See registerWasiDeterminism for why the two domains are sourced apart."},
	"environ_get": {wasiDeterministic,
		"cleat calls nothing that populates the environment, so this returns empty. " +
			"A configuration fact, as args_get -- InheritEnv would invalidate it."},
	"environ_sizes_get": {wasiDeterministic, "as environ_get."},
	"fd_close": {wasiDeterministic,
		"descriptor bookkeeping over an empty descriptor table; consistent answers."},
	"fd_fdstat_get":       {wasiDeterministic, "descriptor introspection; as fd_close."},
	"fd_fdstat_set_flags": {wasiDeterministic, "descriptor introspection; as fd_close."},
	"fd_prestat_dir_name": {wasiDeterministic, "reports the preopens, of which cleat provisions none."},
	"fd_prestat_get":      {wasiDeterministic, "as fd_prestat_dir_name."},
	"fd_read": {wasiDeterministic,
		"deterministic BY ACCIDENT: no stdin is configured, so it reports EOF. The same " +
			"fragility as environ_* -- this describes cleat's configuration, not WASI."},
	"fd_write": {wasiDeterministic,
		"THE WEAKEST ENTRY IN THIS TABLE, and deliberately allowed anyway. It writes to " +
			"the host's stderr, capped at DefaultWasmtimeGuestStderrBytes per execution attempt " +
			"and then one host marker line with the rest dropped (cleat#5301); a suspended core " +
			"module resumes in a new store with a fresh budget, so the bound is per attempt and " +
			"not per run id. Not state, but an unrecorded side effect " +
			"that repeats on every replay, so it is not deterministic in the sense the other " +
			"rows are. cleat's replayable path is DurableLog. It is allowed because refusing " +
			"it removes a guest's panic output, which is the one thing you need when a guest " +
			"fails. cleat#1381 left this as 'intercept or accept'; accepting is the reversible " +
			"half of that and routing it through the host logger is the open follow-up."},
	"proc_exit":   {wasiDeterministic, "already how a guest terminates."},
	"random_get":  {wasiIntercepted, "replaced by the seeded source cleat_random uses. cleat#1300."},
	"sched_yield": {wasiDeterministic, "a hint with no observable result."},

	// poll_oneoff is ALLOWED, and cleat#1381 proposed refusing it. The proposal
	// was tried here and reverted, because the measurement behind it does not
	// generalise the way it appears to.
	//
	// WHAT THE ISSUE MEASURED IS TRUE: it does not block. It spins on nanotime
	// until the deadline passes, and under a clock that does not advance it
	// spins forever -- 51,177,005 host calls in twenty seconds for a 500ms
	// sleep (cleat#1300). A guest timer is also unrecorded and re-executes on
	// replay, and cleat's answer to sleeping is DurableSleepMs.
	//
	// WHAT MAKES IT UNREFUSABLE ANYWAY: the Go runtime calls it, on paths that
	// have nothing to do with a guest asking to sleep. Refusing it broke
	// TestAGuestKilledByTheMemoryLimitIsNotReportedAsSuccess and
	// TestTheHostRunsDefersOfAnOOMKilledWorkflow -- an out-of-memory guest
	// parks a goroutine through poll_oneoff, the trap replaced the memory
	// failure with a WASI refusal, and the host's OOM classification no longer
	// recognised it and reported the workflow as SUCCEEDING. That is a
	// regression of IMPROVEMENT-PLAN 3.71, traded for refusing a function every
	// Go guest needs.
	//
	// AND NOTE HOW THE EVIDENCE FOR REFUSING IT WAS COLLECTED, because it is
	// the more useful half. A probe counted poll_oneoff calls across three
	// ordinary runs of testdata/basic -- a success, a guest error, and a
	// three-call long_running -- and found zero every time. "Imported but never
	// called" was a true statement about the population measured and a false
	// one about the function: none of those three runs was under memory
	// pressure, which is the condition that reaches it. A happy-path census
	// cannot see a path taken only when something is going wrong.
	//
	// It terminates in practice because the monotonic clock is real elapsed
	// time and poll_oneoff itself is served by cleat (registerPollOneoff,
	// wasmtime_poll_oneoff.go). The fixed step per read this comment used to
	// cite was removed in cleat#1300: a fixed step made a real 500ms guest sleep
	// take 62.5s, so it must not come back. The determinism concern is real and
	// it belongs to the CLOCK (cleat#1300), which is intercepted, rather than to
	// this allowlist.
	"poll_oneoff": {wasiDeterministic,
		"called by the Go runtime's scheduler, not only by guest sleeps; refusing it " +
			"makes an OOM-killed workflow report success. See the comment above."},

	// ---- offered, demanded by nothing, refused (30) ------------------------
	// Refusing these costs nothing today and would be a breaking change later,
	// which is the argument for doing it now. clock_res_get is the one the
	// issue proposed as deterministic; it is refused here because no guest
	// demands it and the recorded decision defaults the undemanded to fatal.
	// Moving it is a one-line change if a guest ever needs it.
	"clock_res_get":           {wasiFatal, "undemanded. cleat#1381 proposed deterministic; the decision defaults the undemanded to fatal."},
	"fd_advise":               {wasiFatal, "positional/file I/O has no replayable meaning in a workflow."},
	"fd_allocate":             {wasiFatal, "positional/file I/O has no replayable meaning in a workflow."},
	"fd_datasync":             {wasiFatal, "positional/file I/O has no replayable meaning in a workflow."},
	"fd_fdstat_set_rights":    {wasiFatal, "rights amplification over a descriptor table cleat does not populate."},
	"fd_filestat_get":         {wasiFatal, "filesystem metadata; external state."},
	"fd_filestat_set_size":    {wasiFatal, "filesystem mutation."},
	"fd_filestat_set_times":   {wasiFatal, "filesystem mutation."},
	"fd_pread":                {wasiFatal, "positional I/O has no replayable meaning in a workflow."},
	"fd_pwrite":               {wasiFatal, "positional I/O has no replayable meaning in a workflow."},
	"fd_readdir":              {wasiFatal, "directory enumeration; external state."},
	"fd_renumber":             {wasiFatal, "descriptor table mutation."},
	"fd_seek":                 {wasiFatal, "positional I/O has no replayable meaning in a workflow."},
	"fd_sync":                 {wasiFatal, "filesystem durability; cleat's durability is the event history."},
	"fd_tell":                 {wasiFatal, "positional I/O has no replayable meaning in a workflow."},
	"path_create_directory":   {wasiFatal, "filesystem mutation."},
	"path_filestat_get":       {wasiFatal, "filesystem metadata; external state."},
	"path_filestat_set_times": {wasiFatal, "filesystem mutation."},
	"path_link":               {wasiFatal, "filesystem mutation."},
	"path_open":               {wasiFatal, "filesystem access; the family this policy most exists to refuse."},
	"path_readlink":           {wasiFatal, "filesystem metadata; external state."},
	"path_remove_directory":   {wasiFatal, "filesystem mutation."},
	"path_rename":             {wasiFatal, "filesystem mutation."},
	"path_symlink":            {wasiFatal, "filesystem mutation."},
	"path_unlink_file":        {wasiFatal, "filesystem mutation."},
	"proc_raise":              {wasiFatal, "signals the host process; not a workflow's business."},
	"sock_accept":             {wasiFatal, "network I/O is not replayable; cleat's answer is DurableCall."},
	"sock_recv":               {wasiFatal, "network I/O is not replayable; cleat's answer is DurableCall."},
	"sock_send":               {wasiFatal, "network I/O is not replayable; cleat's answer is DurableCall."},
	"sock_shutdown":           {wasiFatal, "network I/O is not replayable; cleat's answer is DurableCall."},
}

// wasiIsFatal reports whether a WASI preview1 function is refused.
//
// An UNKNOWN NAME IS FATAL. That is the recorded default and it is the half
// that matters: a function this table has never heard of is exactly the case
// the policy exists for, and defaulting it to allowed would make the table a
// denylist wearing an allowlist's name.
func wasiIsFatal(name string) bool {
	e, ok := wasiPreview1Policy[name]
	return !ok || e.bucket == wasiFatal
}

// ---- WASI preview 2 (the component path) ----------------------------------
//
// cleat#1381, the half the preview1 table above did not cover. A component guest does not import
// wasi_snapshot_preview1; it imports whole INTERFACES (`wasi:clocks/wall-clock@0.2.6`), and
// wasmtime_component_linker_add_wasip2 offers every one of them at once. It cannot subtract: the
// C API has no way to list what it defined and none to remove one. So the policy is enforced in two
// layers, and the table below is the single place both read from.
//
// LAYER A, REFUSAL AT INSTANTIATION. Before anything is linked, the component's own import list is
// read (checkWasiPreview2Policy, component_cgo.go) and an import that is not a key of this table,
// or that is not at a 0.2.x version, refuses the run, naming the interface, wrapped as ErrPermanent.
// That is default-fatal, and it is the only thing that can be: a guest cannot call what the linker
// would not even let it import. It covers wasi:http/* (cleat never links wasi-http), every future
// interface a toolchain bump adds, and every other WASI generation.
//
// LAYER B, TRAP ON CALL, for the interfaces a shipped guest IMPORTS but must not USE. Refusing the
// import would break the guest, which is the same argument preview1 makes for trapping where it
// could have refused to load. The sockets are the case: componentize-py imports all seven, and no
// guest has any use for one. A function-only interface can be shadowed whole (the same mechanism
// registerWasiDeterminismImports uses, and measured to work on it); a resource-bearing one cannot,
// because shadowing replaces the instance and drops the resource types its guests import. So what
// is trapped is the CAPABILITY ROOT -- the function that mints the first handle -- and the
// resource-bearing interfaces behind it become wasiP2Gated: nothing in them is reachable without a
// handle, and no handle can be had. wasiP2TrapFuncs is where that list lives, beside the table and
// free of cgo so the offered-set test can read it; component_cgo.go holds no interface name.
//
// THE FILESYSTEM ROOT IS ANSWERED EMPTY, NOT TRAPPED, and that is a measurement that went the other way once. preopens' get-directories is the only
// source of a descriptor, so it is the root to cut. It was first trapped, because a held-through-a-sleep run of the real C# and the real Python
// component both passed with it trapped -- neither calls it on its way up. That was a happy-path census, and the full engine run caught what it
// could not: wasi-libc calls get-directories on the FIRST PATH OPERATION, so Python's import search (a stat per sys.path entry) reached it, and a
// workflow that imports a module missing from the build trapped with this policy's text instead of raising ModuleNotFoundError. So the function
// stays callable and returns the empty list -- what it returned before, because cleat preopens nothing -- but now by the policy and not by the
// WasiConfig: a preopen added for a plugin can no longer silently open a family of calls nobody reasoned about, which is the loss the preview1
// table's header describes. filesystem/types is then gated: no descriptor exists.
//
// WHAT IS NOT IN THIS TABLE IS REFUSED. An interface that is not a key is fatal, at any version.
type wasiP2Bucket int

const (
	// wasiP2Deterministic: passed through to wasmtime's own implementation.
	wasiP2Deterministic wasiP2Bucket = iota
	// wasiP2Intercepted: replaced by cleat's own answer: the recorded, replayable clock and entropy (registerWasiDeterminismImports), or a fixed empty one (wasiP2EmptyResults).
	wasiP2Intercepted
	// wasiP2Fatal: a function-only capability root, shadowed with a trap (wasiP2TrapFuncs).
	wasiP2Fatal
	// wasiP2Gated: refused because its handles come only from a wasiP2Fatal root. Not shadowable (it carries resources) and not reachable.
	wasiP2Gated
)

func (b wasiP2Bucket) String() string {
	switch b {
	case wasiP2Deterministic:
		return "deterministic"
	case wasiP2Intercepted:
		return "intercepted"
	case wasiP2Fatal:
		return "fatal"
	case wasiP2Gated:
		return "gated"
	}
	return "unknown"
}

// wasiP2Entry is one interface's bucket and the reason it is in it. Same contract as wasiPolicyEntry: the reason says whether the entry is a
// fact about the interface or about cleat's configuration.
type wasiP2Entry struct {
	bucket wasiP2Bucket
	reason string
}

const (
	wasiP2ConfigOnly = "A fact about cleat's configuration, not about the interface. "
	wasiP2NotReplay  = "Passed through and NOT replayable: it reads the host's real monotonic clock (cleat#4396 measured it differing between a run and its replay). " +
		"It is not shadowed because its functions return pollables and a durable-sourced monotonic clock starved the Go GC pacer (cleat#1386), and it is " +
		"never described as synthetic -- cleat#1300 removed the step-per-read counter because a fixed step made a real 500ms sleep take 62.5s. "
)

// wasiPreview2Policy is the stated list, keyed by interface WITHOUT its version (wasiP2Lookup applies the version rule). Every interface the
// linked wasmtime offers must be here exactly once, with wasi:http/* the one deliberate exception; TestWasiP2OfferedSetMatchesTheTable fails
// when the runtime's offered set and these keys differ in either direction, so a bump that adds a 28th interface turns red rather than being
// offered by default.
var wasiPreview2Policy = map[string]wasiP2Entry{
	// ---- intercepted: cleat's recorded, replayable source (4) --------------
	"wasi:clocks/wall-clock":    {wasiP2Intercepted, "the durable clock. cleat#1410; shadowed at every version the guest imports."},
	"wasi:random/random":        {wasiP2Intercepted, "the seeded source cleat_random uses. cleat#1410."},
	"wasi:random/insecure":      {wasiP2Intercepted, "as random: CPython does not promise which it uses, and 'insecure' is about entropy quality, not determinism."},
	"wasi:random/insecure-seed": {wasiP2Intercepted, "as random; a tuple<u64,u64>, not a u64 (cleat#4396)."},

	// ---- deterministic: passed through (14) ---------------------------------
	"wasi:clocks/monotonic-clock": {wasiP2Deterministic, wasiP2NotReplay + "Allowed because both shipped guests reach it (Python time.monotonic, C# Stopwatch) and sleeps must take real time."},
	// io/poll is the p2 poll_oneoff, and the same argument decides it: refusing it is not available. Every blocking stream read and every
	// monotonic-clock subscription waits through it, so a trap here is a trap on the first stdio call. p1's poll_oneoff was proposed fatal and
	// REVERTED (see its entry above): the Go runtime parks a goroutine through it on paths that have nothing to do with a guest sleep, and refusing it
	// made an OOM-killed workflow report success. The p2 reason is the same shape and it is a wait, not a read: what it waits ON is the clock.
	"wasi:io/poll":             {wasiP2Deterministic, "the p2 poll_oneoff: blocking waits (stream reads, monotonic-clock subscriptions) go through it, so refusing it refuses all of stdio. Not replayable when the pollable is a real timer; that belongs to the clock (cleat#4396), not to this list. p1's poll_oneoff was reverted from fatal for the same reason."},
	"wasi:io/streams":          {wasiP2Deterministic, "reads and writes on handles cleat hands out: stdin is closed, stdout is not inherited, stderr is the host's and capped per execution (cleat#5301). See cli/stdin, cli/stdout, cli/stderr."},
	"wasi:io/error":            {wasiP2Deterministic, "an error value; no state."},
	"wasi:cli/environment":     {wasiP2Deterministic, wasiP2ConfigOnly + "The environment is two fixed variables (PYTHONHOME, PYTHONPATH), the arguments are empty and there is no initial cwd; it stops being true when anything is added to the WasiConfig."},
	"wasi:cli/exit":            {wasiP2Deterministic, "already how a guest terminates (proc_exit's p2 form)."},
	"wasi:cli/stdin":           {wasiP2Deterministic, wasiP2ConfigOnly + "No stdin is configured, so a read is EOF. As p1's fd_read, deterministic by accident."},
	"wasi:cli/stdout":          {wasiP2Deterministic, wasiP2ConfigOnly + "Not inherited, so writes are discarded."},
	"wasi:cli/stderr":          {wasiP2Deterministic, "THE WEAKEST ENTRY HERE, as p1's fd_write: a guest's stderr is written to the host's stderr, capped at DefaultWasmtimeGuestStderrBytes per execution (one host marker line, then the rest dropped; a component held through a host wait keeps its budget; a suspension, retry or replay starts a new store and a new budget), but it is still an unrecorded side effect that repeats on every replay. Allowed because refusing it removes a guest's panic output, the one thing needed when it fails."},
	"wasi:cli/terminal-input":  {wasiP2Deterministic, "a resource type; the only way to get one is terminal-stdin, which reports none."},
	"wasi:cli/terminal-output": {wasiP2Deterministic, "as terminal-input."},
	"wasi:cli/terminal-stdin":  {wasiP2Deterministic, wasiP2ConfigOnly + "Reports no terminal because stdin is not one."},
	"wasi:cli/terminal-stdout": {wasiP2Deterministic, wasiP2ConfigOnly + "Reports no terminal because stdout is not inherited."},
	"wasi:cli/terminal-stderr": {wasiP2Deterministic, wasiP2ConfigOnly + "Reports no terminal."},

	// ---- intercepted, then gated: the filesystem (2) ---------------------------
	"wasi:filesystem/preopens": {wasiP2Intercepted, "the only source of a descriptor, and ANSWERED EMPTY whatever the WasiConfig says (wasiP2EmptyResults), so no directory can be handed " +
		"out by a preopen added later. NOT trapped, and the reason is a measurement: wasi-libc calls get-directories on the first PATH operation -- a stat during " +
		"Python's import search included -- so a trap turns every `import` of a missing module into a policy trap instead of ModuleNotFoundError. Found by " +
		"a_python_workflow_that_imports_a_module_late_says_the_module_was_not_in_the_build_test, which no happy-path run reaches. See the header above."},
	"wasi:filesystem/types": {wasiP2Gated, "methods on a descriptor, which preopens never gives; resource-bearing, so not shadowable. Filesystem I/O has no replayable meaning in a workflow."},

	// ---- fatal, then gated: the sockets (7) -----------------------------------
	// componentize-py imports all seven and no guest needs one; C# imports none. cleat's answer to the network is DurableCall.
	"wasi:sockets/instance-network":  {wasiP2Fatal, "the only source of a network handle; the capability root for ip-name-lookup, tcp and udp. Trapped on call. Network I/O is not replayable; cleat's answer is DurableCall."},
	"wasi:sockets/tcp-create-socket": {wasiP2Fatal, "the only source of a tcp-socket. Trapped on call. Not replayable; cleat's answer is DurableCall."},
	"wasi:sockets/udp-create-socket": {wasiP2Fatal, "the only source of a udp-socket. Trapped on call. Not replayable; cleat's answer is DurableCall."},
	"wasi:sockets/network":           {wasiP2Gated, "resource and error types only; a network handle comes only from instance-network, which traps."},
	"wasi:sockets/ip-name-lookup":    {wasiP2Gated, "resolve-addresses takes a network handle, which instance-network never gives. Resource-bearing, so not shadowable."},
	"wasi:sockets/tcp":               {wasiP2Gated, "methods on a tcp-socket, which tcp-create-socket never gives. Resource-bearing, so not shadowable."},
	"wasi:sockets/udp":               {wasiP2Gated, "methods on a udp-socket, which udp-create-socket never gives. Resource-bearing, so not shadowable."},
}

// wasiP2TrapFuncs lists, for each wasiP2Fatal interface, the functions Layer B replaces with a trap. Function-only interfaces: each entry is
// every function the interface has, so shadowing the instance whole drops nothing a guest could import. cgo-free so the tests read it; the
// functions' result types are taken from the guest's own import, as registerWasiDeterminismImports does.
var wasiP2TrapFuncs = map[string][]string{
	"wasi:sockets/instance-network":  {"instance-network"},
	"wasi:sockets/tcp-create-socket": {"create-tcp-socket"},
	"wasi:sockets/udp-create-socket": {"create-udp-socket"},
}

// wasiP2EmptyResults lists the functions Layer B answers with an EMPTY LIST instead of trapping: wasi:filesystem/preopens get-directories. cgo-free
// for the same reason as wasiP2TrapFuncs. Each key is a wasiP2Intercepted table entry.
var wasiP2EmptyResults = map[string][]string{
	"wasi:filesystem/preopens": {"get-directories"},
}

// wasiP2Lookup resolves an import name to its table entry. It accepts ONLY `wasi:<pkg>/<iface>@0.2.<n>`: the version is part of a component
// import's name, a later generation is a different set of function shapes, and an unversioned import is not something toolchains emit. Anything
// else is not found, hence fatal. It returns the interface key as well so a caller can name it.
func wasiP2Lookup(importName string) (iface string, e wasiP2Entry, ok bool) {
	i := strings.LastIndex(importName, "@")
	if i < 0 {
		return "", wasiP2Entry{}, false
	}
	iface, ver := importName[:i], importName[i+1:]
	if !wasiP2VersionRE.MatchString(ver) {
		return iface, wasiP2Entry{}, false
	}
	e, ok = wasiPreview2Policy[iface]
	return iface, e, ok
}

var wasiP2VersionRE = regexp.MustCompile(`^0\.2\.[0-9]+$`)

// wasiP2IsFatal reports whether an import in the wasi: namespace is refused. UNKNOWN IS FATAL, as wasiIsFatal: an interface this table has never
// heard of, or one at a version it does not accept, is exactly the case the policy exists for. A wasiP2Fatal entry is NOT refused at import:
// refusing it would break the guests that import it and never call it; it is refused on call.
func wasiP2IsFatal(importName string) bool {
	_, _, ok := wasiP2Lookup(importName)
	return !ok
}

// wasiP2Refusal returns the error that refuses a component, or nil. importNames are the component's top-level import names; only the `wasi:`
// namespace is judged here (cleat's own `cleat:host-calls/*` are not WASI, and an import nothing provides fails at link with wasmtime's own
// message). It names every refused import and wraps ErrPermanent: a guest that imports what the policy refuses cannot be fixed by retrying.
func wasiP2Refusal(importNames []string) error {
	var refused []string
	for _, n := range importNames {
		if strings.HasPrefix(n, "wasi:") && wasiP2IsFatal(n) {
			refused = append(refused, n)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	sort.Strings(refused)
	return NewPermanentError("wasi-policy", "", fmt.Errorf(
		"component imports WASI interface(s) cleat's preview 2 policy does not allow: %s (wasi_policy.go wasiPreview2Policy lists what is allowed; "+
			"anything unlisted, at any version outside 0.2.x, and all of wasi:http is refused, cleat#1381)", strings.Join(refused, ", ")))
}

// wasiP2RefusalMessage is the trap text for a call to a wasiP2Fatal function.
func wasiP2RefusalMessage(iface, fn string) string {
	return "cleat: " + iface + "." + fn + " is refused by the WASI preview 2 policy (wasi_policy.go): " + wasiPreview2Policy[iface].reason
}
