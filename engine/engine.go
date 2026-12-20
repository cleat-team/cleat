package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"time"

	"sync"
	"sync/atomic"

	"github.com/tetratelabs/wazero"

	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// DebugTiming enables verbose per-step/per-execution timing output to stderr
// and structured logs. Set the CLEAT_DEBUG_TIMING=1 environment variable to
// enable it. Default off — timing I/O adds measurable overhead at high concurrency.
var DebugTiming = os.Getenv("CLEAT_DEBUG_TIMING") == "1"

// Engine provides cleat execution semantics (Execute/Replay) on top of a
// Runtime using a checkpoint/replay model.
type Engine struct {
	hostCallTrace HostCallTraceOptions
	// quotaExemptRows: rows the engine wrote into this run's history that are not guest events: the seed (cleat#5050). Set at executor start, read on the flush path.
	quotaExemptRows atomic.Int64

	rt                  *Runtime
	caller              ServiceCaller
	fetcher             Fetcher
	signalStore         SignalStore
	promiseStore        PromiseStore
	updateStore         UpdateStore
	state               WorkflowState
	workflowID          string
	childWfStore        ChildWorkflowStore
	concurrencyKeyStore ConcurrencyKeyStore
	compactionState     *CompactionState
	// compactionTailChecksum is the stored checksum of the first retained row,
	// for a compaction state with no PrevChecksum. See WithCompactionTailChecksum.
	compactionTailChecksum string
	pluginRegistry         *PluginRegistry
	pluginStreamRegistry   *PluginStreamRegistry
	streamHub              *StreamHub
	pluginCallGuard        *PluginCallGuard
	pluginCallObserver     PluginCallObserver
	tenantID               string
	db                     *sql.DB // the engine's database for engine statements, per-step flushes, and lifecycle work
	maxRetries             int     // retry ceiling; 0 = MaxRetryAttempts
	schema                 string  // PostgreSQL schema name

	defName                string
	defVersion             int
	versionValidateFn      func() error
	allowVersionMismatch   bool
	workflowEventVerifier  func(ctx context.Context, workflowID string) error
	failOnChecksumMismatch bool

	workerID   string
	generation int64 // generation this workerID claimed the workflow under; see WithGeneration

	// canStartNewWork gates every fresh durable call, in addition to (not
	// instead of) the cancellation poll in freshCall. cleat#2008 decision 2:
	// unlike HeartbeatBatchFenced (decision 1), which tells a SPECIFIC
	// execution its fence is gone, this answers a question no per-run query
	// can: "has MY OWN heartbeat been failing for so long that I can no
	// longer vouch for ANY run I hold?" A worker cut off from the database
	// cannot tell fenced-out from merely-unconfirmed, so it must refuse new
	// work across the board rather than assume it is still fine.
	//
	// nil means "always allowed" -- the same fail-open default the
	// cancellation poll uses, and for the same reason: most callers of
	// NewEngine (cleatctl replay, cleat run_embedded, wasmtest) have no
	// worker and no heartbeat to be presumed lost.
	canStartNewWork func() bool

	// shutdownRequested signals a worker-level shutdown (SIGINT/SIGTERM, or the
	// watchdog's poison-pill exit) to code that is WAITING inside a durable call
	// rather than starting one. cleat#2020: every wasmtime host function's ctx is
	// built from context.Background() (engine/wasmtime_hostfuncs.go), never
	// derived from the caller's context, so the three ctx.Done()/ctx.Err() checks
	// in durablecalls.go (the backoff wait and the two fire-and-forget sites)
	// could never fire -- not a CGO limitation like cleat#2008's execCtx finding,
	// just the wrong context source. canStartNewWork above only gates the START
	// of a fresh call; this is checked from inside an in-progress wait.
	//
	// nil means "never signalled" -- the same fail-open default as
	// canStartNewWork, for the same reason: most callers of NewEngine
	// (cleatctl replay, cleat run_embedded, wasmtest) have no worker shutdown to
	// observe. A nil channel blocks forever in a select, which is exactly that
	// behaviour.
	shutdownRequested <-chan struct{}

	// hardStopCtx, when non-nil, is cancelled at grace expiry (cleat#2287): a
	// request that an in-flight durable call abort and its run suspend, so
	// another worker reclaims the run without overlapping the aborted call.
	// Distinct from shutdownRequested above, which fires at the FINAL cancel --
	// the hard-stop must precede the release of the run's fence, so the call's
	// outcome is written back before w.cancel() (see gracefulShutdown).
	//
	// nil means "never hard-stopped", the same fail-open default as
	// shutdownRequested: callers of NewEngine with no worker have no hard-stop
	// to observe.
	hardStopCtx context.Context

	wasmInstanceTimeout    time.Duration
	wasmWallClockCeiling   time.Duration
	hostRetryBudgetCeiling time.Duration
	defaultWorkflowTimeout time.Duration

	// This tenant's overrides for the two fields above, and this run's own,
	// read from the store once per execution and clamped to them. See
	// engine/tenant_settings.go. The values are kept so that the several
	// call sites in executor.go cost one query between them rather than one
	// each -- an Engine carries one workflowID and one tenantID, so nothing is
	// shared across workflows. Only a successful read sets a *Loaded flag: a
	// failed one is retried by the next call, and is never kept as "no
	// overrides" (cleat#3565).
	limitsMu             sync.Mutex
	tenantSettingsLoaded bool
	tenantSettingsValue  TenantSettings
	runLimitsLoaded      bool
	runLimitsValue       TenantSettings

	deferPassBudget time.Duration // total for one runDefers pass; see WithDeferPassBudget
	deferPhase      bool          // this execution is a defer segment; see WithDeferPhase
	// wakeSource resumes a parked run. nil means no wait parks: each suspends, which is every engine unless the worker has turned residency on and
	// handed this run a handle (WithResidency, resident.go) and every engine in a test that does not assign one; see parkOrSuspend (park.go).
	wakeSource wakeSource
	// claimCheck is asked, from parkOrSuspend and nowhere else, every time a held run is about to return to its guest: is this execution still the one the store
	// has the run assigned to? An error means it is not, OR that the answer could not be had, and the run is suspended instead of resumed. WithResidency sets it
	// together with wakeSource, and installs neither without it, so a held run cannot exist without a way to revalidate (cleat#4162, PR 2c).
	claimCheck func(ctx context.Context) error
	// publishState writes the run's query state to the store before the run is HELD, from parkOrSuspend (park.go publishForHold): a held run does not return to the worker, and the
	// worker writes query state only when an execution returns. nil means this handle cannot publish, so a run WITH query state is refused, not held. WithResidency and
	// WithQueryStatePublisher set it; complete_update also publishes through it before it settles a caller's promise (cleat#4546).
	publishState func(ctx context.Context, state map[string]string) error
	// markHeld and clearHeld record in the store that this run is held (cleat#4275), so that its holder's death is noticed at the held window and not the ordinary one. They are set
	// together or not at all: a mark with no clear would leave a run that has gone back to its guest looking held. markHeld runs at hold admission, clearHeld when a hold ends and
	// BEFORE claimCheck, both from parkOrSuspend and nowhere else.
	markHeld             func(ctx context.Context) error
	clearHeld            func(ctx context.Context) error
	stopAtLastStoppable  bool         // a defer segment over a killed run; see WithStopAtLastStoppable
	killedWithDefersOwed atomic.Bool  // a component guest was stopped before its wrapper ran its defers; see KilledWithDefersOwed
	nowFn                func() int64 // wall clock for sleep-deadline decisions; see WithClock
	workflowStartMs      int64        // workflow row's created_at; anchors an empty history, see WithWorkflowStartTime

	continueAsNewHandler func(ctx context.Context, currentRunID, workerID string, generation int64, defName string, defVersion int, newInput string, newEvents []EventRecord, result string, queryState map[string]string, priority int) (newRunID string, err error)

	encryption               *PayloadEncryption
	encryptSensitivePayloads bool
	workflowStore            WorkflowStore

	maxQuotaEvents          int
	maxQuotaChildren        int
	maxQuotaConcurrencyKeys int
	maxQuotaSchedules       int

	backends             map[string]WasmBackend
	defaultBackend       string
	maxEventsPerWorkflow int // triggers auto-ContinueAsNew; 0 = unlimited
	initialEventCount    int
	requireSignalAuth    bool
	signalAuthCheck      func(ctx context.Context, targetWorkflowID, callerDefName string) error
	traceID              string // W3C Trace Context trace-id
	stepCallback         ReplayStepCallback
	logger               *slog.Logger

	childBindingPolicy   string // from WASM metadata; defines how child versions are resolved
	childBindingOverride string // from env/flag; overrides policy for debugging (e.g. "latest")

	noPerStepFlush bool // skip per-step flushEvent; rely on FinalizeWorkflowSegment for persistence

	// ambiguityResolver is consulted when replay finds a call whose outcome
	// was never recorded (IMPROVEMENT-PLAN 1.4 phase E). Nil means ambiguity
	// is reported to the workflow, which is the behaviour without it.
	ambiguityResolver AmbiguityResolver

	// idempotencyKeyReplayer re-dispatches a pending call under its ORIGINAL
	// idempotency key when replay finds its outcome unrecorded, for an
	// operation declared to support it (cleat#2897, decision (c)). Nil means
	// this path is never tried -- resolveAmbiguity falls straight to
	// ambiguityResolver (if any) and then to [AMBIGUOUS], exactly as before
	// this existed.
	idempotencyKeyReplayer IdempotencyKeyReplayer

	// idempotencyKeyOps holds the "service.operation" keys declared to
	// support idempotency-key replay (cleat#2897). Disjoint from the keys in
	// ambiguityLookup's caller-side map by construction -- validated at
	// worker boot, because the two are different capabilities a service
	// either has or does not, not a precedence to choose between at runtime.
	idempotencyKeyOps map[string]bool

	// idempotencyKeyRetention bounds how long after the original dispatch a
	// pending call may still be replayed under its original key. Beyond a
	// service's own key-retention window, a resend is no longer a dedupe
	// candidate -- it is a NEW call under a key the service has already
	// forgotten, which is the one case this mechanism exists to avoid
	// (cleat#2897 item 3; see docs/durable-calls.md's "A 404 answer is a
	// PROMISE" paragraph for the sibling hazard this mirrors). Zero means
	// DefaultIdempotencyKeyRetention.
	idempotencyKeyRetention time.Duration

	// intentOps holds the "service.operation" keys declared as
	// WriteAheadIntent (IMPROVEMENT-PLAN 1.4 phase D). Empty means every call
	// is AtLeastOnce, which is what shipped before and costs nothing.
	intentOps map[string]bool

	flusherRegistry  *TenantFlusherRegistry // per-tenant adaptive batch flushers based on step rate
	flushRetryWindow time.Duration          // how long a failed event flush is retried; 0 = DefaultFlushRetryWindow

	cancellationCheckInterval time.Duration // throttle PollCancellation; 0 = every step

	Metrics *prometheus.Metrics

	wasmCumulativeAllocMax int64         // max cumulative WASM allocation in bytes (0 = unlimited)
	wasmCumulativeAlloc    *atomic.Int64 // shared cumulative allocation counter in bytes
}

// WithSignalStore sets the signal store.
func WithSignalStore(ss SignalStore) EngineOption { return func(e *Engine) { e.signalStore = ss } }

// WithPromiseStore sets the promise store.
func WithPromiseStore(ps PromiseStore) EngineOption { return func(e *Engine) { e.promiseStore = ps } }

// WithUpdateStore supplies the store the engine delivers update requests from.
//
// Without it DurablePollUpdate finds nothing and a workflow simply never sees
// an update -- which is what every environment did before updates were
// implemented end to end. It is not silently optional in the worker: see
// cmd/cleat-worker/setup.go, which asserts the exec store satisfies it.
func WithUpdateStore(us UpdateStore) EngineOption { return func(e *Engine) { e.updateStore = us } }

// WithWorkflowState sets the workflow state for version info.
func WithWorkflowState(ws WorkflowState) EngineOption { return func(e *Engine) { e.state = ws } }

// WithWorkflowID sets the workflow instance ID.
func WithWorkflowID(id string) EngineOption { return func(e *Engine) { e.workflowID = id } }

// WithTraceID sets the W3C Trace Context trace-id.
func WithTraceID(id string) EngineOption { return func(e *Engine) { e.traceID = id } }

// WithChildWorkflowStore sets the child workflow store.
func WithChildWorkflowStore(cws ChildWorkflowStore) EngineOption {
	return func(e *Engine) { e.childWfStore = cws }
}

// WithFetcher sets the Fetcher that serves cleat_fetch. Without one every
// cleat_fetch fails, and the error says how to supply one.
//
// cmd/cleat-worker calls it only when started with --enable-workflow-fetch,
// with a Fetcher that goes through the same egress guard as
// DurableCall("http", "fetch") (cleat#3377). An embedding host supplies its
// own, and then its own policy is the only one: cleat's egress guard does not
// wrap a Fetcher it did not build.
func WithFetcher(f Fetcher) EngineOption { return func(e *Engine) { e.fetcher = f } }

func WithConcurrencyKeyStore(cks ConcurrencyKeyStore) EngineOption {
	return func(e *Engine) { e.concurrencyKeyStore = cks }
}

// WithCompactionState sets the compaction state.
func WithCompactionState(cs *CompactionState) EngineOption {
	return func(e *Engine) { e.compactionState = cs }
}

// WithCompactionTailChecksum supplies the stored checksum of the first row a
// compaction kept, for a compaction state written before cleat#3837 that has no
// PrevChecksum. Without it a resumed run chains its next event from nothing and
// fails verification on the one after.
func WithCompactionTailChecksum(checksum string) EngineOption {
	return func(e *Engine) { e.compactionTailChecksum = checksum }
}

// WithDefName sets the workflow definition name.
func WithDefName(name string) EngineOption { return func(e *Engine) { e.defName = name } }

// WithDefVersion sets the workflow definition version.
func WithDefVersion(v int) EngineOption { return func(e *Engine) { e.defVersion = v } }

// WithPluginRegistry sets the plugin registry.
func WithPluginRegistry(pr *PluginRegistry) EngineOption {
	return func(e *Engine) { e.pluginRegistry = pr }
}

// WithPluginStreamRegistry sets the streaming plugin registry.
func WithPluginStreamRegistry(psr *PluginStreamRegistry) EngineOption {
	return func(e *Engine) { e.pluginStreamRegistry = psr }
}

// WithStreamHub sets the worker-local live tail for plugin stream chunks.
//
// Optional, and absent by default: an engine with no hub records and persists
// chunks exactly as before and publishes nowhere, which is what an embedded
// engine or a test wants. Only the worker, which serves the SSE route, sets it.
func WithStreamHub(h *StreamHub) EngineOption {
	return func(e *Engine) { e.streamHub = h }
}

// WithTenantID sets the tenant ID.
func WithTenantID(id string) EngineOption { return func(e *Engine) { e.tenantID = id } }

// WithPluginCallGuard sets the plugin call guard, which authorizes one WASM
// plugin's call_plugin call into another.
//
// NEVER CALLED IN PRODUCTION, and if it were, still NEVER CONSULTED -- two
// separate absences, and that is a decision rather than a gap. This option
// itself has no non-test caller: grepping the bare name would also match this
// comment and the declaration below, so ask for the CALL SHAPE instead --
// `grep -rn 'WithPluginCallGuard(' --include='*.go' . | grep -v _test.go |
// grep -v '^engine/engine.go:.*func '` -- which returns nothing.
// pluginCallGuard.Check is reached at both call_plugin sites in plugins.go,
// each gated on `s.callerPluginName != ""` -- and nothing outside a _test.go
// file ever assigns callerPluginName (see its own comment in types.go), so
// even a worker that DID configure a guard here would find that condition
// false on every real invocation.
//
// This is not WithAmbiguityResolver's shape (nil is a designed no-op default
// for an optional embedder feature) -- it is a guard for a call path,
// call_plugin between WASM plugins, that PluginLoader.LoadPlugin cannot
// currently reach either: LoadPlugin has no non-test callers
// (IMPROVEMENT-PLAN 3.315). Wiring this guard's trigger ahead of the thing it
// guards would be backwards, so `engine_option_reachability_test.go`'s
// exemption table excuses this option with exactly that reasoning. cleat#1873
// puts the same reasoning here, where a reader of this function -- rather
// than of a reachability guard's exemption list -- will find it.
func WithPluginCallGuard(g *PluginCallGuard) EngineOption {
	return func(e *Engine) { e.pluginCallGuard = g }
}

// WithPluginCallObserver sets a post-invocation observer, and no shipped binary
// sets one.
//
// An embedder API: cmd/cleat-worker instruments plugin calls with metrics and
// tracing instead, so an unset observer is the designed default rather than a
// gap, and leaving it nil costs nothing. Recorded here rather than only in
// engine_option_reachability_test.go's exemption table, which is where this
// decision lived until cleat#1878 -- a reachability guard's exemption list is
// not where anyone reads an API's intent.
//
// Since cleat#5167 the observer is CALLED, which until then it was not: it is
// invoked after every real plugin function invocation, on both plugin call
// paths in engine/plugins.go -- the unary path with the function's own duration
// and error, and the streaming path once the stream has finished draining (the
// duration runs to the drain, and the error is what the stream function
// returned, never a later engine failure such as a marshal error). It does NOT
// fire where no function ran: a replay serving a recorded answer invokes
// nothing, and neither does a call refused before the function is reached (no
// registry, unregistered, the call guard, a secret-only violation, the
// dispatcher's stop/suspend/defer refusal). A replay that re-invokes does fire,
// because the function really ran.
//
// The observer is now the only callback that sees a PANICKING plugin: a panic
// inside a registered function is turned into a *plugin.PanicError, and this
// hook receives it together with the failed call's duration. The worker's
// metrics take names and a duration and nothing else, and its span ends before
// the error is recorded, so neither can carry it.
//
// It may be called from several workflow executions concurrently, and it is not
// recovered: an observer must not panic, the same contract every other engine
// callback has.
func WithPluginCallObserver(o PluginCallObserver) EngineOption {
	return func(e *Engine) { e.pluginCallObserver = o }
}

// WithSchema sets the PostgreSQL schema name.
func WithSchema(schema string) EngineOption { return func(e *Engine) { e.schema = schema } }

// WithDB sets a tenant-scoped DB connection.
func WithDB(db *sql.DB) EngineOption { return func(e *Engine) { e.db = db } }

// WithWorkflowStore sets the workflow store.
func WithWorkflowStore(store WorkflowStore) EngineOption {
	return func(e *Engine) { e.workflowStore = store }
}

// WithRequireSignalAuth enables signal authorization checks.
func WithRequireSignalAuth(v bool) EngineOption { return func(e *Engine) { e.requireSignalAuth = v } }

// WithSignalAuthCheck sets signal authorization function.
func WithSignalAuthCheck(fn func(ctx context.Context, targetWorkflowID, callerDefName string) error) EngineOption {
	return func(e *Engine) { e.signalAuthCheck = fn }
}

// WithEncryption sets encryption at rest for sensitive event payloads.
func WithEncryption(enc *PayloadEncryption, enabled bool) EngineOption {
	return func(e *Engine) {
		e.encryption = enc
		e.encryptSensitivePayloads = enabled
	}
}

// WithMaxQuotaEvents sets the max events before quota/auto-ContinueAsNew.
func WithMaxQuotaEvents(n int) EngineOption {
	return func(e *Engine) { e.maxQuotaEvents = n; e.maxEventsPerWorkflow = n }
}

// WithMaxQuotaChildren sets the max child workflows per workflow.
func WithMaxQuotaChildren(n int) EngineOption { return func(e *Engine) { e.maxQuotaChildren = n } }

// WithMaxQuotaSchedules sets the max cron schedules a tenant may hold.
//
// Unlike the other three quotas this one is per tenant, not per workflow: a
// schedule outlives the run that created it, so counting them against that
// run would let a workflow create its limit, exit, and be started again.
// Zero means unlimited, matching the others.
func WithMaxQuotaSchedules(n int) EngineOption {
	return func(e *Engine) { e.maxQuotaSchedules = n }
}

// WithMaxQuotaConcurrencyKeys sets the max concurrency keys per workflow.
func WithMaxQuotaConcurrencyKeys(n int) EngineOption {
	return func(e *Engine) { e.maxQuotaConcurrencyKeys = n }
}

// WithWasmCumulativeAllocationMax sets the max cumulative WASM linear memory
// allocation in bytes (0 = unlimited) and the shared atomic counter used to
// track current cumulative allocation across all concurrent engines.
func WithWasmCumulativeAllocationMax(maxBytes int64, counter *atomic.Int64) EngineOption {
	return func(e *Engine) {
		e.wasmCumulativeAllocMax = maxBytes
		e.wasmCumulativeAlloc = counter
	}
}

// WithMaxRetryAttempts sets a ceiling on retry attempts.
func WithMaxRetryAttempts(n int) EngineOption { return func(e *Engine) { e.maxRetries = n } }

// WithInitialEventCount sets the starting event count.
func WithInitialEventCount(n int) EngineOption { return func(e *Engine) { e.initialEventCount = n } }

// WithVersionValidation sets version compatibility validation.
func WithVersionValidation(fn func() error) EngineOption {
	return func(e *Engine) { e.versionValidateFn = fn }
}

// WithAllowVersionMismatch allows replay despite version compatibility failures.
//
// EMBEDDER API, deliberately not a worker flag -- `engine_option_reachability_test.go`'s
// exemption table: "escape hatch, deliberately not a worker flag." `cleat-worker`
// never calls this; an embedder that links the engine directly can, when it has
// its own reason to trust a mismatched version. cleat#1871 moved this and
// WithAmbiguityResolver's reachability decisions from the guard's exemption
// list, where an API's own reader would not find them, onto the option itself.
func WithAllowVersionMismatch(allow bool) EngineOption {
	return func(e *Engine) { e.allowVersionMismatch = allow }
}

// WithWorkflowEventVerifier sets checksum verification for replay.
func WithWorkflowEventVerifier(fn func(ctx context.Context, workflowID string) error, failOnMismatch bool) EngineOption {
	return func(e *Engine) { e.workflowEventVerifier = fn; e.failOnChecksumMismatch = failOnMismatch }
}

// WithWorkerID sets the worker instance identifier.
func WithWorkerID(id string) EngineOption { return func(e *Engine) { e.workerID = id } }

// WithCanStartNewWork gates every fresh durable call on fn, in addition to
// the existing cancellation poll. cleat#2008 decision 2: the worker passes a
// closure over its own heartbeat health, so an execution stops starting new
// durable calls once its worker's heartbeats have been failing longer than
// the reclaim window -- not because THIS run's fence is known lost (that is
// decision 1, HeartbeatBatchFenced), but because the worker can no longer
// tell.
func WithCanStartNewWork(fn func() bool) EngineOption {
	return func(e *Engine) { e.canStartNewWork = fn }
}

// WithShutdownSignal wires a worker's own shutdown channel (closed on
// SIGINT/SIGTERM, or the watchdog's poison-pill exit) into the engine so a
// durable call WAITING in progress -- a backoff sleep, a fire-and-forget
// send's delay -- can abort promptly instead of running out its own timeout.
// cleat#2020: the per-host-call ctx durablecalls.go receives is always
// context.Background()-derived, so ctx.Done() there can never fire; this is
// the channel that replaces it at the three sites that need to observe
// shutdown while waiting, not starting.
//
// ch is typically w.ctx.Done() from the worker's own context.Context. nil (or
// never calling this option) means shutdown is never observed here, which is
// correct for callers with no worker to shut down.
func WithShutdownSignal(ch <-chan struct{}) EngineOption {
	return func(e *Engine) { e.shutdownRequested = ch }
}

// WithResidency gives this run the worker's resident set as its wake source, so a wait that is due soon may be held on the worker instead of
// suspended (cleat#4162). nil, which is what a set that is not enabled hands out, changes nothing: every wait suspends as it always has.
//
// A handle whose ResidentRunInfo carries no ClaimCheck installs NOTHING, so nothing is held and every wait suspends. The check is what a held run uses to prove the
// store still has it assigned to this worker before it goes back to the guest, and a hold without one is a run that can act after it has been terminated, cancelled
// or reclaimed (measured on a real worker, cleat#4162): failing closed here means the omission cannot be a silent one.
func WithResidency(r *ResidentRun) EngineOption {
	return func(e *Engine) {
		if r != nil && r.info.ClaimCheck != nil {
			e.wakeSource = r
			e.claimCheck = r.info.ClaimCheck
			if r.info.PublishState != nil { // never replaces a publisher WithQueryStatePublisher installed: the two are the same function on a worker
				e.publishState = r.info.PublishState
			}
			if r.info.MarkHeld != nil && r.info.ClearHeld != nil {
				e.markHeld, e.clearHeld = r.info.MarkHeld, r.info.ClearHeld
			}
		}
	}
}

// WithQueryStatePublisher gives this execution a way to write the run's query state to the store WITHOUT ending its segment: the same fenced write a held run uses
// (Store.PublishQueryState, cleat#4162), now also used when an update's outcome is settled (cleat#4546). Without one the engine behaves exactly as it did before: the
// state is stored when the segment ends, and a caller whose update promise resolved mid-segment may read the previous state until then. A library user that embeds the
// engine with no publisher keeps that behaviour, and the documentation says so. nil installs nothing.
func WithQueryStatePublisher(publish func(ctx context.Context, state map[string]string) error) EngineOption {
	return func(e *Engine) {
		if publish != nil {
			e.publishState = publish
		}
	}
}

// WithHardStopSignal wires a worker's hard-stop context into the engine so an
// in-flight durable call aborts and its run suspends rather than riding out its
// own timeout (cleat#2287). Fired at grace expiry, before the final w.cancel();
// see hardStopCtx. ctx is typically the worker's own hard-stop context, which
// the worker cancels at grace expiry.
func WithHardStopSignal(ctx context.Context) EngineOption {
	return func(e *Engine) { e.hardStopCtx = ctx }
}

// shutdownObserved reports whether the worker's shutdown signal has fired. It is what makes every host call
// that would start fresh work refuse (stopBeforeNewWork): a run being cut off by shutdown must not go on to
// do new work, above all not the compensation a guest runs when it is told a call failed (cleat#2285).
func (e *Engine) shutdownObserved() bool {
	select {
	case <-e.shutdownRequested:
		return true
	default:
		return false
	}
}

// hardStopObserved reports whether the worker's hard-stop has fired. It is what
// turns an aborted call into a suspend rather than a FAIL or a COMPLETE
// (cleat#2287): after the call is aborted, the run must suspend and requeue, not
// finalize, or the aborted call's outcome (unknown, mid-flight) becomes a
// workflow result.
func (e *Engine) hardStopObserved() bool {
	if e.hardStopCtx == nil {
		return false
	}
	select {
	case <-e.hardStopCtx.Done():
		return true
	default:
		return false
	}
}

// WithGeneration sets the generation this workerID claimed the workflow
// instance under (workflow_instances.generation at claim time).
//
// Paired with WithWorkerID, this is what lets the per-step flush path
// (engine/flush.go, engine/adaptive_flush.go) and the write-ahead-intent path
// (engine/store_intent.go) fence their writes the same way
// CompleteWorkflow/FailWorkflow/FinalizeWorkflowSegment already fence theirs:
// a write only lands if the claim it was made under is still current. See
// engine.fencingEnabled.
//
// Deliberately not folded into WithWorkerID or inferred from it: a claimed
// workflow's generation is never 0 (ClaimWorkflows always runs
// `generation = generation + 1` before handing a workflow to an engine), so
// leaving this unset (generation stays its zero value) keeps fencing off by
// construction for every existing caller that constructs an Engine without
// going through a claim -- tests, cleattest, embedded, and any Engine built
// with WithWorkerID for an unrelated reason (e.g. continueAsNewHandler's
// hand-off identity). Fencing only turns on when both the worker identity and
// a real, non-zero generation are supplied together.
func WithGeneration(generation int64) EngineOption {
	return func(e *Engine) { e.generation = generation }
}

// fencingEnabled reports whether this engine has enough information to fence
// its per-step and write-ahead-intent writes to the claim it was constructed
// under. See WithGeneration for why both conditions are required.
func (e *Engine) fencingEnabled() bool {
	return e.workerID != "" && e.generation != 0 && e.workflowStore != nil
}

// WithWASMInstanceTimeout bounds GUEST EXECUTION for one invocation.
//
// It is the epoch fence, and since IMPROVEMENT-PLAN 3.90 it measures only time
// the guest is actually running: a host call made on the guest's behalf -- a
// service call, a plugin call, a DB write, a retry loop's backoff -- costs it
// nothing. See engine/wasmtime_hostbudget.go.
//
// It is NOT a bound on how long an invocation may take in wall-clock terms.
// That is WithWasmWallClockCeiling, and the two are deliberately separate
// because they answer different questions: "is this guest runaway?" and "has
// this been going too long?".
func WithWASMInstanceTimeout(d time.Duration) EngineOption {
	return func(e *Engine) { e.wasmInstanceTimeout = d }
}

// WithWasmWallClockCeiling bounds the WALL CLOCK of one invocation, including
// time spent inside host calls, as a context deadline.
//
// This exists because until IMPROVEMENT-PLAN 3.90 there was no such thing:
// wasmInstanceTimeout was applied BOTH as the epoch fence and as a context
// deadline, so the two questions above had one answer and a workflow waiting on
// slow services died as though it were a runaway guest. Separating them is what
// lets an in-host retry loop keep its worker for the duration of a short policy
// (3.88) without the guest being killed for waiting.
//
// d <= 0 keeps the pre-3.90 behaviour -- the ceiling falls back to
// wasmInstanceTimeout -- so an embedder that sets only the instance timeout
// keeps the wall-clock bound it already had rather than silently losing it.
// Pass a large value to raise the ceiling; there is deliberately no way to
// remove it entirely, because an un-timed host call would otherwise hold a
// worker slot forever.
func WithWasmWallClockCeiling(d time.Duration) EngineOption {
	return func(e *Engine) { e.wasmWallClockCeiling = d }
}

// wallClockCeiling is the deadline the executor applies, with the fallback
// described on WithWasmWallClockCeiling resolved and this tenant's override
// clamped to it (3.94 step 3).
//
// The clamp direction is the point: the flag is a CEILING, so a tenant can
// lower its own wall-clock bound but never raise it past what the operator
// granted. See ClampToCeiling for why that has to hold and what would break it.
func (e *Engine) wallClockCeiling(ctx context.Context) time.Duration {
	operator := e.wasmWallClockCeiling
	if operator <= 0 {
		operator = e.wasmInstanceTimeout
	}
	return e.resolveLimit(ctx, operator,
		func(t TenantSettings) time.Duration { return t.WasmWallClockCeiling })
}

// perExecutionInstanceTimeout is the bound on guest EXECUTION that the CALLER
// tiers ask for -- this run's, tightened against its tenant's -- or 0 when
// neither set one.
//
// cleat#1187 added the run tier here rather than in resolveLimit because this
// value's operator ceiling is not an Engine field (see below), so the clamp
// against it happens in the backend. Composing run-against-tenant first and
// letting the backend clamp the result to the operator preserves the same
// chain the other two get from resolveLimit:
//
//	min(run, tenant, operator)
//
// The name changed from tenantInstanceTimeout when the run tier arrived: it is
// no longer only the tenant's number, and a resolver named for one tier that
// silently returns two is how the next reader gets it wrong.
//
// Deliberately UNCLAMPED, which is the one asymmetry in this file. The other
// two resolvers (wallClockCeiling, hostRetryBudget) clamp here because the
// operator's value is an Engine field. The instance timeout's operator value is
// not: it lives on the backend, set from --wasm-instance-timeout when the
// worker constructs it, and the Engine never sees it. So the raw value is
// handed to PerExecution and clamped inside the backend, where both numbers are
// in scope. See WasmBackend.PerExecution and IMPROVEMENT-PLAN 3.94 step 5b.
//
// e.wasmInstanceTimeout is NOT the ceiling to clamp against. It is a separate,
// engine-level option that 3.90 deliberately stopped applying as an epoch fence
// -- it survives only as wallClockCeiling's fallback -- so clamping to it here
// would reintroduce the conflation 3.90 removed, and would bound a tenant by a
// number the operator's flag never set.
func (e *Engine) perExecutionInstanceTimeout(ctx context.Context) time.Duration {
	return ClampToCeiling(
		e.runLimits(ctx).WasmInstanceTimeout,
		e.tenantSettings(ctx).WasmInstanceTimeout,
	)
}

// DefaultHostRetryBudget is the ceiling applied when an operator sets none.
//
// It is 60s because that is the value the Go and Rust SDKs each compiled in
// before §3.94 step 4 moved the decision here, and every engine constructed
// without WithHostRetryBudget -- which is every test, and every embedded use --
// must keep behaving the way it did. The four §3.88 threshold tests are the
// check on that: they are not modified by this change and must stay green.
//
// Deliberately well below --wasm-wall-clock-ceiling's 5m default rather than
// close to it, for the reason the SDK constant gave: the ceiling covers the
// WHOLE invocation, so a threshold near it would let one retry policy consume
// the entire budget and leave nothing for the rest of the workflow.
const DefaultHostRetryBudget = 60 * time.Second

// WithHostRetryBudget sets the operator's CEILING on how much worst-case
// backoff a retry policy may carry and still be run on the host, inside one
// segment, holding the worker slot.
func WithHostRetryBudget(d time.Duration) EngineOption {
	return func(e *Engine) { e.hostRetryBudgetCeiling = d }
}

// hostRetryBudget resolves the host-retry budget for the tenant on this
// execution, clamped to the operator's ceiling.
//
// Same clamp direction as wallClockCeiling, and for the same reason: a tenant
// may lower its own budget -- pushing more policies onto the suspending path,
// which costs the tenant latency and costs the operator nothing -- but may
// never raise it and hold a shared worker slot for longer than the operator
// allowed.
func (e *Engine) hostRetryBudget(ctx context.Context) time.Duration {
	operator := e.hostRetryBudgetCeiling
	if operator <= 0 {
		operator = DefaultHostRetryBudget
	}
	return e.resolveLimit(ctx, operator,
		func(t TenantSettings) time.Duration { return t.HostRetryBudget })
}

// maxWorkflowDuration resolves --max-workflow-duration through this tenant's
// and this run's overrides.
//
// SCOPE: one execution segment, not a workflow's whole lifetime -- see
// TenantSettings.MaxWorkflowDuration. cleat#1117 changed who may set the bound,
// not what it spans.
//
// cleat#1117. This was the last execution limit left as a bare worker flag,
// and the reason it could not stay one is that a worker process is not a
// tenancy boundary: one worker serves many tenants, so a process-wide deadline
// applies one tenant's operational policy to another's workflows. 3.94 fixed
// that for the other three limits and this one was not carried across.
//
// NO OPERATOR FALLBACK, and the asymmetry with its two siblings is deliberate.
// wallClockCeiling falls back to the instance timeout and hostRetryBudget to
// DefaultHostRetryBudget, because each has a meaningful default. This flag
// defaults to 0 meaning "no limit", and ClampToCeiling already reads a
// non-positive ceiling as "operator unbounded -- take the tenant's value". So
// passing the flag through unchanged is what lets a tenant set a deadline on a
// deployment where the operator set none, which is the common case and the
// point of the feature. Substituting a fallback here would silently impose a
// bound no operator asked for.
func (e *Engine) maxWorkflowDuration(ctx context.Context) time.Duration {
	return e.resolveLimit(ctx, e.defaultWorkflowTimeout,
		func(t TenantSettings) time.Duration { return t.MaxWorkflowDuration })
}

// resolveLimit is THE precedence rule, written once.
//
// cleat#1187 asked for exactly that -- "one precedence rule, stated once and
// tested once, rather than three implementations":
//
//	operator flag  >=  tenant setting  >=  per-run override
//
// Each tier may LOWER and never raise, which falls straight out of applying
// ClampToCeiling twice: the tenant's value is clamped to the operator's, and
// the run's is clamped to that result. A tier that set nothing contributes
// nothing, because ClampToCeiling treats a non-positive value as "no override"
// and returns the ceiling unchanged.
//
// The direction is the whole point and is not symmetric. Read ClampToCeiling's
// own comment before adding a fourth tier or a fourth field: "smaller is safer"
// holds for every setting here because each one bounds a resource the caller
// consumes, and a future floor-shaped setting would need the opposite
// comparison. Using this for one would grant precisely the escalation the
// clamp exists to refuse.
func (e *Engine) resolveLimit(ctx context.Context, operator time.Duration, field func(TenantSettings) time.Duration) time.Duration {
	tenant := ClampToCeiling(field(e.tenantSettings(ctx)), operator)
	return ClampToCeiling(field(e.runLimits(ctx)), tenant)
}

// runLimits returns this run's own overrides, reading them if ensureLimits has
// not. It mirrors tenantSettings, including how it fails: see there.
//
// Read rather than carried on the claim, deliberately. The claim projects
// through fifteen sites and is the hottest statement in the system; this is one
// query per execution, kept after the first success, on the same shape the
// tenant tier uses. If per-execution reads ever become the bottleneck, both
// tiers should move together.
func (e *Engine) runLimits(ctx context.Context) TenantSettings {
	if err := e.ensureLimits(ctx); err != nil {
		e.log().ErrorContext(ctx, "per-run limits are unavailable; this call sees no overrides",
			"tenant_id", e.tenantID, "workflow_id", e.workflowID, "error", err)
	}
	return e.runLimitsValue
}

// WithDefaultWorkflowTimeout sets the total workflow timeout.
func WithDefaultWorkflowTimeout(d time.Duration) EngineOption {
	return func(e *Engine) { e.defaultWorkflowTimeout = d }
}

// DefaultDeferPassBudget bounds one whole cleanup pass -- every defer a failed
// workflow registered, together -- rather than each defer separately.
//
// It is deliberately generous rather than tight. The bound that was missing is
// an *aggregate* one: before it, N defers each got a fresh copy of the
// backend's per-invocation budget, so the worst case grew without limit in N
// (see runDefers for the measurements). Five minutes leaves every plausible
// legitimate cleanup pass untouched -- a defer that needs longer than the
// workflow's own instance timeout is already outside what this engine bounds --
// while turning "unbounded in N" into a fixed ceiling.
//
// Set it deliberately with WithDeferPassBudget if a workload has many slow,
// legitimate defers.
const DefaultDeferPassBudget = 5 * time.Minute

// WithDeferPassBudget bounds a whole runDefers pass. d <= 0 keeps
// DefaultDeferPassBudget.
//
// The budget is shared by every defer in the pass: configureStore takes the
// tighter of the remaining time and the backend's own timeout, so a defer that
// runs long leaves less for the ones after it. That is the intent -- the thing
// being bounded is the worker slot, not any individual callback.
func WithDeferPassBudget(d time.Duration) EngineOption {
	return func(e *Engine) { e.deferPassBudget = d }
}

// WithDeferPhase marks this execution as a defer segment: the workflow is
// replayed for the sole purpose of running its outstanding defers, because its
// terminal outcome has already been decided elsewhere and no instance existed
// to run them in. IMPROVEMENT-PLAN 3.35 phase 5.
//
// It changes one thing: when the replay ends in a suspension -- which is the
// normal way it ends, because a workflow worth terminating is usually one that
// is waiting -- the host drains the guest's defer table on the still-live
// instance instead of letting the segment end there. See
// wasmtimeBackend.runGuestDefersAfterSuspend for why the suspension is what
// makes this possible rather than an obstacle to it.
//
// The engine fails the execution rather than proceeding if the backend cannot
// honour it. A defer segment that silently skipped the drain would report the
// workflow's cleanup as done, which is the failure mode 3.81 exists to record.
func WithDeferPhase() EngineOption {
	return func(e *Engine) { e.deferPhase = true }
}

// WithStopAtLastStoppable makes a defer segment replay a KILLED run only as far as the last host call the engine can
// refuse, and stop there (cleat#4079). It has no effect without WithDeferPhase.
//
// A killed run's history ends where its last call returned, not where the body was cut off, so an ordinary segment would
// replay the whole history and then let the body carry on from there. Carrying on is the problem: a body killed in a loop
// that makes no further call never reaches a fresh call to refuse, and runs until it is killed again. Stopping at the last
// stoppable event instead makes the guest unwind at a call, where the defers can run.
//
// Only a component guest can be stopped this way: a core module drains its defers in place after a kill, so the worker
// does not set this for one.
func WithStopAtLastStoppable() EngineOption {
	return func(e *Engine) { e.stopAtLastStoppable = true }
}

// KilledWithDefersOwed reports whether the last execution stopped a COMPONENT guest (a trap, the execution fence, an
// instruction limit, a timeout) before the guest's own wrapper could run the defers it had registered (cleat#4079).
//
// It is false for a guest that failed through its own entry point, because that wrapper drains the defer table on the error
// path, and false for a core module, which the engine drains in place. When it is true the cleanup has NOT happened and
// cannot happen in this process: a trapped component instance cannot be re-entered. The worker routes such a run through a
// defer segment on a fresh instance.
func (e *Engine) KilledWithDefersOwed() bool { return e.killedWithDefersOwed.Load() }

// WithContinueAsNewHandler sets a handler for atomic ContinueAsNew transitions.
func WithContinueAsNewHandler(fn func(ctx context.Context, currentRunID, workerID string, generation int64, defName string, defVersion int, newInput string, newEvents []EventRecord, result string, queryState map[string]string, priority int) (newRunID string, err error)) EngineOption {
	return func(e *Engine) { e.continueAsNewHandler = fn }
}

// WithBackend registers a WasmBackend for a language key.
func WithBackend(language string, backend WasmBackend) EngineOption {
	return func(e *Engine) {
		if e.backends == nil {
			e.backends = make(map[string]WasmBackend)
		}
		e.backends[language] = backend
	}
}

// WasmtimeLanguages are the guest languages served by the wasmtime backend.
// Everything else falls back to the wazero Runtime.
//
// This is the single source of truth, and it is single deliberately. There used
// to be two: cmd/cleat-worker registered "go" alone, and cleat/wasmtest
// registered go, assemblyscript, python and java. They disagreed in both
// directions -- the harness ran Python on a backend the worker never sends it
// to, and neither routed Rust -- so a test passing in the harness said nothing
// about the configuration the product actually runs.
//
// Membership means "verified to load and execute on wasmtime", not "ought to
// work". Each entry here was run before it was added:
//
//   - go: the primary path and the backend of record (CLAUDE.md).
//
//   - java: reached wasmtime for a long time by accident --
//     DetectLanguage could not identify it and defaulted to "go" -- and was
//     confirmed to load and execute before being named explicitly. See 2.72.
//     (AssemblyScript was in this entry too, and was removed with its SDK in
//     cleat#4023: see removedGuestLanguages, which says what a module declaring it
//     now gets.)
//
//   - rust: exercised by tests/cross-language, which builds the same
//     wasm32-unknown-unknown cdylib that `cleat build --target rust` ships. All
//     seven tests pass on wasmtime, including both cross-replay directions
//     (execute under one runtime, replay the recorded history under the other),
//     plus TestPluginCalls_Wasm_Rust in the plugin harness.
//
//     Rust was previously excluded on the grounds that "wasmtime-go v44 still
//     crashes on fn.Call for Rust cdylib core modules". That does not
//     reproduce. The reason was true when written, as far as anyone can tell,
//     and outlived its cause -- the same shape as the stale CGO_ENABLED=0 note
//     in CLAUDE.md. Until 2026-08-04 it could not have been rechecked cheaply:
//     tests/cross-language built wasm32-wasip1 rather than the shipped target,
//     so the suite covered an artifact no user runs.
//
//   - python: added 2026-08-05, and it is the entry whose history is worth
//     knowing. Python is a Component Model guest, not a core module, so it
//     takes backend_wasmtime.go's component branch rather than the ordinary
//     instantiation path. There are two implementations of that branch: the
//     native one in component_cgo.go, which hands the component to wasmtime's
//     own Component Model runtime, and a hand-rolled decomposition path that
//     re-implements shared-everything dynamic linking in Go.
//
//     Only the second one ever ran. The native path sat behind the
//     wasmtime_component_cgo build tag, which no build, CI job, Makefile or
//     Dockerfile set, so every build got a stub that returned "not built" and
//     fell through to decomposition -- where componentize-py output stops at
//     `undefined element: out of bounds table access` instantiating instance
//     52 (module 8). Three sessions read that error as the state of
//     Python-on-wasmtime. It was the state of the fallback.
//
//     With the headers vendored (engine/wasmtimeinc) so the tag could be
//     dropped, the same component runs: executes, records its durable call,
//     returns. No change to the component path's logic was needed -- it was
//     correct and uncompiled. Verified with a real HostHandler on a component
//     componentize-py built fresh, not on the stale checked-in fixture, and
//     the acceptance test named in IMPROVEMENT-PLAN 2.72,
//     TestPythonWasmEndToEnd, is unskipped.
//
// Absent, and why:
//
//   - nothing. Every language cleat builds for is served by wasmtime. See
//     IMPROVEMENT-PLAN 3.30 for what that leaves the wazero runtime doing:
//     it is no longer the fallback for any language, and an unfenced backend
//     that nothing routes to is a liability rather than a safety net.
//
// See IMPROVEMENT-PLAN.md 2.72 and 1.5/2.28.
//
// "javascript" is the TypeScript/JavaScript guest built on Javy (cleat#3825), and it is a
// LABEL ahead of the build chain: it selects the wasmtime backend's direct-export path
// (the one rust takes, and assemblyscript did until cleat#4023) and nothing else. The language is IN DEVELOPMENT,
// and tiers.yaml grants it no support claim; the label was here first so that the module's
// own declaration would be true, instead of a TypeScript module having to call itself "rust"
// to be routed. The prototype measured that routing on its own branch (its Phase 0), not
// here. It was deliberately kept OUT of deferSegmentLanguages below until the guest
// decoded the sentinel and the plugin exported something to drain; cleat#3826 added it there,
// and the verification is recorded beside that entry.
//
// "csharp" is the C# guest built with componentize-dotnet (cleat#4080; the spike is cleat#4077), and like "javascript" before it
// it is a LABEL ahead of the build chain: it makes a module that declares itself C# routable to the wasmtime backend, and nothing
// else. The language is IN DEVELOPMENT and tiers.yaml grants it no support claim. It is a component, not a core module, so it
// reaches the component path (like python); the spike measured that a C# component that carries a cleat.metadata section naming
// "csharp" ran as csharp once this label existed, and that one WITHOUT the section is detected as "python" and routed as a Python
// guest, which is why the build chain's stamp is mandatory (C# PR 2). Whether it is a defer-segment language is decided at
// deferSegmentLanguages below, with the test that earns it (C# PR 3), not by this label.
var WasmtimeLanguages = []string{"go", "java", "rust", "python", "javascript", "csharp"}

// removedGuestLanguages are guest languages cleat once built for and no longer does, mapped to what an operator is told. A module
// that declares one is REFUSED, by name, rather than reaching resolveBackend's generic "no WASM backend registered for guest
// language", which reads as a typo in the module's metadata when the truth is that the toolchain is gone.
//
// The refusal applies whether or not the engine has any backend registered. With none (cleatctl replay|debug, cleat run_embedded,
// cleat-bench, cleat/wasmtest) the module would otherwise fall through to the wazero runtime and RUN, on the one runtime CLAUDE.md
// records as unfenceable for a compute-bound guest, so "removed" would mean "removed from the worker" and nothing else.
//
// What counts as declaring it: wasm.DetectLanguage's answer, which is the module's own cleat.metadata Language field or, when that is
// absent, the shape of its imports. DetectLanguage still identifies an AssemblyScript module on purpose. Forgetting the shape would
// make an AssemblyScript module with no metadata default to "go" and run as one, which is a worse failure than the refusal.
var removedGuestLanguages = map[string]string{
	"assemblyscript": "AssemblyScript support was removed from cleat (cleat#4023): the SDK, `cleat build --target assemblyscript` and the engine's routing for it no longer exist",
}

// deferSegmentLanguages are the guest languages whose SDK decodes
// callSuspendSentinel, and so can be run as a defer segment.
//
// Membership means *verified to unwind on the sentinel*, in the same sense as
// WasmtimeLanguages above -- not "ought to". A guest whose SDK does not decode
// it reads the word through whichever layout the call it made returns, and
// every one of those readings is a plausible ordinary result: responseLen=0,
// errCode=0 from a durable call is an EMPTY SUCCESSFUL RESPONSE, and bit 31 in
// the await-signals layout lands in the timed-out field and reads as a
// TIMEOUT. It would carry on past the stop, do the new work the segment exists
// to prevent, and report the terminated workflow as completed -- the exact
// defect of IMPROVEMENT-PLAN 3.83, silently, with no error anywhere.
//
// That failure mode is why this is a list rather than a comment. The host half
// and the guest half of a sentinel are two green tests and no working feature
// unless something crosses them (3.73); this list is what makes the uncrossed
// languages fail loudly instead.
//
// Add a language here in the same change that lands its decode, with a test
// that exercises it end to end.
//
//   - go: testdata/deferfunc + engine/defer_segment_test.go.
//   - java: examples/saga-java-port's defer_order entry point +
//     engine/java_defer_segment_e2e_test.go, which builds the real TeaVM module
//     and measures that a defer segment records the two cleanup calls and not
//     the body's (3.105).
//   - rust: examples/rust-workflow's defer_order entry point +
//     engine/rust_defer_segment_e2e_test.go (3.107). That fixture DISCARDS the
//     error from its body call, which is the case worth having: six of the
//     eight guarded calls return (String, Option<String>) rather than Result,
//     so what ends the segment is the flag suspend() sets and #[cleat_entry]
//     reads, not the Err itself.
//   - python: python-sdk/examples/defer_order_workflow.py +
//     engine/python_defer_segment_e2e_test.go, which builds a real component
//     and measures the same two calls (3.110).
//
// Python is in the list for the same REASON and by TWO mechanisms, and this
// paragraph used to describe only one of them. It said: Python is a Component
// Model guest, its host calls return `result<string, call-failure>`, so a stop
// is a case of the return type rather than a bit in a packed word -- "there is
// no sentinel to decode and no ordinary reading to fall into".
//
// That is true of 8 of the 53 functions in python-sdk/wit/cleat.wit, and they
// are exactly the ones 3.110 changed: durable-call, -call-retry,
// -call-heartbeat, -child-workflow, -child-workflow-with-options, plugin-call,
// plugin-call-streaming, fetch. Those go through decodeCallOutcome
// (engine/component_cgo.go), which tests the sentinel first and by mask and
// hands the guest a `suspended` case it cannot misread. Re-derive:
//
//	python3 -c "
//	import re,pathlib,collections
//	flat=re.sub(r'\s+',' ',pathlib.Path('python-sdk/wit/cleat.wit').read_text())
//	print(collections.Counter((m.group(4) or 'NONE').strip().split('<')[0]
//	  for m in re.finditer(r'([a-z0-9-]+): func\((.*?)\)\s*(->\s*([^;]+?))?\s*;',flat)))"
//
// The other 45 returned plain scalars or strings, and one of them was a stop site:
// durable-await-signals returned u64, dispatchAwaitSignals passed the word
// through with a raw setResultU64, and DurableAwaitSignals returns
// callSuspendSentinel from stopBeforeNewWork. So the failure mode the rest of
// this comment describes WAS available to Python, on the one layout where bit
// 31 lands inside the timed-out field -- a stop decoded as
// SignalResult(timed_out=True) and the segment ran on. Fixed in 3.202 for the
// u64 and then at the root in cleat#3786: durable-await-signals is now
// result<signal-outcome, call-failure>, so the stop is a case of the return
// type and there is no bit to test.
//
// The general form is worth keeping: "this guest cannot misread a stop" is a
// claim about a call's RETURN SHAPE, not about a language. Ask it per call.
//
// This map now covers every language in WasmtimeLanguages, and that changes
// what the fence below is FOR. It stopped being a list of the languages that
// work and became the thing a sixth language has to earn its way onto: the
// engine still fails a defer segment closed for anything absent, so a new
// backend language starts refused rather than silently running a segment it
// cannot be stopped in. Do not delete it for being full.
var deferSegmentLanguages = map[string]bool{
	"go": true, "java": true, "rust": true, "python": true,
	// javascript (cleat#3826): the Javy plugin's bindings are cleat-sdk's HostCalls, so they decode the sentinel and
	// the stop bit, and a defer segment suspends correctly. What made it NOT work until now was not the decode: the host
	// drains a suspended segment by calling the module's __cleat_run_deferred export, and a JavaScript module exported
	// none, so runGuestDefersAfterSuspend found nothing to call and the segment recorded no defer calls at all. The
	// plugin's cleat_run_drain, republished under that name by cmd cleat-js-link, is that export. Verified end to end by
	// tests/typescript/typescript_defer_segment_test.go, which builds a real module and asserts the segment records only
	// the defers on the same entry point whose control records the body's call.
	"javascript": true,
	// csharp (cleat#4077): a Component Model guest like python, so the stop is a case of the WIT return type
	// (call-failure.suspended) and not a sentinel. Verified end to end by csharp_defer_segment_e2e_test.go, which runs a
	// real C# component as a defer segment and asserts the segment records only its defer -- with a control, on the same
	// entry point, that records the body's call when the defer phase is off. The guest there is a spike, not the SDK;
	// the SDK has to pass that same test.
	"csharp": true,
}

// RunsOnWasmtime reports whether a detected guest language is served by the
// wasmtime backend.
//
// Callers that build an Engine should register backends from WasmtimeLanguages
// rather than consulting this; it exists for the worker, which also has to
// decide whether to construct a wazero Runtime at all. Those two decisions have
// to agree, and reading them from the same list is what makes them agree.
func RunsOnWasmtime(lang string) bool {
	for _, l := range WasmtimeLanguages {
		if l == lang {
			return true
		}
	}
	return false
}

// WithBackends registers one backend for several languages at once.
//
// backendForWasm looks the detected language up in this map and returns nil
// when it is absent, which sends the workflow to the fallback runtime. So the
// set of languages registered here is the whole of the routing decision, and
// registering them one call at a time made it easy to leave one out silently.
func WithBackends(languages []string, backend WasmBackend) EngineOption {
	return func(e *Engine) {
		if e.backends == nil {
			e.backends = make(map[string]WasmBackend)
		}
		for _, lang := range languages {
			e.backends[lang] = backend
		}
	}
}

// WithReplayStepCallback sets a callback invoked after each replayed event.
func WithReplayStepCallback(cb ReplayStepCallback) EngineOption {
	return func(e *Engine) { e.stepCallback = cb }
}

// realNowMs is the wall clock used to decide whether a sleep's deadline has
// already passed.
//
// Deliberately not the package-level nowMs seed: that is a cached value
// refreshed by the worker's dispatch loop (UpdateNowMs), and nothing refreshes
// it in the CLI and embedded paths, where it stays at its zero value. A sleep
// decision read off a clock stuck at the epoch would never complete.
func (e *Engine) realNowMs() int64 {
	if e.nowFn != nil {
		return e.nowFn()
	}
	return time.Now().UnixMilli()
}

// WithWorkflowStartTime supplies the workflow row's created_at, in ms since
// the Unix epoch, as the session's clock anchor when there is no history yet.
//
// A sleep decides by comparing its deadline against real time, and the anchor
// that deadline is measured from is the last recorded event. A workflow whose
// FIRST durable operation is a sleep has no such event, so without this the
// anchor was re-seeded from the wall clock on every segment and the deadline
// moved forward with it -- the workflow woke, re-executed, and re-suspended
// forever. created_at is fixed, so the deadline stops moving.
//
// It also makes Now() deterministic for a fresh workflow's first steps, which
// the wall-clock seed was not: two replays of the same empty history used to
// produce different values.
//
// Zero leaves the previous behaviour, for embedders that have no such
// timestamp to give.
func WithWorkflowStartTime(ms int64) EngineOption {
	return func(e *Engine) { e.workflowStartMs = ms }
}

// seedNowMs picks the session's starting virtual clock.
//
// Preference order: the workflow's created_at, then the first recorded event's
// timestamp, then the process wall clock.
//
// created_at comes FIRST, and the order matters more than it looks. The two
// branches are not two ways of spelling the same instant -- they are read on
// different executions. A fresh run has no history, so it took created_at; a
// resume has history, so it took the first event's timestamp. Those differ by
// however long passed between the row being created and the first event being
// recorded, so Now() called before any event was recorded returned one value on
// the original run and another on the replay. Measured at 109ms apart, and
// fatal inside a SideEffect, which validates the recomputed value against
// history.
//
// created_at is the only one of the three that is the same on both executions:
// it is a column on the workflow row, read back identically every time. The
// first event's timestamp is stable across REPLAYS, which is what the previous
// order was reasoning about, but the first execution is not a replay.
//
// Zero leaves the old behaviour for embedders with no such timestamp, and the
// history branch still beats the wall clock there.
//
// That history branch reads a row's created_at, and an await answered over its
// pending row, or a write-ahead-intent call completed over its intent row, now
// carries the time of the ANSWER there (cleat#4465), where it used to keep the
// time of the start. So an embedder with no start time, whose first step is one
// of those, replays a Now() read BEFORE that step later than the live run read
// it, by about how long the step was pending (measured at +131 to +148 ms with
// two 60 ms waits, against +0 to +2 ms before). The worker passes
// WithWorkflowStartTime and is not affected.
func (e *Engine) seedNowMs(replayHistory []EventRecord) int64 {
	if e.workflowStartMs > 0 {
		return e.workflowStartMs
	}
	// cleat#5050: a carry seed is written by the store when the run is created, with the PREDECESSOR's clock. It is not this run's first event, so the
	// clock is anchored as it would be without it. Only a recognized seed is skipped: an operator's audit row at step 0 anchors the clock exactly as before.
	if len(replayHistory) > 0 && isCarrySeed(replayHistory[0].EventType, replayHistory[0].Request) {
		replayHistory = replayHistory[1:]
	}
	if len(replayHistory) > 0 && replayHistory[0].TimestampMs > 0 {
		return replayHistory[0].TimestampMs
	}
	return nowMs.Load()
}

// WithClock overrides the wall clock DurableSleep compares deadlines against.
//
// Sleep completion is a function of elapsed real time, so a test that wants to
// exercise resume-after-a-long-sleep has to be able to say that the time
// passed. Without this such a test would either sleep for real or assert
// nothing. It does not affect Now(): the guest-visible clock is virtual and
// advances only by the durations the workflow asked for.
func WithClock(fn func() int64) EngineOption { return func(e *Engine) { e.nowFn = fn } }

// WithLogger sets the structured logger (default: slog.Default()).
func WithLogger(l *slog.Logger) EngineOption { return func(e *Engine) { e.logger = l } }

// WithChildBindingPolicy sets the child binding policy from WASM metadata.
// The policy determines how child workflow versions are resolved at runtime:
//   - "frozen"       — use pinned ChildVersions from the metadata
//   - "stable"       — resolve to the version tagged "stable" at child creation time
//   - "latest"       — always resolve to MAX(version)
//   - "" (empty)     — will be inferred by EffectivePolicy: "frozen" if ChildVersions present, else "latest"
func WithChildBindingPolicy(policy string) EngineOption {
	return func(e *Engine) { e.childBindingPolicy = policy }
}

// WithNoPerStepFlush disables per-step flushEvent calls. Events are still
// accumulated in the session history and persisted atomically by
// FinalizeWorkflowSegment. This improves throughput at the cost of losing
// in-flight events on crash.
func WithNoPerStepFlush(v bool) EngineOption { return func(e *Engine) { e.noPerStepFlush = v } }

// WithFlusherRegistry sets the tenant-keyed adaptive batch flusher registry.
// When set, recordEvent uses the tenant-specific flusher to decide between
// direct per-step flushing and batched event persistence.
func WithFlusherRegistry(r *TenantFlusherRegistry) EngineOption {
	return func(e *Engine) { e.flusherRegistry = r }
}

// WithFlushRetryWindow bounds how long a failed event flush is retried before
// recordEvent reports eventFlushFailed. Zero means DefaultFlushRetryWindow.
//
// It governs the DIRECT flush path. The batch path reads the same value from
// its flusher (FlusherConfig.RetryWindow) because one flusher serves every
// workflow of a tenant on this worker and so cannot take it from a per-execution
// engine; the worker sets both from one flag.
func WithFlushRetryWindow(d time.Duration) EngineOption {
	return func(e *Engine) { e.flushRetryWindow = d }
}

// WithCancellationCheckInterval sets the minimum wall-clock interval between
// PollCancellation DB queries. Zero (the default) checks on every durable step.
func WithCancellationCheckInterval(d time.Duration) EngineOption {
	return func(e *Engine) { e.cancellationCheckInterval = d }
}

// WithChildBindingOverride overrides the child binding policy for debugging.
// For example, "latest" forces resolution to the latest version regardless
// of the compiled-in policy. This is a worker-level, cross-tenant setting
// intended for development environments only.
func WithChildBindingOverride(override string) EngineOption {
	return func(e *Engine) { e.childBindingOverride = override }
}

// log returns the engine's logger, falling back to slog.Default().
func (e *Engine) log() *slog.Logger {
	if e.logger != nil {
		return e.logger
	}
	return slog.Default()
}

// DB returns the tenant-scoped database connection.
func (e *Engine) DB() *sql.DB { return e.db }

// TenantID returns the tenant identifier.
func (e *Engine) TenantID() string { return e.tenantID }

// getAdaptiveFlusher returns the tenant-specific AdaptiveFlusher from the
// registry, or nil if no registry is configured or the store's database cannot
// run the batch writer.
//
// THE BATCH WRITER IS POSTGRESQL-ONLY. Its fence check and its INSERT are
// written in PostgreSQL's dialect (set_config, `$1::jsonb`,
// jsonb_populate_recordset, ON CONFLICT), and the flusher was given whatever
// *sql.DB the --db DSN produced. Batch mode is on by default and is entered on
// the step rate alone, so a busy MySQL or SQL Server worker switched into a
// writer that could not succeed: each event was retried for the whole retry
// window (750ms by default) and then dropped, with the workflow carrying on
// (cleat#2348). Returning nil here sends those two dialects down the direct
// per-step flush (flushEvent -> perStepEventFlusher), which is the path they
// have always been correct on.
func (e *Engine) getAdaptiveFlusher() *AdaptiveFlusher {
	if e.flusherRegistry == nil || !batchFlushSupported(e.workflowStore) {
		return nil
	}
	return e.flusherRegistry.For(e.tenantID)
}

// batchFlushSupported reports whether the store's database speaks the dialect
// AdaptiveFlusher's SQL is written in, which is PostgreSQL's.
//
// KEYED ON perStepEventFlusher, which is the engine's own statement that a
// store's database is NOT PostgreSQL: it is implemented by exactly the stores
// whose per-step flush cannot use flush.go's PostgreSQL insert. An interface
// check follows embedding, which a list of concrete types does not -- a
// `type w struct{ *MySQLStore }` is not a *MySQLStore but does have its
// flushEventForStep, and would have been sent to the batch writer (cleat#2350).
//
// A store may opt back in with standsInForPostgres, which exists so the tests
// in this package can build fake stores that stand in for PostgreSQL on the
// batch path. No non-test type may implement it:
// TestNoProductionStoreOptsBackIntoBatchMode reads the sources to keep it so.
//
// NIL IS REFUSED, NOT WAVED THROUGH. A nil WorkflowStore implements no
// concrete type, so the interface check below would otherwise read it the
// same as "definitely not PostgreSQL" and answer true -- the unsafe direction
// for a fail-safe gate. getAdaptiveFlusher never calls this with a nil store
// in production, so this is defence in depth rather than a reachable path;
// it costs one comparison to make the gate's failure mode match its name.
func batchFlushSupported(store WorkflowStore) bool {
	if store == nil {
		return false
	}
	if _, notPostgres := store.(perStepEventFlusher); !notPostgres {
		return true
	}
	standIn, ok := store.(batchWriterStandIn)
	return ok && standIn.standsInForPostgres()
}

// batchWriterStandIn is the test-only opt-in described on batchFlushSupported.
type batchWriterStandIn interface {
	standsInForPostgres() bool
}

// EncryptSensitivePayloads returns whether sensitive payload encryption is enabled.
func (e *Engine) EncryptSensitivePayloads() bool { return e.encryptSensitivePayloads }

// Encryption returns the payload encryption instance.
func (e *Engine) Encryption() *PayloadEncryption { return e.encryption }

// NewEngine creates an Engine backed by the given Runtime and ServiceCaller.
func NewEngine(rt *Runtime, caller ServiceCaller, opts ...EngineOption) *Engine {
	e := &Engine{rt: rt, caller: caller, backends: make(map[string]WasmBackend), defaultBackend: "go"}
	for _, o := range opts {
		o(e)
	}
	if e.logger == nil {
		e.logger = slog.Default()
	}
	return e
}

// Execute runs a fresh workflow execution. If the workflow suspends (sleep,
// await signals), it returns a nil result with non-nil SuspendResult.
// If the WASM binary uses the Component Model format, it decomposes it into
// constituent core modules following the component instance DAG.
func (e *Engine) Execute(ctx context.Context, wasmBytes []byte, entryPoint string, input json.RawMessage) (result string, history []EventRecord, suspended *SuspendResult, deferrals map[string]string, queryState map[string]string, err error) {
	backend, resolveErr := e.resolveBackend(wasmBytes)
	if backend != nil {
		return e.executeWithBackend(ctx, backend, wasmBytes, entryPoint, input, nil)
	}
	// A Component Model binary reaching here has no backend to run it, and
	// there is no longer a second implementation to try.
	//
	// This used to decompose the component and instantiate its core modules on
	// wazero. That path failed at instance 8 of 85 on the only Component Model
	// binary in the repo -- "memory is not exported in module env" -- and was
	// deleted along with the wasmtime one it mirrored. Measured 2026-09-01;
	// see IMPROVEMENT-PLAN 3.65.
	//
	// The message names the fix rather than the failure, because for this
	// engine shape -- cleatctl replay|debug, cleat run_embedded, cleat-bench,
	// cleat/wasmtest -- the fix is real: components execute on the wasmtime
	// backend's native Component Model path, which does run them.
	if isComponentWasm(wasmBytes) {
		return "", nil, nil, nil, nil, fmt.Errorf(
			"host: this is a WASM Component Model binary and this engine has no WASM backend "+
				"registered for it; components run on the wasmtime backend's native component "+
				"path, so register one with WithBackend (entry point %q)", entryPoint)
	}
	if resolveErr != nil {
		return "", nil, nil, nil, nil, resolveErr
	}
	if e.rt == nil {
		return "", nil, nil, nil, nil, fmt.Errorf("host: no runtime available for WASM compilation; register a backend for this language with WithBackend")
	}
	compiled, err := e.rt.CompileModule(ctx, wasmBytes)
	if err != nil {
		return "", nil, nil, nil, nil, fmt.Errorf("host: compile module: %w", err)
	}
	defer compiled.Close(ctx)
	return e.executeCompiled(ctx, compiled, entryPoint, input, nil, wasmBytes)
}

// ExecuteCompiled is like Execute but takes a pre-compiled module.
func (e *Engine) ExecuteCompiled(ctx context.Context, compiled wazero.CompiledModule, entryPoint string, input json.RawMessage) (result string, history []EventRecord, suspended *SuspendResult, deferrals map[string]string, queryState map[string]string, err error) {
	return e.executeCompiled(ctx, compiled, entryPoint, input, nil, nil)
}
