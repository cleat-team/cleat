// Package prometheus provides OpenTelemetry-based metrics instrumentation for the
// cleat workflow engine. Metrics are recorded via OTel instruments and exposed in
// Prometheus exposition format on the /metrics HTTP endpoint.
//
// Usage:
//
//	m, err := prometheus.New(prometheus.Config{
//	    WorkerID:  "abc123",
//	})
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer m.Shutdown(context.Background())
//
//	m.RecordWorkflowStarted(ctx, "order_processing")
//	m.RecordWorkflowCompleted(ctx, "order_processing")
//
//	http.Handle("/metrics", m.ServeHTTP())
package prometheus

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Config holds configuration for the Metrics instance.
type Config struct {
	// WorkerID uniquely identifies this worker instance.
	WorkerID string
	// ServiceName identifies the service for the OTel meter.
	ServiceName string
}

// Metrics provides OpenTelemetry-based metrics instrumentation for the cleat
// workflow engine. All methods are safe for concurrent use -- OTel instruments
// are thread-safe by design.
type Metrics struct {
	config Config

	meter  metric.Meter
	reader *sdkmetric.ManualReader
	mp     *sdkmetric.MeterProvider

	// internalDefs is the set of definition names this process has learned are
	// `internal`, consulted by ServeHTTP to drop their series before rendering
	// (cleat#3001). It is ADDITIVE: a name, once learned internal, is never
	// removed, so a definition loosened back to a wider class stays hidden for
	// the life of the process -- over-hiding a series, which is safe, rather
	// than leaking a name.
	//
	// The WORKER populates it, where it resolves a definition's class; the serve
	// path cannot, because a scrape carries no tenant and a worker serves many.
	internalMu   sync.RWMutex
	internalDefs map[string]struct{}

	// --- Counters (Int64Counter) ---
	workflowsStarted             metric.Int64Counter
	workflowsCompleted           metric.Int64Counter
	workflowsFailed              metric.Int64Counter
	freshSteps                   metric.Int64Counter
	replaySteps                  metric.Int64Counter
	calls                        metric.Int64Counter
	callRetries                  metric.Int64Counter
	serviceCalls                 metric.Int64Counter // declared-service attempts by service and outcome (cleat#4515 S5)
	replayFailures               metric.Int64Counter
	residentParks                metric.Int64Counter
	residentRefusals             metric.Int64Counter
	stateVersionWaiterRefusals   metric.Int64Counter
	residentEvictions            metric.Int64Counter
	residentRechecks             metric.Int64Counter
	residentHoldDuration         metric.Float64Histogram
	residentRefusedHistoryEvents metric.Int64Counter
	residentEvictedHistoryEvents metric.Int64Counter
	replayShortHistories         metric.Int64Counter
	replayChecksumFailures       metric.Int64Counter
	ambiguousCalls               metric.Int64Counter
	compactionEventsDeleted      metric.Int64Counter
	encryptionErrors             metric.Int64Counter
	decryptionErrors             metric.Int64Counter
	continueAsNew                metric.Int64Counter
	eventWriteFailures           metric.Int64Counter
	eventWriteSuspends           metric.Int64Counter
	wasmFuelExhausted            metric.Int64Counter
	componentPrecompileFallbacks metric.Int64Counter
	workflowsDeadLettered        metric.Int64Counter
	workflowsClaimed             metric.Int64Counter
	executionsFencedOut          metric.Int64Counter
	workflowReleases             metric.Int64Counter
	wasmCacheHits                metric.Int64Counter
	wasmCacheMisses              metric.Int64Counter
	eventsDeleted                metric.Int64Counter
	compactionStateCleared       metric.Int64Counter
	workflowsPurged              metric.Int64Counter
	backgroundLoops              metric.Int64Counter
	backgroundLoopRestarts       metric.Int64Counter
	pluginEventsLost             metric.Int64Counter
	pluginOperations             metric.Int64Counter
	secretKeyReloads             metric.Int64Counter

	// Database reachability (cleat#2007), fed by the worker's deadline-bounded probes.
	dbReachable            metric.Int64Gauge
	dbLastSuccess          metric.Float64Gauge
	dbConsecutiveFailures  metric.Int64Gauge
	dbProbeDuration        metric.Float64Histogram
	reaperInstancesClaimed metric.Int64Counter
	suspectedDBStalls      metric.Int64Counter
	httpRequests           metric.Int64Counter

	// --- UpDownCounters (Int64UpDownCounter) ---
	stateVersionWaitersInFlight    metric.Int64UpDownCounter
	workflowsActive                metric.Int64UpDownCounter
	residentRuns                   metric.Int64UpDownCounter
	residentMemoryBudget           metric.Int64UpDownCounter
	residentMemoryCharged          metric.Int64UpDownCounter
	workerCount                    metric.Int64UpDownCounter
	eventHistorySize               metric.Int64UpDownCounter
	wasmCacheEntries               metric.Int64UpDownCounter
	wasmCompiledModuleCacheEntries metric.Int64UpDownCounter
	wasmCompiledModuleCacheBytes   metric.Int64UpDownCounter
	wasmCacheBytes                 metric.Int64UpDownCounter
	workflowsStuck                 metric.Int64UpDownCounter
	eventHistoryRowCount           metric.Int64UpDownCounter
	concurrencyKeysTotal           metric.Int64UpDownCounter
	concurrencyKeysExpiringSoon    metric.Int64UpDownCounter
	pluginConnectionsInUse         metric.Int64UpDownCounter
	pluginConnectionsMax           metric.Int64UpDownCounter
	memoryRSS                      metric.Int64UpDownCounter
	memoryAvailable                metric.Int64UpDownCounter
	memoryTotal                    metric.Int64UpDownCounter
	concurrencyLimit               metric.Int64UpDownCounter
	desiredConcurrency             metric.Int64UpDownCounter
	workflowMemoryEstimate         metric.Int64UpDownCounter

	// --- Int64Gauges ---
	queueDepth                   metric.Int64Gauge
	concurrencySlotsInUse        metric.Int64Gauge
	retentionLastRunTimestamp    metric.Int64Gauge
	backgroundLoopItemsProcessed metric.Int64Gauge
	freshStepCountGauge          metric.Int64Gauge
	replayStepCountGauge         metric.Int64Gauge

	// --- Float64Gauges ---
	replayThroughput       metric.Float64Gauge
	freshThroughput        metric.Float64Gauge
	memoryPressure         metric.Float64Gauge
	scalingPressure        metric.Float64Gauge
	backgroundLoopDuration metric.Float64Gauge
	backgroundLoopLastRun  metric.Float64Gauge

	// --- Histograms (Float64Histogram) ---
	guestLinearMemory   metric.Float64Histogram
	claimLatency        metric.Float64Histogram
	wasmLoadLatency     metric.Float64Histogram
	dbQueryLatency      metric.Float64Histogram
	workflowDuration    metric.Float64Histogram
	pluginCallDuration  metric.Float64Histogram
	serviceCallDuration metric.Float64Histogram // declared-service attempt duration by service and outcome (cleat#4515 S5)
	replayDuration      metric.Float64Histogram
	freshDuration       metric.Float64Histogram
	pollWaitDuration    metric.Float64Histogram
	wasmCompileDuration metric.Float64Histogram
	dispatchLatency     metric.Float64Histogram
	httpRequestDuration metric.Float64Histogram

	// Default attributes applied to every recording.
	defaultAttrs []attribute.KeyValue

	// Delta tracking for UpDownCounters used as absolute-value gauges.
	mu                                 sync.Mutex
	lastWorkerCount                    int64
	lastEventHistorySize               map[string]int64 // keyed by workflowName
	lastRSS                            int64
	lastAvailable                      int64
	lastTotal                          int64
	lastConcurrencyLimit               int64
	lastDesiredConcurrency             int64
	lastWorkflowMemoryEstimate         map[workflowMemoryKey]float64 // keyed by (tenant, defName)
	lastWasmCacheEntries               int64
	lastWasmCompiledModuleCacheEntries int64
	lastWasmCompiledModuleCacheBytes   int64
	lastWasmCacheBytes                 int64
	lastWorkflowsStuck                 int64
	lastEventHistoryRowCount           int64
	lastConcurrencyKeysTotal           int64
	lastConcurrencyKeysExpiringSoon    int64
	lastPluginConnectionsInUse         int64
	lastPluginConnectionsMax           int64

	once sync.Once
}

// New creates a new Metrics instance with the given configuration. It
// initialises all OTel instruments and starts a manual reader that will be
// polled on each /metrics request.
func New(cfg Config) (*Metrics, error) {
	if cfg.ServiceName == "" {
		cfg.ServiceName = "cleat-workflow-engine"
	}

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	meter := mp.Meter(
		"github.com/cleat-team/cleat/monitoring/prometheus",
		metric.WithInstrumentationVersion("1.0.0"),
	)

	m := &Metrics{
		config: cfg,
		meter:  meter,
		reader: reader,
		mp:     mp,
		defaultAttrs: []attribute.KeyValue{
			attribute.String("worker_id", cfg.WorkerID),
		},
		lastEventHistorySize:       make(map[string]int64),
		lastWorkflowMemoryEstimate: make(map[workflowMemoryKey]float64),
	}

	var err error

	// --- Initialise counters ---

	m.workflowsStarted, err = meter.Int64Counter(
		"cleat_workflows_started_total",
		metric.WithDescription("Total number of workflows started"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflows_started_total: %w", err)
	}

	m.workflowsCompleted, err = meter.Int64Counter(
		"cleat_workflows_completed_total",
		metric.WithDescription("Total number of workflows completed successfully"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflows_completed_total: %w", err)
	}

	m.workflowsFailed, err = meter.Int64Counter(
		"cleat_workflows_failed_total",
		metric.WithDescription("Total number of workflows that failed"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflows_failed_total: %w", err)
	}

	m.freshSteps, err = meter.Int64Counter(
		"cleat_fresh_steps_total",
		metric.WithDescription("Fresh steps executed (first-run or past recorded history)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_fresh_steps_total: %w", err)
	}

	m.replaySteps, err = meter.Int64Counter(
		"cleat_replay_steps_total",
		metric.WithDescription("Replay steps served from cached history"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_replay_steps_total: %w", err)
	}

	m.calls, err = meter.Int64Counter(
		"cleat_calls_total",
		metric.WithDescription("DurableCall invocations (fresh, not replay)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_calls_total: %w", err)
	}

	m.callRetries, err = meter.Int64Counter(
		"cleat_call_retries_total",
		metric.WithDescription("DurableCallWithRetry retry attempts (incremented once per retry, not once per attempt -- a call that succeeds on its first try contributes 0)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_call_retries_total: %w", err)
	}

	m.serviceCalls, err = meter.Int64Counter(
		"cleat_service_calls_total",
		metric.WithDescription("Declared-service call attempts by service and outcome (ok, client_error, server_error, timeout, refused, not_granted, redirect, oversize); one per HTTP attempt, so a call retried once counts twice. No operation label: the workflow chooses the operation"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_service_calls_total: %w", err)
	}

	m.serviceCallDuration, err = meter.Float64Histogram(
		"cleat_service_call_duration_seconds",
		metric.WithDescription("Declared-service call attempt duration by service and outcome"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_service_call_duration_seconds: %w", err)
	}

	m.replayFailures, err = meter.Int64Counter(
		"cleat_replay_failures_total",
		metric.WithDescription("Number of replay divergence errors"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_replay_failures_total: %w", err)
	}

	m.residentParks, err = meter.Int64Counter(
		"cleat_resident_parks_total",
		metric.WithDescription("Waits that were held on the worker instead of suspended, by what they waited for and how the hold ended (deadline: the timer fired; cancelled: the run's context ended; evicted: the worker sent the run back)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_resident_parks_total: %w", err)
	}

	m.residentRefusals, err = meter.Int64Counter(
		"cleat_resident_refusals_total",
		metric.WithDescription("Waits that were NOT held and suspended as they always have, by what they waited for and why (kind, language, window, count, memory, pressure, draining)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_resident_refusals_total: %w", err)
	}

	m.stateVersionWaiterRefusals, err = meter.Int64Counter(
		"cleat_state_version_waiter_refusals_total",
		metric.WithDescription("Total min_state_version waits refused with HTTP 429 state_version_waiters_exceeded on this worker"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_state_version_waiter_refusals_total: %w", err)
	}
	m.stateVersionWaiterRefusals.Add(context.Background(), 0, metric.WithAttributes(m.defaultAttrs...))

	m.residentEvictions, err = meter.Int64Counter(
		"cleat_resident_evictions_total",
		metric.WithDescription("Held runs the worker sent back before their wait was due, by reason (shutdown, pressure)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_resident_evictions_total: %w", err)
	}

	m.residentRechecks, err = meter.Int64Counter(
		"cleat_resident_rechecks_total",
		metric.WithDescription("Store reads a held store-driven wait (a signal or a promise) made to see whether what it waits for has arrived, by kind and the result (found: a delivery was there and the run resumes; none: nothing yet; error: the store could not be read, so the hold ended and the run suspended). This is the cost of holding such a wait: one read per held run per --poll interval for a promise, and one per awaited name for a signal, bounded by --resident-max-runs"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_resident_rechecks_total: %w", err)
	}

	m.residentHoldDuration, err = meter.Float64Histogram(
		"cleat_resident_hold_duration_seconds",
		metric.WithDescription("How long a HELD wait was held, by what it waited for and how the hold ended (the same kind and outcome labels as cleat_resident_parks_total), observed from admission to the end of the hold and BEFORE the worker's wake gate. A hold that ended evicted, cancelled or recheck_failed is a TRUNCATED duration, not the wait's length. A wait that was refused is not observed. It appears on the first hold: a histogram cannot be started at zero without adding an observation. The top finite bucket is 3600 s, so a quantile that falls in +Inf (a --resident-window-cap above an hour) reads 3600 (cleat#5049)"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.1, 0.5, 1, 2.5, 5, 10, 20, 30, 60, 120, 300, 600, 900, 1200, 1800, 3600,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_resident_hold_duration_seconds: %w", err)
	}

	m.residentRefusedHistoryEvents, err = meter.Int64Counter(
		"cleat_resident_refused_history_events_total",
		metric.WithDescription("Events in the history of a run whose wait was refused, as it stood when the run was claimed, summed per refusal and by the same kind and reason as cleat_resident_refusals_total. It is the least the replay that follows a refusal re-reads: events the run appended in the refused segment are not counted. An ESTIMATE input, not a measured replay (cleat#5049)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_resident_refused_history_events_total: %w", err)
	}

	m.residentEvictedHistoryEvents, err = meter.Int64Counter(
		"cleat_resident_evicted_history_events_total",
		metric.WithDescription("Events in the history of a held run the worker sent back, as it stood when the run was claimed, summed per eviction and by the same reason as cleat_resident_evictions_total. The least the replay that follows an eviction re-reads (cleat#5049)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_resident_evicted_history_events_total: %w", err)
	}

	m.replayShortHistories, err = meter.Int64Counter(
		"cleat_replay_short_histories_total",
		metric.WithDescription("Replays whose loaded history was shorter than the instance's recorded event_count"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_replay_short_histories_total: %w", err)
	}

	m.replayChecksumFailures, err = meter.Int64Counter(
		"cleat_replay_checksum_failures_total",
		metric.WithDescription("Number of event history checksum verification failures on replay"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_replay_checksum_failures_total: %w", err)
	}

	m.ambiguousCalls, err = meter.Int64Counter(
		"cleat_ambiguous_calls_total",
		metric.WithDescription("Total number of ambiguous call outcomes detected during replay"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_ambiguous_calls_total: %w", err)
	}

	m.compactionEventsDeleted, err = meter.Int64Counter(
		"cleat_compaction_events_deleted_total",
		metric.WithDescription("Number of events deleted by history compaction"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_compaction_events_deleted_total: %w", err)
	}

	m.encryptionErrors, err = meter.Int64Counter(
		"cleat_encryption_errors_total",
		metric.WithDescription("Total number of encryption failures during event flush"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_encryption_errors_total: %w", err)
	}

	m.decryptionErrors, err = meter.Int64Counter(
		"cleat_decryption_errors_total",
		metric.WithDescription("Total number of decryption failures on the read path"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_decryption_errors_total: %w", err)
	}

	m.continueAsNew, err = meter.Int64Counter(
		"cleat_continue_as_new_total",
		metric.WithDescription("Total ContinueAsNew triggers by reason"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_continue_as_new_total: %w", err)
	}

	m.eventWriteFailures, err = meter.Int64Counter(
		"cleat_event_write_failures_total",
		metric.WithDescription("Recorded events whose durable write failed and stopped the run, by reason (quota or error); a run that keeps failing counts once per segment"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_event_write_failures_total: %w", err)
	}

	m.eventWriteSuspends, err = meter.Int64Counter(
		"cleat_event_write_suspends_total",
		metric.WithDescription("Segments that ended in a failed event write, by what the consecutive-failure bound did (cleat#4167): retrying, exhausted, or uncounted"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_event_write_suspends_total: %w", err)
	}

	m.wasmFuelExhausted, err = meter.Int64Counter(
		"cleat_wasm_fuel_exhausted_total",
		metric.WithDescription("Total number of WASM fuel exhaustion events"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_wasm_fuel_exhausted_total: %w", err)
	}

	m.componentPrecompileFallbacks, err = meter.Int64Counter(
		"cleat_component_precompile_fallbacks_total",
		metric.WithDescription("Components or core modules a failed precompile child sent back to this worker to compile in-process, by the stage that failed (timeout, child_exit, record, artifact, deserialize, workdir, other). A rate here means --component-precompile is not protecting the worker's memory"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_component_precompile_fallbacks_total: %w", err)
	}

	m.workflowsDeadLettered, err = meter.Int64Counter(
		"cleat_workflows_dead_lettered_total",
		metric.WithDescription("Workflows moved to dead letter queue"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflows_dead_lettered_total: %w", err)
	}

	m.workflowsClaimed, err = meter.Int64Counter(
		"cleat_workflows_claimed_total",
		metric.WithDescription("Workflows claimed from the queue"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflows_claimed_total: %w", err)
	}

	m.executionsFencedOut, err = meter.Int64Counter(
		"cleat_executions_fenced_out_total",
		metric.WithDescription("Executions stopped because their own fenced heartbeat reported the run's generation superseded -- cleat#2008"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_executions_fenced_out_total: %w", err)
	}

	m.workflowReleases, err = meter.Int64Counter(
		"cleat_workflow_releases_total",
		metric.WithDescription("Workflows a worker handed back unserved because of a condition local to it, by check (cleat#2311)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflow_releases_total: %w", err)
	}

	m.wasmCacheHits, err = meter.Int64Counter(
		"cleat_wasm_cache_hits_total",
		metric.WithDescription("WASM cache hits"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_wasm_cache_hits_total: %w", err)
	}

	m.wasmCacheMisses, err = meter.Int64Counter(
		"cleat_wasm_cache_misses_total",
		metric.WithDescription("WASM cache misses"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_wasm_cache_misses_total: %w", err)
	}

	m.eventsDeleted, err = meter.Int64Counter(
		"cleat_events_deleted_total",
		metric.WithDescription("Number of expired event history rows deleted by the retention policy"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_events_deleted_total: %w", err)
	}

	// Separate from cleat_events_deleted_total because it counts a different
	// thing: workflow_instances rows whose compaction bookkeeping was cleared,
	// not event_history rows deleted. The retention sweep does both, and its
	// event half can never match (cleat#1016) -- so before this counter existed
	// the sweep reported zero on runs where it had cleared thousands of rows.
	// Summing them would have fixed the zero by making the other number mean
	// two things. cleat#1024.
	m.compactionStateCleared, err = meter.Int64Counter(
		"cleat_compaction_state_cleared_total",
		metric.WithDescription("Number of workflow rows whose compaction state the retention policy cleared"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_compaction_state_cleared_total: %w", err)
	}

	m.workflowsPurged, err = meter.Int64Counter(
		"cleat_workflows_purged_total",
		metric.WithDescription("Number of completed workflow_instances rows (done/failed/terminated) permanently deleted by the completed-workflow retention policy"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflows_purged_total: %w", err)
	}

	m.backgroundLoops, err = meter.Int64Counter(
		"cleat_background_loops_total",
		metric.WithDescription("Total number of background loop iterations by loop and status"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_background_loops_total: %w", err)
	}

	m.backgroundLoopRestarts, err = meter.Int64Counter(
		"cleat_background_loop_restarts_total",
		metric.WithDescription("Total number of background loop restarts"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_background_loop_restarts_total: %w", err)
	}

	m.pluginEventsLost, err = meter.Int64Counter(
		"cleat_plugin_events_lost_total",
		metric.WithDescription("Events a plugin gave up on and will never record, by plugin and reason (audit-log: buffer_full, insert_failed, shutdown, shutdown_inflight). Any increase is a loss an operator should know about"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_plugin_events_lost_total: %w", err)
	}

	m.pluginOperations, err = meter.Int64Counter(
		"cleat_plugin_operations_total",
		metric.WithDescription("Operations a plugin reports having performed, by plugin, tenant and operation (event-triggers: event_retry_dispatched, event_dead_lettered, awaiter_reconciled). cleat#3874: counters a plugin used to keep in memory with no reader"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_plugin_operations_total: %w", err)
	}

	m.secretKeyReloads, err = meter.Int64Counter(
		"cleat_secret_key_reloads_total",
		metric.WithDescription("Total number of SIGHUP-triggered secret/payload key ring reloads, by status (success, failure). cleat#2298: a sustained rate of failure means an operator is rewriting the mounted key file(s) with something this worker refuses -- a bad file, or a key version reused with different bytes"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_secret_key_reloads_total: %w", err)
	}

	m.dbReachable, err = meter.Int64Gauge(
		"cleat_db_reachable",
		metric.WithDescription("1 if this worker's latest deadline-bounded database call succeeded within its deadline, 0 if it failed or ran past it. All workers at 0 is a database incident; one worker at 0 is that worker's connectivity"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_db_reachable: %w", err)
	}
	m.dbLastSuccess, err = meter.Float64Gauge(
		"cleat_db_last_success_timestamp_seconds",
		metric.WithDescription("Unix time of this worker's last database call that succeeded within its deadline"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_db_last_success_timestamp_seconds: %w", err)
	}
	m.dbConsecutiveFailures, err = meter.Int64Gauge(
		"cleat_db_consecutive_failures",
		metric.WithDescription("Database calls in a row that failed or ran past their deadline; 0 once one succeeds"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_db_consecutive_failures: %w", err)
	}
	m.dbProbeDuration, err = meter.Float64Histogram(
		"cleat_db_probe_duration_seconds",
		metric.WithDescription("How long the worker's deadline-bounded database calls took (heartbeat, idle ping, reaper). A slow database shows here before it is unreachable"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.001, 0.005, 0.010, 0.025, 0.050, 0.100, 0.250, 0.500, 1.000, 2.500, 5.000, 10.000),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_db_probe_duration_seconds: %w", err)
	}

	m.reaperInstancesClaimed, err = meter.Int64Counter(
		"cleat_reaper_instances_claimed_total",
		metric.WithDescription("Workflow instances reclaimed by the stale-instance reaper"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_reaper_instances_claimed_total: %w", err)
	}

	m.suspectedDBStalls, err = meter.Int64Counter(
		"cleat_suspected_db_stall_total",
		metric.WithDescription("Reaper ticks where the stale running set looked like a database stall rather than dead workers, and reclaiming was deferred"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_suspected_db_stall_total: %w", err)
	}

	m.httpRequests, err = meter.Int64Counter(
		"cleat_apps_http_requests_total",
		metric.WithDescription("Total number of HTTP requests served by backendkit apps"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_apps_http_requests_total: %w", err)
	}

	// --- Initialise UpDownCounters ---

	m.stateVersionWaitersInFlight, err = meter.Int64UpDownCounter(
		"cleat_state_version_waiters_in_flight",
		metric.WithDescription("Current min_state_version waits holding a slot on this worker"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_state_version_waiters_in_flight: %w", err)
	}
	m.AddStateVersionWaitersInFlight(context.Background(), 0)

	m.residentRuns, err = meter.Int64UpDownCounter(
		"cleat_resident_runs",
		metric.WithDescription("Runs held on this worker right now instead of suspended"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_resident_runs: %w", err)
	}

	m.residentMemoryBudget, err = meter.Int64UpDownCounter(
		"cleat_resident_memory_budget_bytes",
		metric.WithDescription("The memory the runs held on this worker may add up to, in bytes (cleat#4377); set once at start-up"),
		metric.WithUnit("By"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_resident_memory_budget_bytes: %w", err)
	}

	m.residentMemoryCharged, err = meter.Int64UpDownCounter(
		"cleat_resident_memory_charged_bytes",
		metric.WithDescription("What the runs held on this worker are charged against that budget right now, in bytes: a Go core module's measured linear memory plus a 1 MiB allowance, and for a component, or a run with no measured size, an estimate by language"),
		metric.WithUnit("By"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_resident_memory_charged_bytes: %w", err)
	}

	m.workflowsActive, err = meter.Int64UpDownCounter(
		"cleat_workflows_active",
		metric.WithDescription("Number of currently active (in-flight) workflows"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflows_active: %w", err)
	}

	m.workerCount, err = meter.Int64UpDownCounter(
		"cleat_worker_count",
		metric.WithDescription("Number of worker instances (set to 1 per worker process)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_worker_count: %w", err)
	}

	m.eventHistorySize, err = meter.Int64UpDownCounter(
		"cleat_event_history_size_bytes",
		metric.WithDescription("Estimated total event history size in bytes"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_event_history_size_bytes: %w", err)
	}

	m.wasmCacheEntries, err = meter.Int64UpDownCounter(
		"cleat_wasm_cache_entries",
		metric.WithDescription("Number of entries in the WASM BYTE cache (the --wasm-cache-max-entries LRU). NOT the compiled-module cache -- see cleat_wasm_compiled_module_cache_entries."),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_wasm_cache_entries: %w", err)
	}

	m.wasmCacheBytes, err = meter.Int64UpDownCounter(
		"cleat_wasm_cache_bytes",
		metric.WithDescription("Total bytes held by the WASM BYTE cache (the --wasm-cache-max-mb LRU). Compiled modules are not counted here and have no byte accounting."),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_wasm_cache_bytes: %w", err)
	}

	// cleat#1563. The two gauges above measure the BYTE cache and were
	// described as "the WASM module cache", which is the name of this one --
	// so an operator watching them was not watching the cache that, until
	// #1563, grew without any bound at all.
	//
	// The gauge NAMES above are unchanged on purpose: renaming a published
	// metric breaks every dashboard and alert built on it, and the confusion is
	// in the description rather than the name. Both descriptions now say which
	// cache they measure.
	m.wasmCompiledModuleCacheEntries, err = meter.Int64UpDownCounter(
		"cleat_wasm_compiled_module_cache_entries",
		metric.WithDescription("Number of compiled wasmtime Modules retained (the --wasm-module-cache-max-entries LRU). Bounded by entry count AND by estimated bytes -- see cleat_wasm_compiled_module_cache_bytes, which is the one to size a deployment against."),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_wasm_compiled_module_cache_entries: %w", err)
	}

	m.wasmCompiledModuleCacheBytes, err = meter.Int64UpDownCounter(
		"cleat_wasm_compiled_module_cache_bytes",
		metric.WithDescription("ESTIMATED resident size of the compiled-module cache (the --wasm-module-cache-max-mb LRU). Estimated from each entry's wasm length, not measured from native code: a compiled module exposes no cheap size. The entries gauge beside this one cannot say whether a hundred modules is 8.6 MB or 4.6 GB; measured on cleat's own artifacts, both are true depending on the guest language."),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_wasm_compiled_module_cache_bytes: %w", err)
	}

	m.workflowsStuck, err = meter.Int64UpDownCounter(
		"cleat_workflows_stuck",
		metric.WithDescription("Number of workflow instances stalled beyond the configured stall threshold"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflows_stuck: %w", err)
	}

	m.eventHistoryRowCount, err = meter.Int64UpDownCounter(
		"cleat_event_history_row_count",
		metric.WithDescription("Total row count of event_history table"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_event_history_row_count: %w", err)
	}

	m.concurrencyKeysTotal, err = meter.Int64UpDownCounter(
		"cleat_concurrency_keys_total",
		metric.WithDescription("Total number of concurrency keys currently tracked"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_concurrency_keys_total: %w", err)
	}

	m.concurrencyKeysExpiringSoon, err = meter.Int64UpDownCounter(
		"cleat_concurrency_keys_expiring_soon",
		metric.WithDescription("Number of concurrency keys approaching expiry"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_concurrency_keys_expiring_soon: %w", err)
	}

	m.pluginConnectionsInUse, err = meter.Int64UpDownCounter(
		"cleat_plugin_connections_in_use",
		metric.WithDescription("Number of plugin connections currently in use"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_plugin_connections_in_use: %w", err)
	}

	m.pluginConnectionsMax, err = meter.Int64UpDownCounter(
		"cleat_plugin_connections_max",
		metric.WithDescription("Maximum number of plugin connections"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_plugin_connections_max: %w", err)
	}

	m.memoryRSS, err = meter.Int64UpDownCounter(
		"cleat_memory_rss_bytes",
		metric.WithDescription("Worker process RSS in bytes"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_memory_rss_bytes: %w", err)
	}

	m.memoryAvailable, err = meter.Int64UpDownCounter(
		"cleat_memory_available_bytes",
		metric.WithDescription("Available memory in bytes"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_memory_available_bytes: %w", err)
	}

	m.memoryTotal, err = meter.Int64UpDownCounter(
		"cleat_memory_total_bytes",
		metric.WithDescription("Total allocatable memory in bytes"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_memory_total_bytes: %w", err)
	}

	m.concurrencyLimit, err = meter.Int64UpDownCounter(
		"cleat_concurrency_limit",
		metric.WithDescription("Current effective concurrency cap"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_concurrency_limit: %w", err)
	}

	m.desiredConcurrency, err = meter.Int64UpDownCounter(
		"cleat_desired_concurrency",
		metric.WithDescription("Configured --concurrency value"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_desired_concurrency: %w", err)
	}

	m.workflowMemoryEstimate, err = meter.Int64UpDownCounter(
		"cleat_workflow_memory_estimate_bytes",
		metric.WithDescription("Estimated memory per workflow execution by def_name"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflow_memory_estimate_bytes: %w", err)
	}

	// --- Initialise Int64Gauges ---

	m.queueDepth, err = meter.Int64Gauge(
		"cleat_queue_depth",
		metric.WithDescription("Ready workflows in task queues that are due to be claimed (runs parked on a timer or a wait are not counted)"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_queue_depth: %w", err)
	}

	m.concurrencySlotsInUse, err = meter.Int64Gauge(
		"cleat_concurrency_slots_in_use",
		metric.WithDescription("Runs occupying a concurrency slot on this worker: in flight minus held. A woken run waiting for its slot counts; a held run and a claim still being made do not. Read against cleat_concurrency_limit, which it can exceed when the limit drops under memory pressure. Refreshed each dispatch tick: within --poll at capacity, up to --idle-pass-period (or --idle-pass-period-per-tenant x tenants when larger) when idle"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_concurrency_slots_in_use: %w", err)
	}
	// 0 from startup: the exporter writes an instrument only after its first measurement (see StartResidentSeriesAtZero), so without this a worker whose
	// dispatch loop has not ticked has no series, and "no slots in use" cannot be told from "not exported" (cleat#4665).
	m.SetConcurrencySlotsInUse(context.Background(), 0)

	m.retentionLastRunTimestamp, err = meter.Int64Gauge(
		"cleat_retention_last_run_timestamp",
		metric.WithDescription("Unix timestamp of the last retention policy run"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_retention_last_run_timestamp: %w", err)
	}

	m.backgroundLoopItemsProcessed, err = meter.Int64Gauge(
		"cleat_background_loop_items_processed",
		metric.WithDescription("Number of items processed in the last background loop iteration"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_background_loop_items_processed: %w", err)
	}

	m.freshStepCountGauge, err = meter.Int64Gauge(
		"cleat_fresh_step_count",
		metric.WithDescription("Cumulative count of fresh steps executed"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_fresh_step_count: %w", err)
	}

	m.replayStepCountGauge, err = meter.Int64Gauge(
		"cleat_replay_step_count",
		metric.WithDescription("Cumulative count of replay steps served from cached history"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_replay_step_count: %w", err)
	}

	// --- Initialise Float64Gauges ---

	m.replayThroughput, err = meter.Float64Gauge(
		"cleat_replay_throughput_steps_per_second",
		metric.WithDescription("Current replay step throughput rate"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_replay_throughput_steps_per_second: %w", err)
	}

	m.freshThroughput, err = meter.Float64Gauge(
		"cleat_fresh_throughput_steps_per_second",
		metric.WithDescription("Current fresh step throughput rate"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_fresh_throughput_steps_per_second: %w", err)
	}

	m.memoryPressure, err = meter.Float64Gauge(
		"cleat_memory_pressure",
		metric.WithDescription("Memory pressure 0.0-1.0"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_memory_pressure: %w", err)
	}

	m.scalingPressure, err = meter.Float64Gauge(
		"cleat_scaling_pressure",
		metric.WithDescription("Composite scaling pressure 0.0-1.0"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_scaling_pressure: %w", err)
	}

	m.backgroundLoopDuration, err = meter.Float64Gauge(
		"cleat_background_loop_duration_seconds",
		metric.WithDescription("Duration of the last background loop iteration"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_background_loop_duration_seconds: %w", err)
	}

	m.backgroundLoopLastRun, err = meter.Float64Gauge(
		"cleat_background_loop_last_run_seconds",
		metric.WithDescription("Unix timestamp of the last background loop run"),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_background_loop_last_run_seconds: %w", err)
	}

	// --- Initialise histograms ---

	// The core backend measures only the export named "memory". Other memories
	// in multi-memory modules are omitted. No readable export means no sample.
	const mib = 1 << 20
	m.guestLinearMemory, err = meter.Float64Histogram(
		"cleat_workflow_guest_linear_memory_bytes",
		metric.WithDescription("Guest linear memory in bytes at the end of a workflow execution"),
		metric.WithExplicitBucketBoundaries(64<<10, mib, 2*mib, 4*mib, 8*mib, 16*mib, 32*mib, 52*mib, 64*mib, 128*mib, 256*mib, 512*mib),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflow_guest_linear_memory_bytes: %w", err)
	}

	m.claimLatency, err = meter.Float64Histogram(
		"cleat_claim_latency_seconds",
		metric.WithDescription("Time to claim a workflow from the queue"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.001, 0.005, 0.010, 0.025, 0.050, 0.100, 0.250, 0.500, 1.000, 2.500, 5.000,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_claim_latency_seconds: %w", err)
	}

	m.wasmLoadLatency, err = meter.Float64Histogram(
		"cleat_wasm_load_latency_seconds",
		metric.WithDescription("Time to load a WASM module from storage"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.001, 0.005, 0.010, 0.025, 0.050, 0.100, 0.250, 0.500, 1.000, 2.500, 5.000, 10.000,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_wasm_load_latency_seconds: %w", err)
	}

	m.dbQueryLatency, err = meter.Float64Histogram(
		"cleat_db_query_latency_seconds",
		metric.WithDescription("Database query latency"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.001, 0.005, 0.010, 0.025, 0.050, 0.100, 0.250, 0.500, 1.000, 2.500, 5.000, 10.000,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_db_query_latency_seconds: %w", err)
	}

	m.workflowDuration, err = meter.Float64Histogram(
		"cleat_workflow_duration_seconds",
		metric.WithDescription("Total workflow execution duration (wall clock)"),
		metric.WithUnit("s"),
		// THE TOP BUCKET WAS 300s, AND THIS IS A DURABLE-EXECUTION ENGINE.
		//
		// Every workflow longer than five minutes landed in +Inf, so a p95 or
		// p99 over DurableSleep, a multi-day signal wait or a human-approval
		// step could not be computed at all -- the quantile saturates at the
		// top finite bucket and reports 300 forever. That is worse than
		// reporting nothing, because it looks like a number and a dashboard
		// will draw it. cleat#1309.
		//
		// The old set was a REQUEST-LATENCY distribution wearing this metric's
		// name: eight buckets below one second and none above five minutes.
		// The workloads this engine exists for live at the other end.
		//
		// 0.010 and 0.050 are dropped to pay for the additions, which keeps the
		// series count near where it was (13 -> 16 per label combination). A
		// workflow that completes in under 50ms is not a durable-execution
		// concern and is below the engine's own claim-and-persist overhead
		// anyway; a workflow that takes a week is exactly what this is for.
		metric.WithExplicitBucketBoundaries(
			0.100, 0.250, 0.500, 1.000, 2.500, 5.000, 10.000, 30.000, 60.000,
			120.000, 300.000, 900.000, 3600.000, 21600.000, 86400.000, 604800.000,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_workflow_duration_seconds: %w", err)
	}

	m.pluginCallDuration, err = meter.Float64Histogram(
		"cleat_plugin_call_duration_seconds",
		metric.WithDescription("Plugin call duration by plugin and function"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_plugin_call_duration_seconds: %w", err)
	}

	m.replayDuration, err = meter.Float64Histogram(
		"cleat_replay_duration_seconds",
		metric.WithDescription("Duration of workflow replay execution"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.1, 0.5, 1, 5, 10, 30, 60, 300, 600, 1800, 3600,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_replay_duration_seconds: %w", err)
	}

	m.freshDuration, err = meter.Float64Histogram(
		"cleat_fresh_duration_seconds",
		metric.WithDescription("Duration of first-run workflow execution"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.1, 0.5, 1, 5, 10, 30, 60, 300, 600, 1800, 3600,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_fresh_duration_seconds: %w", err)
	}

	m.pollWaitDuration, err = meter.Float64Histogram(
		"cleat_poll_wait_seconds",
		metric.WithDescription("Time spent waiting for work in poll queries"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_poll_wait_seconds: %w", err)
	}

	m.wasmCompileDuration, err = meter.Float64Histogram(
		"cleat_wasm_compile_duration_seconds",
		metric.WithDescription("WASM compile duration by def_name"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.01, 0.05, 0.1, 0.5, 1, 2, 5,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_wasm_compile_duration_seconds: %w", err)
	}

	m.dispatchLatency, err = meter.Float64Histogram(
		"cleat_dispatch_latency_seconds",
		metric.WithDescription("Time from workflow creation to claim by task_queue"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_dispatch_latency_seconds: %w", err)
	}

	m.httpRequestDuration, err = meter.Float64Histogram(
		"cleat_apps_http_request_duration_seconds",
		metric.WithDescription("HTTP request duration for backendkit apps"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(
			0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10,
		),
	)
	if err != nil {
		return nil, fmt.Errorf("cleat_apps_http_request_duration_seconds: %w", err)
	}

	return m, nil
}

// --- Counter recording methods ---

// RecordWorkflowStarted increments the workflows-started counter.
// workflowName is recorded as a label.
func (m *Metrics) RecordWorkflowStarted(ctx context.Context, workflowName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
	}, extraAttrs...)...)
	m.workflowsStarted.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordWorkflowCompleted increments the workflows-completed counter.
// workflowName and taskQueue are recorded as labels.
func (m *Metrics) RecordWorkflowCompleted(ctx context.Context, workflowName string, taskQueue string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
		attribute.String("task_queue", taskQueue),
	}, extraAttrs...)...)
	m.workflowsCompleted.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordWorkflowFailed increments the workflows-failed counter.
// workflowName and taskQueue are recorded as labels.
//
// THERE IS DELIBERATELY NO ERROR LABEL, and re-adding one as free text would
// be a defect rather than an improvement. cleat#1309.
//
// It used to take an `errMsg string` and record it as `attribute.String("error",
// errMsg)`. An arbitrary error message as a Prometheus label value is unbounded
// cardinality -- error strings carry run ids, payload fragments, service URLs
// and timestamps -- which is the standard way to exhaust a Prometheus server's
// memory.
//
// It was never live: the single non-test caller
// (cmd/cleat-worker/setup.go) passed "". What made it worth removing rather
// than leaving is that the SIGNATURE AND THE DOC COMMENT BOTH INVITED IT --
// the parameter was named errMsg and the comment said "error ... recorded as
// a label", so the next person wiring a richer failure path would fill it in.
//
// And the value waiting to be filled in is worse than a generic message: a
// divergence error embeds up to two 4 KB payload snapshots (maxPayloadLen,
// engine/durablecalls.go). That would be a cardinality explosion and a payload
// leak into the metrics pipeline in one line.
//
// If a failure BREAKDOWN is wanted, it needs a bounded classification -- an
// error code or a small closed enum -- decided on its merits, not a string
// parameter that happens to be empty today.
func (m *Metrics) RecordWorkflowFailed(ctx context.Context, workflowName string, taskQueue string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
		attribute.String("task_queue", taskQueue),
	}, extraAttrs...)...)
	m.workflowsFailed.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordFreshStep increments the fresh-steps-executed counter.
// workflowName is recorded as a label so the runner can scope step
// counts to the correct variant (matching cleat_workflows_completed_total).
func (m *Metrics) RecordFreshStep(ctx context.Context, workflowName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
	}, extraAttrs...)...)
	m.freshSteps.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordReplayStep increments the replay-steps counter by def_name.
func (m *Metrics) RecordReplayStep(ctx context.Context, defName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("def_name", defName),
	}, extraAttrs...)...)
	m.replaySteps.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordCall increments the durable-call-invocations counter.
// The label is workflow_name rather than def_name, and the choice is
// consistency rather than taste. cleat#1444's dashboard panel groups
// cleat_calls_total by workflow_name and got one undifferentiated line,
// because the metric carried no labels at all.
//
// Two names for this one value already exist in this file: workflow_name on
// RecordWorkflowStarted, RecordWorkflowCompleted, RecordWorkflowFailed,
// RecordWorkflowDuration and RecordFreshStep; def_name on RecordReplayStep.
// Five against one, and RecordFreshStep is this counter's closest sibling --
// engine/durablecalls.go records both on adjacent lines from the same
// s.defName. So a call counter labelled def_name would be the odd one out
// among the metrics it is read beside.
//
// That the value is a DEFINITION name and the dominant label says
// "workflow_name" is a real inconsistency, and it is not resolved here:
// renaming a published label breaks whatever queries it. Filed separately.
func (m *Metrics) RecordCall(ctx context.Context, workflowName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
	}, extraAttrs...)...)
	m.calls.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordCallRetry increments the DurableCallWithRetry retry counter. Call
// once per retry that actually happens (i.e. a failed attempt followed by
// another attempt), not once per attempt -- so a retry storm across many
// calls is visible as a rate, distinct from ordinary call volume, which
// freshCallWithRetry's per-call event history does not surface anywhere
// this metrics package can see.
func (m *Metrics) RecordCallRetry(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.callRetries.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// ServiceCallOutcome is the closed set of outcomes a declared-service call
// attempt settles in (docs/design/declared-services.md section 7). A struct
// with an unexported field so no caller outside this package can make a
// ninth; the zero value is "unset" and is never recorded.
type ServiceCallOutcome struct{ v string }

// String returns the label value.
func (o ServiceCallOutcome) String() string { return o.v }

var (
	ServiceCallOK          = ServiceCallOutcome{"ok"}
	ServiceCallClientError = ServiceCallOutcome{"client_error"}
	ServiceCallServerError = ServiceCallOutcome{"server_error"}
	ServiceCallTimeout     = ServiceCallOutcome{"timeout"}
	ServiceCallRefused     = ServiceCallOutcome{"refused"}
	ServiceCallNotGranted  = ServiceCallOutcome{"not_granted"}
	ServiceCallRedirect    = ServiceCallOutcome{"redirect"}
	ServiceCallOversize    = ServiceCallOutcome{"oversize"}
)

// RecordServiceCall records ONE declared-service attempt: one increment of
// cleat_service_calls_total and one observation of
// cleat_service_call_duration_seconds, each labelled exactly service and
// outcome (plus worker_id from defaultAttrs). It takes no extra attributes on
// purpose: a caller cannot add a label, and in particular not operation, which
// the workflow chooses. The zero outcome records nothing.
func (m *Metrics) RecordServiceCall(ctx context.Context, service string, outcome ServiceCallOutcome, d time.Duration) {
	if outcome.v == "" {
		return
	}
	attrs := m.mergeAttrs(
		attribute.String("service", service),
		attribute.String("outcome", outcome.v),
	)
	m.serviceCalls.Add(ctx, 1, metric.WithAttributes(attrs...))
	m.serviceCallDuration.Record(ctx, d.Seconds(), metric.WithAttributes(attrs...))
}

// RecordReplayFailure increments the replay-failures counter.
func (m *Metrics) RecordReplayFailure(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.replayFailures.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordResidentPark counts a wait that was held on the worker and says how the hold ended (cleat#4162).
func (m *Metrics) RecordResidentPark(ctx context.Context, kind, outcome string) {
	attrs := m.mergeAttrs(attribute.String("kind", kind), attribute.String("outcome", outcome))
	m.residentParks.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordResidentRefusal counts a wait that was not held, and why. A refusal is the safe answer and is what every wait gets when residency is off.
func (m *Metrics) RecordResidentRefusal(ctx context.Context, kind, reason string) {
	attrs := m.mergeAttrs(attribute.String("kind", kind), attribute.String("reason", reason))
	m.residentRefusals.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordStateVersionWaiterRefusal counts a min_state_version wait refused at the worker's waiter cap.
func (m *Metrics) RecordStateVersionWaiterRefusal(ctx context.Context) {
	m.stateVersionWaiterRefusals.Add(ctx, 1, metric.WithAttributes(m.defaultAttrs...))
}

// AddStateVersionWaitersInFlight tracks slot acquisition and release for min_state_version waits.
func (m *Metrics) AddStateVersionWaitersInFlight(ctx context.Context, delta int64) {
	m.stateVersionWaitersInFlight.Add(ctx, delta, metric.WithAttributes(m.defaultAttrs...))
}

// RecordResidentRecheck counts one store read a held store-driven wait (a signal or a promise) made to see whether what it waits for had arrived. It is the visible cost of holding such a wait.
func (m *Metrics) RecordResidentRecheck(ctx context.Context, kind, result string) {
	attrs := m.mergeAttrs(attribute.String("kind", kind), attribute.String("result", result))
	m.residentRechecks.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordResidentEviction counts a held run the worker sent back before its wait was due.
func (m *Metrics) RecordResidentEviction(ctx context.Context, reason string) {
	attrs := m.mergeAttrs(attribute.String("reason", reason))
	m.residentEvictions.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordResidentHoldDuration observes how long one held wait was held, by the kind and outcome it is counted under in cleat_resident_parks_total (cleat#5049).
func (m *Metrics) RecordResidentHoldDuration(ctx context.Context, kind, outcome string, d time.Duration) {
	attrs := m.mergeAttrs(attribute.String("kind", kind), attribute.String("outcome", outcome))
	m.residentHoldDuration.Record(ctx, d.Seconds(), metric.WithAttributes(attrs...))
}

// RecordResidentRefusedHistoryEvents adds the history length of one refused run, under the kind and reason it is counted under in cleat_resident_refusals_total (cleat#5049).
func (m *Metrics) RecordResidentRefusedHistoryEvents(ctx context.Context, kind, reason string, events int64) {
	attrs := m.mergeAttrs(attribute.String("kind", kind), attribute.String("reason", reason))
	m.residentRefusedHistoryEvents.Add(ctx, events, metric.WithAttributes(attrs...))
}

// RecordResidentEvictedHistoryEvents adds the history length of one evicted run, under the reason it is counted under in cleat_resident_evictions_total (cleat#5049).
func (m *Metrics) RecordResidentEvictedHistoryEvents(ctx context.Context, reason string, events int64) {
	attrs := m.mergeAttrs(attribute.String("reason", reason))
	m.residentEvictedHistoryEvents.Add(ctx, events, metric.WithAttributes(attrs...))
}

// AddResidentRuns moves the number of runs held right now by delta: +1 when a run is admitted, -1 when it leaves.
func (m *Metrics) AddResidentRuns(ctx context.Context, delta int64) {
	m.residentRuns.Add(ctx, delta, metric.WithAttributes(m.defaultAttrs...))
}

// AddResidentMemoryBudget records the held-run memory budget, once, when the set is built (cleat#4377).
func (m *Metrics) AddResidentMemoryBudget(ctx context.Context, bytes int64) {
	m.residentMemoryBudget.Add(ctx, bytes, metric.WithAttributes(m.defaultAttrs...))
}

// AddResidentMemoryCharged moves what the held runs are charged against the budget by delta bytes: +cost when a run is admitted, -cost when it leaves.
func (m *Metrics) AddResidentMemoryCharged(ctx context.Context, delta int64) {
	m.residentMemoryCharged.Add(ctx, delta, metric.WithAttributes(m.defaultAttrs...))
}

// ResidentSeries is the label values of the residency counters that a worker with residency on starts at zero: a (kind, outcome) pair per parks series, a (kind, reason) pair per
// refusals series, a (kind, result) pair per rechecks series, and a reason per evictions series (cleat#4474).
type ResidentSeries struct {
	Parks, Refusals, Rechecks [][2]string
	Evictions                 []string
}

// StartResidentSeriesAtZero records a 0 for each residency instrument and for each series in s. The exporter writes an instrument out only after its first measurement, so without
// this a worker that has held nothing has no cleat_resident_runs, no evictions counter and no series for any outcome it has not yet seen, and an operator cannot tell "nothing held"
// from "the exporter is broken". A 0 is an Add of 0: it creates the series the first real event then increments, and changes no total. The two history-events counters (cleat#5049)
// start on the refusal pairs and eviction reasons they mirror. The one exception is cleat_resident_hold_duration_seconds: a histogram cannot be started at zero without adding an
// observation, so it appears on the first hold and its absence beside a parks total of 0 means "nothing held".
func (m *Metrics) StartResidentSeriesAtZero(ctx context.Context, s ResidentSeries) {
	m.AddResidentRuns(ctx, 0)
	m.AddResidentMemoryCharged(ctx, 0)
	for _, p := range s.Parks {
		m.residentParks.Add(ctx, 0, metric.WithAttributes(m.mergeAttrs(attribute.String("kind", p[0]), attribute.String("outcome", p[1]))...))
	}
	for _, r := range s.Refusals {
		m.residentRefusals.Add(ctx, 0, metric.WithAttributes(m.mergeAttrs(attribute.String("kind", r[0]), attribute.String("reason", r[1]))...))
		m.residentRefusedHistoryEvents.Add(ctx, 0, metric.WithAttributes(m.mergeAttrs(attribute.String("kind", r[0]), attribute.String("reason", r[1]))...))
	}
	for _, r := range s.Rechecks {
		m.residentRechecks.Add(ctx, 0, metric.WithAttributes(m.mergeAttrs(attribute.String("kind", r[0]), attribute.String("result", r[1]))...))
	}
	for _, reason := range s.Evictions {
		m.residentEvictions.Add(ctx, 0, metric.WithAttributes(m.mergeAttrs(attribute.String("reason", reason))...))
		m.residentEvictedHistoryEvents.Add(ctx, 0, metric.WithAttributes(m.mergeAttrs(attribute.String("reason", reason))...))
	}
}

// StartReplayAndCompactionCountersAtZero records a 0 on cleat_replay_steps_total, cleat_replay_failures_total, cleat_replay_checksum_failures_total and
// cleat_compaction_events_deleted_total. The exporter writes an instrument out only after its first measurement (see StartResidentSeriesAtZero), so before the first replay,
// divergence, checksum failure or compaction a scrape had none of these families, and "none yet" could not be told from "not exported" (cleat#4664). It is called once at
// worker startup whatever the residency policy. A 0 is an Add of 0 on the worker_id series: the failure and compaction recorders add to that same series, and it changes no
// total. cleat_replay_steps_total's real series also carry def_name, which no startup knows, so its zero is a worker_id-only series of its own that stays at 0. That differs
// from cleat_workflows_active, which is deliberately not started at zero, because the acceptance for this change names the replay-steps family and a counter held at a flat 0
// adds nothing to any rate or sum; the cost is one series with no def_name under a query that groups by it.
func (m *Metrics) StartReplayAndCompactionCountersAtZero(ctx context.Context) {
	attrs := metric.WithAttributes(m.mergeAttrs()...)
	m.replaySteps.Add(ctx, 0, attrs)
	m.replayFailures.Add(ctx, 0, attrs)
	m.replayChecksumFailures.Add(ctx, 0, attrs)
	m.compactionEventsDeleted.Add(ctx, 0, attrs)
}

// RecordReplayShortHistory increments the replay-short-histories counter.
//
// NOT RecordReplayFailure, and the distinction is the whole point: a short
// history is a SUSPICION, not a divergence. cleat#1507 records a path by which
// the recorded count can legitimately exceed the rows without any history
// being lost, so this counter must stay separable from the one an operator
// pages on.
func (m *Metrics) RecordReplayShortHistory(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.replayShortHistories.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordReplayChecksumFailure increments the replay-checksum-failures counter.
func (m *Metrics) RecordReplayChecksumFailure(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.replayChecksumFailures.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordAmbiguousCall increments the ambiguous-calls counter.
func (m *Metrics) RecordAmbiguousCall(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.ambiguousCalls.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// AddCompactionEventsDeleted adds to the compaction-events-deleted counter.
func (m *Metrics) AddCompactionEventsDeleted(ctx context.Context, delta int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.compactionEventsDeleted.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// RecordEncryptionError increments the encryption-errors counter.
func (m *Metrics) RecordEncryptionError(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.encryptionErrors.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordDecryptionError increments the decryption-errors counter.
func (m *Metrics) RecordDecryptionError(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.decryptionErrors.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordContinueAsNew increments the continue-as-new counter by reason.
func (m *Metrics) RecordContinueAsNew(ctx context.Context, reason string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("reason", reason),
	}, extraAttrs...)...)
	m.continueAsNew.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordEventWriteFailure increments the failed-event-write counter by reason ("quota" or "error").
func (m *Metrics) RecordEventWriteFailure(ctx context.Context, reason string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("reason", reason),
	}, extraAttrs...)...)
	m.eventWriteFailures.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordEventWriteSuspend increments the counter of segments that ended in a failed event write by what the bound did with the run:
// "retrying" (suspended again, with a backoff), "exhausted" (the run is failed) or "uncounted" (the store could not count it, so
// the retry is unbounded as it was before cleat#4167). Nil-safe.
func (m *Metrics) RecordEventWriteSuspend(ctx context.Context, state string, extraAttrs ...attribute.KeyValue) {
	if m == nil {
		return
	}
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("state", state),
	}, extraAttrs...)...)
	m.eventWriteSuspends.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordWasmFuelExhausted increments the wasm-fuel-exhausted counter.
func (m *Metrics) RecordWasmFuelExhausted(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.wasmFuelExhausted.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordComponentPrecompileFallback counts one component a failed precompile child sent back to this worker to compile in-process.
func (m *Metrics) RecordComponentPrecompileFallback(ctx context.Context, reason string) {
	attrs := m.mergeAttrs(attribute.String("reason", reason))
	m.componentPrecompileFallbacks.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordPluginCallDuration records a plugin call duration by plugin and function.
func (m *Metrics) RecordPluginCallDuration(ctx context.Context, duration time.Duration, pluginName, functionName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("plugin", pluginName),
		attribute.String("func", functionName),
	}, extraAttrs...)...)
	m.pluginCallDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordWorkflowsDeadLettered increments the workflows-dead-lettered counter.
func (m *Metrics) RecordWorkflowsDeadLettered(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.workflowsDeadLettered.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordWorkflowsClaimed increments the workflows-claimed counter by count,
// for one definition.
//
// PER DEFINITION, NOT PER BATCH, which is why this takes a name and the caller
// changed. A claim returns a heterogeneous batch -- sticky and general work for
// whatever definitions happen to be queued -- so the old signature could not
// carry a label even in principle: there is no single definition a batch of
// eight belongs to. cleat#1444's panel grouped it by workflow_name and drew one
// line, and no amount of labelling at THIS function would have fixed that
// without the caller splitting the batch first.
//
// workflow_name rather than def_name for the reason given on RecordCall: every
// other cleat_workflows_*_total counter in this file carries workflow_name.
func (m *Metrics) RecordWorkflowsClaimed(ctx context.Context, count int64, workflowName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
	}, extraAttrs...)...)
	m.workflowsClaimed.Add(ctx, count, metric.WithAttributes(attrs...))
}

// RecordExecutionFencedOut increments the fenced-out-executions counter.
// cleat#2008: one execution's own batched, generation-fenced heartbeat
// reported its (run, generation) pair unstamped -- another execution now
// holds the run -- so this execution's context was cancelled before it could
// start another durable call.
func (m *Metrics) RecordExecutionFencedOut(ctx context.Context, workflowName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
	}, extraAttrs...)...)
	m.executionsFencedOut.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordWorkflowRelease increments the counter of workflows a worker released
// because THIS worker could not serve them (a version or plugin mismatch, a
// history it cannot decrypt), labelled by which check refused. A run that no
// live worker can serve is released again on every backoff interval and stays
// 'ready', so without this the only sign of it is a log line; a rate on
// check="history_decrypt" is the alert. cleat#2311.
func (m *Metrics) RecordWorkflowRelease(ctx context.Context, check string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("check", check),
	}, extraAttrs...)...)
	m.workflowReleases.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordWasmCacheHit increments the wasm-cache-hits counter.
func (m *Metrics) RecordWasmCacheHit(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.wasmCacheHits.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordWasmCacheMiss increments the wasm-cache-misses counter.
func (m *Metrics) RecordWasmCacheMiss(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.wasmCacheMisses.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordCompactionStateCleared adds to the compaction-state-cleared counter.
func (m *Metrics) RecordCompactionStateCleared(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.compactionStateCleared.Add(ctx, count, metric.WithAttributes(attrs...))
}

// RecordEventsDeleted adds to the events-deleted counter.
func (m *Metrics) RecordEventsDeleted(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.eventsDeleted.Add(ctx, count, metric.WithAttributes(attrs...))
}

// RecordWorkflowsPurged adds to the workflows-purged counter: how many
// completed workflow_instances rows the completed-workflow retention policy
// has permanently deleted, so an operator can see retention working (or
// notice it silently doing nothing) rather than inferring it from table size.
func (m *Metrics) RecordWorkflowsPurged(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.workflowsPurged.Add(ctx, count, metric.WithAttributes(attrs...))
}

// RecordBackgroundLoop increments the background-loops counter.
func (m *Metrics) RecordBackgroundLoop(ctx context.Context, loopName, status string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("loop_name", loopName),
		attribute.String("status", status),
	}, extraAttrs...)...)
	m.backgroundLoops.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordPluginEventsLost adds to the plugin-events-lost counter (cleat#2168).
//
// A plugin that buffers events (audit-log queues one per request) reports each one it gives up on
// through plugin.Environment.EventsLost, which the worker points here. The plugin name and the reason
// are the only labels: the reason is a short fixed word chosen by the plugin, never a tenant, path or
// error text, so the series count stays the number of (plugin, reason) pairs.
func (m *Metrics) RecordPluginEventsLost(ctx context.Context, pluginName, reason string, count int64, extraAttrs ...attribute.KeyValue) {
	if count <= 0 {
		return
	}
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("plugin", pluginName),
		attribute.String("reason", reason),
	}, extraAttrs...)...)
	m.pluginEventsLost.Add(ctx, count, metric.WithAttributes(attrs...))
}

// RecordPluginOperation adds to the plugin-operations counter (cleat#3874).
//
// A plugin reports an operation through plugin.Environment.CountOperation, which the worker points
// here. The tenant is a label so that tenants never share a series (cleat#1097: a gauge keyed by
// definition name alone blended every tenant's workflows of that name). The operation is a short fixed
// word chosen by the plugin, never error text, so the series count is tenants x the plugin's
// operations. A count of zero or less records nothing.
func (m *Metrics) RecordPluginOperation(ctx context.Context, pluginName, tenantID, operation string, count int64, extraAttrs ...attribute.KeyValue) {
	if count <= 0 {
		return
	}
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("plugin", pluginName),
		attribute.String("tenant_id", tenantID),
		attribute.String("operation", operation),
	}, extraAttrs...)...)
	m.pluginOperations.Add(ctx, count, metric.WithAttributes(attrs...))
}

// RecordSecretKeyReload increments the SIGHUP key-reload counter, labelled by
// whether the attempt succeeded (cleat#2298's S1: "a success/failure metric,
// not just a log line"). success is a bool rather than a free-form status
// string because there are exactly two outcomes here -- the reload either
// swapped both rings or touched neither (see reloadKeyRingsOnSIGHUP,
// cmd/cleat-worker) -- and a string label would let a caller introduce a
// third value this metric was never designed to distinguish.
func (m *Metrics) RecordSecretKeyReload(ctx context.Context, success bool, extraAttrs ...attribute.KeyValue) {
	status := "failure"
	if success {
		status = "success"
	}
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("status", status),
	}, extraAttrs...)...)
	m.secretKeyReloads.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordDBProbe records one deadline-bounded database call: how long it took and whether it counts
// as reachable (it returned without error and inside its deadline). consecutiveFailures is the run
// of failed calls ending with this one (0 after a success); lastSuccess is the time of the latest
// good call, the zero time if there has been none. cleat#2007.
func (m *Metrics) RecordDBProbe(ctx context.Context, dialect string, elapsed time.Duration, reachable bool, consecutiveFailures int64, lastSuccess time.Time) {
	attrs := m.mergeAttrs(attribute.String("dialect", dialect))
	var up int64
	if reachable {
		up = 1
	}
	m.dbReachable.Record(ctx, up, metric.WithAttributes(attrs...))
	m.dbConsecutiveFailures.Record(ctx, consecutiveFailures, metric.WithAttributes(attrs...))
	m.dbProbeDuration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(attrs...))
	if !lastSuccess.IsZero() {
		m.dbLastSuccess.Record(ctx, float64(lastSuccess.UnixNano())/1e9, metric.WithAttributes(attrs...))
	}
}

// RecordBackgroundLoopRestart increments the background-loop-restarts counter.
func (m *Metrics) RecordBackgroundLoopRestart(ctx context.Context, loopName string, count int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("loop_name", loopName),
	}, extraAttrs...)...)
	m.backgroundLoopRestarts.Add(ctx, count, metric.WithAttributes(attrs...))
}

// RecordReaperInstancesClaimed adds to the reaper-instances-claimed counter.
//
// TAKES A COUNT, AND HAS NO status LABEL, both deliberately. It was declared as
// Add(1) with a `status` label, which would need one call per reclaimed row
// carrying that row's outcome. The reaper is a single bounded UPDATE whose
// status is a CASE over pending_terminal_status, and ReapStaleInstances returns
// RowsAffected -- a bare count -- on all four dialects. Recovering the per-row
// status means RETURNING/OUTPUT, which MySQL does not have, so on that dialect
// the label could only ever be populated by a second query racing the UPDATE.
//
// A label that can never vary is worse than no label: it advertises a dimension
// an operator can group by, and every query returns one bucket. Removing it
// costs nothing because the metric has emitted no samples -- it had zero call
// sites when this was written, so no series and no dashboard depend on its
// shape. cleat#1317.
func (m *Metrics) RecordReaperInstancesClaimed(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	if count <= 0 {
		return
	}
	m.reaperInstancesClaimed.Add(ctx, count, metric.WithAttributes(m.mergeAttrs(extraAttrs...)...))
}

// RecordSuspectedDBStall increments the suspected-database-stall counter.
// cleat#2006: fired once per reaper tick where the stale running set looked
// like a whole-fleet stall (nearly all running rows stale, across more than
// one worker, clustered in time) rather than dead workers, so reclaiming
// was deferred that tick.
func (m *Metrics) RecordSuspectedDBStall(ctx context.Context, extraAttrs ...attribute.KeyValue) {
	m.suspectedDBStalls.Add(ctx, 1, metric.WithAttributes(m.mergeAttrs(extraAttrs...)...))
}

// RecordHTTPRequest increments the HTTP requests counter.
func (m *Metrics) RecordHTTPRequest(ctx context.Context, method, path, status string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("method", method),
		attribute.String("path", path),
		attribute.String("status", status),
	}, extraAttrs...)...)
	m.httpRequests.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// --- UpDownCounter methods ---

// AddWorkflowActive increments or decrements the active workflow gauge.
// Pass a positive value to increment, negative to decrement.
func (m *Metrics) AddWorkflowActive(ctx context.Context, delta int64, workflowName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
	}, extraAttrs...)...)
	m.workflowsActive.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetWorkerCount sets the worker count gauge to the given value.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetWorkerCount(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := count - m.lastWorkerCount
	m.lastWorkerCount = count
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.workerCount.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetEventHistorySize sets the event history size gauge to the given value.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetEventHistorySize(ctx context.Context, sizeBytes int64, workflowName string, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	last, exists := m.lastEventHistorySize[workflowName]
	delta := sizeBytes - last
	if !exists {
		delta = sizeBytes
	}
	m.lastEventHistorySize[workflowName] = sizeBytes
	m.mu.Unlock()

	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
	}, extraAttrs...)...)
	m.eventHistorySize.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetPluginConnectionsInUse sets the plugin connections in use gauge.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetPluginConnectionsInUse(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := count - m.lastPluginConnectionsInUse
	m.lastPluginConnectionsInUse = count
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.pluginConnectionsInUse.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetPluginConnectionsMax sets the plugin connections max gauge.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetPluginConnectionsMax(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := count - m.lastPluginConnectionsMax
	m.lastPluginConnectionsMax = count
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.pluginConnectionsMax.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetWasmCompiledModuleCacheEntries sets the compiled-module cache gauge.
//
// cleat#1563: this cache had no bound and no metric, while the similarly-named
// cleat_wasm_cache_entries measured a different cache entirely.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetWasmCompiledModuleCacheEntries(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := count - m.lastWasmCompiledModuleCacheEntries
	m.lastWasmCompiledModuleCacheEntries = count
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.wasmCompiledModuleCacheEntries.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetWasmCompiledModuleCacheBytes sets the compiled-module cache's estimated
// size gauge.
func (m *Metrics) SetWasmCompiledModuleCacheBytes(ctx context.Context, bytes int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := bytes - m.lastWasmCompiledModuleCacheBytes
	m.lastWasmCompiledModuleCacheBytes = bytes
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.wasmCompiledModuleCacheBytes.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetWasmCacheEntries sets the WASM cache entries gauge.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetWasmCacheEntries(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := count - m.lastWasmCacheEntries
	m.lastWasmCacheEntries = count
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.wasmCacheEntries.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetWasmCacheBytes sets the WASM cache bytes gauge.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetWasmCacheBytes(ctx context.Context, bytes int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := bytes - m.lastWasmCacheBytes
	m.lastWasmCacheBytes = bytes
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.wasmCacheBytes.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetWorkflowsStuck sets the workflows stuck gauge.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetWorkflowsStuck(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := count - m.lastWorkflowsStuck
	m.lastWorkflowsStuck = count
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.workflowsStuck.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetEventHistoryRowCount sets the event history row count gauge.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetEventHistoryRowCount(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := count - m.lastEventHistoryRowCount
	m.lastEventHistoryRowCount = count
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.eventHistoryRowCount.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetConcurrencyKeysTotal sets the concurrency keys total gauge.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetConcurrencyKeysTotal(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := count - m.lastConcurrencyKeysTotal
	m.lastConcurrencyKeysTotal = count
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.concurrencyKeysTotal.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// SetConcurrencyKeysExpiringSoon sets the concurrency keys expiring soon gauge.
// Uses delta tracking to convert absolute values to UpDownCounter deltas.
func (m *Metrics) SetConcurrencyKeysExpiringSoon(ctx context.Context, count int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := count - m.lastConcurrencyKeysExpiringSoon
	m.lastConcurrencyKeysExpiringSoon = count
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.concurrencyKeysExpiringSoon.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// --- Memory UpDownCounter methods (delta-tracked) ---

// RecordMemoryRSS records worker process RSS in bytes.
// Converts the absolute value to a delta for the UpDownCounter.
func (m *Metrics) RecordMemoryRSS(ctx context.Context, bytes int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := bytes - m.lastRSS
	m.lastRSS = bytes
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.memoryRSS.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// RecordMemoryAvailable records available memory in bytes.
// Converts the absolute value to a delta for the UpDownCounter.
func (m *Metrics) RecordMemoryAvailable(ctx context.Context, bytes int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := bytes - m.lastAvailable
	m.lastAvailable = bytes
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.memoryAvailable.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// RecordMemoryTotal records total allocatable memory in bytes.
// Converts the absolute value to a delta for the UpDownCounter.
func (m *Metrics) RecordMemoryTotal(ctx context.Context, bytes int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := bytes - m.lastTotal
	m.lastTotal = bytes
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.memoryTotal.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// RecordConcurrencyLimit records the current effective concurrency cap.
// Converts the absolute value to a delta for the UpDownCounter.
func (m *Metrics) RecordConcurrencyLimit(ctx context.Context, limit int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := limit - m.lastConcurrencyLimit
	m.lastConcurrencyLimit = limit
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.concurrencyLimit.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// RecordDesiredConcurrency records the configured --concurrency value.
// Converts the absolute value to a delta for the UpDownCounter.
func (m *Metrics) RecordDesiredConcurrency(ctx context.Context, desired int64, extraAttrs ...attribute.KeyValue) {
	m.mu.Lock()
	delta := desired - m.lastDesiredConcurrency
	m.lastDesiredConcurrency = desired
	m.mu.Unlock()

	attrs := m.mergeAttrs(extraAttrs...)
	m.desiredConcurrency.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// workflowMemoryKey scopes the delta baseline to the tenant that produced it.
//
// cleat#1097. THE BASELINE HAD TO MOVE WITH THE LABEL, and this is the half
// that makes a naive fix worse than the defect. workflowMemoryEstimate is an
// UpDownCounter, so this function converts an absolute estimate into a DELTA
// against the last value it saw. Keyed by def_name alone, tenant A's estimate
// was differenced against tenant B's last value -- so adding a tenant
// attribute while leaving this map name-keyed would have produced a per-tenant
// series carrying arithmetic computed across tenants. Blended numbers replaced
// by wrong ones, and the label would have made them look trustworthy.
type workflowMemoryKey struct {
	tenantID string
	defName  string
}

// RecordWorkflowGuestLinearMemory records the size of the guest memory at invocation exit.
func (m *Metrics) RecordWorkflowGuestLinearMemory(ctx context.Context, workflowName, language string, bytes uint64) {
	attrs := m.mergeAttrs(attribute.String("workflow_name", workflowName), attribute.String("language", language))
	m.guestLinearMemory.Record(ctx, float64(bytes), metric.WithAttributes(attrs...))
}

// RecordWorkflowMemoryEstimate records the estimated memory per workflow
// execution, scoped to the tenant. Converts the absolute value to a delta for
// the UpDownCounter.
func (m *Metrics) RecordWorkflowMemoryEstimate(ctx context.Context, tenantID, defName string, bytes float64, extraAttrs ...attribute.KeyValue) {
	key := workflowMemoryKey{tenantID: tenantID, defName: defName}
	m.mu.Lock()
	last, exists := m.lastWorkflowMemoryEstimate[key]
	delta := int64(bytes - last)
	if !exists {
		delta = int64(bytes)
	}
	m.lastWorkflowMemoryEstimate[key] = bytes
	m.mu.Unlock()

	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("def_name", defName),
		attribute.String("tenant_id", tenantID),
	}, extraAttrs...)...)
	m.workflowMemoryEstimate.Add(ctx, delta, metric.WithAttributes(attrs...))
}

// --- Int64Gauge methods ---

// SetQueueDepth sets the queue depth gauge.
func (m *Metrics) SetQueueDepth(ctx context.Context, depth int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.queueDepth.Record(ctx, depth, metric.WithAttributes(attrs...))
}

// SetConcurrencySlotsInUse records the runs occupying a concurrency slot (in flight minus held). The dispatch loop calls it on every tick, beside
// RecordConcurrencyLimit, and on every pass of its drain branch, which skips the tick (cleat#4665).
func (m *Metrics) SetConcurrencySlotsInUse(ctx context.Context, n int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.concurrencySlotsInUse.Record(ctx, n, metric.WithAttributes(attrs...))
}

// SetRetentionLastRunTimestamp sets the retention last run timestamp gauge.
func (m *Metrics) SetRetentionLastRunTimestamp(ctx context.Context, ts int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.retentionLastRunTimestamp.Record(ctx, ts, metric.WithAttributes(attrs...))
}

// SetBackgroundLoopItemsProcessed sets the background loop items processed gauge.
func (m *Metrics) SetBackgroundLoopItemsProcessed(ctx context.Context, loopName string, count int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("loop_name", loopName),
	}, extraAttrs...)...)
	m.backgroundLoopItemsProcessed.Record(ctx, count, metric.WithAttributes(attrs...))
}

// --- Float64Gauge methods ---

// SetReplayThroughput sets the replay step throughput rate gauge.
func (m *Metrics) SetReplayThroughput(ctx context.Context, rate float64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.replayThroughput.Record(ctx, rate, metric.WithAttributes(attrs...))
}

// SetFreshThroughput sets the fresh step throughput rate gauge.
func (m *Metrics) SetFreshThroughput(ctx context.Context, rate float64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.freshThroughput.Record(ctx, rate, metric.WithAttributes(attrs...))
}

// SetFreshStepCount sets the cumulative fresh step count gauge.
func (m *Metrics) SetFreshStepCount(ctx context.Context, val int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.freshStepCountGauge.Record(ctx, val, metric.WithAttributes(attrs...))
}

// SetReplayStepCount sets the cumulative replay step count gauge.
func (m *Metrics) SetReplayStepCount(ctx context.Context, val int64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.replayStepCountGauge.Record(ctx, val, metric.WithAttributes(attrs...))
}

// SetMemoryPressure sets the memory pressure gauge.
func (m *Metrics) SetMemoryPressure(ctx context.Context, pressure float64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.memoryPressure.Record(ctx, pressure, metric.WithAttributes(attrs...))
}

// SetScalingPressure sets the composite scaling pressure gauge.
func (m *Metrics) SetScalingPressure(ctx context.Context, pressure float64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.scalingPressure.Record(ctx, pressure, metric.WithAttributes(attrs...))
}

// SetBackgroundLoopDuration sets the background loop duration gauge.
func (m *Metrics) SetBackgroundLoopDuration(ctx context.Context, loopName string, seconds float64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("loop_name", loopName),
	}, extraAttrs...)...)
	m.backgroundLoopDuration.Record(ctx, seconds, metric.WithAttributes(attrs...))
}

// SetBackgroundLoopLastRun sets the background loop last run timestamp gauge.
func (m *Metrics) SetBackgroundLoopLastRun(ctx context.Context, loopName string, ts float64, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("loop_name", loopName),
	}, extraAttrs...)...)
	m.backgroundLoopLastRun.Record(ctx, ts, metric.WithAttributes(attrs...))
}

// --- Histogram recording methods ---

// RecordClaimLatency records the time taken to claim a workflow.
func (m *Metrics) RecordClaimLatency(ctx context.Context, duration time.Duration, workflowName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
	}, extraAttrs...)...)
	m.claimLatency.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordWasmLoadLatency records the time taken to load a WASM module.
func (m *Metrics) RecordWasmLoadLatency(ctx context.Context, duration time.Duration, defName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("def_name", defName),
	}, extraAttrs...)...)
	m.wasmLoadLatency.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordDBQueryLatency records a database query duration.
func (m *Metrics) RecordDBQueryLatency(ctx context.Context, duration time.Duration, operation string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("operation", operation),
	}, extraAttrs...)...)
	m.dbQueryLatency.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordWorkflowDuration records the total execution duration of a workflow.
func (m *Metrics) RecordWorkflowDuration(ctx context.Context, duration time.Duration, workflowName string, status string, taskQueue string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("workflow_name", workflowName),
		attribute.String("status", status),
		attribute.String("task_queue", taskQueue),
	}, extraAttrs...)...)
	m.workflowDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordReplayDuration records the duration of workflow replay execution.
func (m *Metrics) RecordReplayDuration(ctx context.Context, duration time.Duration, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.replayDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordFreshDuration records the duration of first-run workflow execution by def_name.
func (m *Metrics) RecordFreshDuration(ctx context.Context, duration time.Duration, defName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("def_name", defName),
	}, extraAttrs...)...)
	m.freshDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordPollWaitDuration records the time spent waiting for work in poll queries.
func (m *Metrics) RecordPollWaitDuration(ctx context.Context, duration time.Duration, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(extraAttrs...)
	m.pollWaitDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordWasmCompileDuration records WASM compile duration by def_name.
func (m *Metrics) RecordWasmCompileDuration(ctx context.Context, duration time.Duration, defName string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("def_name", defName),
	}, extraAttrs...)...)
	m.wasmCompileDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordDispatchLatency records time from workflow creation to claim by task_queue.
func (m *Metrics) RecordDispatchLatency(ctx context.Context, duration time.Duration, taskQueue string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("task_queue", taskQueue),
	}, extraAttrs...)...)
	m.dispatchLatency.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordHTTPRequestDuration records an HTTP request duration for backendkit apps.
func (m *Metrics) RecordHTTPRequestDuration(ctx context.Context, duration time.Duration, method, path string, extraAttrs ...attribute.KeyValue) {
	attrs := m.mergeAttrs(append([]attribute.KeyValue{
		attribute.String("method", method),
		attribute.String("path", path),
	}, extraAttrs...)...)
	m.httpRequestDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// --- HTTP handler ---

// ServeHTTP returns an http.Handler that serves the current metrics in
// Prometheus exposition format (text/plain; version=0.0.4).
func (m *Metrics) ServeHTTP() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Use a shorter timeout for collecting metrics to avoid
		// blocking the HTTP handler.
		collectCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()

		var rm metricdata.ResourceMetrics
		if err := m.reader.Collect(collectCtx, &rm); err != nil {
			http.Error(w, "metrics collection error: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// cleat#3001: an `internal` definition's NAME must not reach this
		// unauthenticated scrape. The series are process-global while the class
		// is per-tenant, so the decision is made here -- one place -- over the
		// names the worker has noted, rather than at the sixteen record sites.
		dropInternalSeries(&rm, m.isInternalDef)

		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		if err := writePrometheusText(w, &rm); err != nil {
			// Partial write may have occurred; nothing we can do.
			return
		}
	})
}

// NoteInternalDefs records definition names this process has learned are
// `internal`, so ServeHTTP drops their series. Additive and safe for concurrent
// use; an empty name is ignored.
func (m *Metrics) NoteInternalDefs(names ...string) {
	if m == nil || len(names) == 0 {
		return
	}
	m.internalMu.Lock()
	defer m.internalMu.Unlock()
	if m.internalDefs == nil {
		m.internalDefs = make(map[string]struct{}, len(names))
	}
	for _, n := range names {
		if n != "" {
			m.internalDefs[n] = struct{}{}
		}
	}
}

func (m *Metrics) isInternalDef(name string) bool {
	m.internalMu.RLock()
	defer m.internalMu.RUnlock()
	_, ok := m.internalDefs[name]
	return ok
}

// nameLabelKeys are the series labels that carry a definition name. A data
// point labelled with an internal name under either is dropped from the scrape.
var nameLabelKeys = [...]attribute.Key{"workflow_name", "def_name"}

// dropInternalSeries removes, IN PLACE, every data point whose series names a
// definition the caller reports as internal (cleat#3001).
//
// It filters the collected metricdata rather than the rendered text, because a
// text filter cannot tell a label value from a description that mentions one --
// and rather than at the record sites, because those are sixteen and the scrape
// is one. A metric whose points all drop renders nothing: writeMetric already
// returns early on an empty point slice.
func dropInternalSeries(rm *metricdata.ResourceMetrics, isInternal func(string) bool) {
	for si := range rm.ScopeMetrics {
		for mi := range rm.ScopeMetrics[si].Metrics {
			m := &rm.ScopeMetrics[si].Metrics[mi]
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				data.DataPoints = keepPublicPoints(data.DataPoints, isInternal)
				m.Data = data
			case metricdata.Sum[float64]:
				data.DataPoints = keepPublicPoints(data.DataPoints, isInternal)
				m.Data = data
			case metricdata.Gauge[int64]:
				data.DataPoints = keepPublicPoints(data.DataPoints, isInternal)
				m.Data = data
			case metricdata.Gauge[float64]:
				data.DataPoints = keepPublicPoints(data.DataPoints, isInternal)
				m.Data = data
			case metricdata.Histogram[int64]:
				data.DataPoints = keepPublicHistogramPoints(data.DataPoints, isInternal)
				m.Data = data
			case metricdata.Histogram[float64]:
				data.DataPoints = keepPublicHistogramPoints(data.DataPoints, isInternal)
				m.Data = data
			default:
				// A metric type not listed above would pass through UNFILTERED --
				// fail-open. Nothing emits one today (every instrument in this file
				// is a Sum, Gauge or Histogram), so this is unreachable rather than
				// merely unhandled; a new instrument of another type
				// (ExponentialHistogram, say) must add its case HERE, not assume
				// this comment covers it. cleat-review, on #3123.
			}
		}
	}
}

func keepPublicPoints[N int64 | float64](points []metricdata.DataPoint[N], isInternal func(string) bool) []metricdata.DataPoint[N] {
	kept := points[:0]
	for _, dp := range points {
		if seriesNamesInternal(dp.Attributes, isInternal) {
			continue
		}
		kept = append(kept, dp)
	}
	return kept
}

func keepPublicHistogramPoints[N int64 | float64](points []metricdata.HistogramDataPoint[N], isInternal func(string) bool) []metricdata.HistogramDataPoint[N] {
	kept := points[:0]
	for _, dp := range points {
		if seriesNamesInternal(dp.Attributes, isInternal) {
			continue
		}
		kept = append(kept, dp)
	}
	return kept
}

// seriesNamesInternal reports whether a data point's series is labelled with a
// definition name the caller treats as internal.
func seriesNamesInternal(attrs attribute.Set, isInternal func(string) bool) bool {
	for _, k := range nameLabelKeys {
		if v, ok := attrs.Value(k); ok && isInternal(v.AsString()) {
			return true
		}
	}
	return false
}

// --- Lifecycle ---

// Shutdown flushes and shuts down the metrics pipeline. It should be called
// when the worker is shutting down.
func (m *Metrics) Shutdown(ctx context.Context) error {
	return m.mp.Shutdown(ctx)
}

// --- Internal helpers ---

// mergeAttrs combines default attributes with call-specific attributes.
// Call-specific attributes override defaults if they share the same key.
func (m *Metrics) mergeAttrs(attrs ...attribute.KeyValue) []attribute.KeyValue {
	if len(attrs) == 0 {
		return m.defaultAttrs
	}
	// Build a set of keys from call-specific attrs to detect overrides.
	override := make(map[attribute.Key]struct{}, len(attrs))
	for _, a := range attrs {
		override[a.Key] = struct{}{}
	}
	result := make([]attribute.KeyValue, 0, len(m.defaultAttrs)+len(attrs))
	for _, d := range m.defaultAttrs {
		if _, ok := override[d.Key]; !ok {
			result = append(result, d)
		}
	}
	result = append(result, attrs...)
	return result
}

// --- Prometheus text format writer ---

// writePrometheusText formats a ResourceMetrics tree into Prometheus
// exposition format and writes it to w.
func writePrometheusText(w io.Writer, rm *metricdata.ResourceMetrics) error {
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if err := writeMetric(w, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeMetric writes a single metric in Prometheus exposition format.
func writeMetric(w io.Writer, m metricdata.Metrics) error {
	// Write the HELP and TYPE lines at most once per metric name.
	switch data := m.Data.(type) {
	case metricdata.Sum[int64]:
		if len(data.DataPoints) == 0 {
			return nil
		}
		typ := "counter"
		if !data.IsMonotonic {
			typ = "gauge"
		}
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", m.Name, m.Description, m.Name, typ); err != nil {
			return err
		}
		for _, dp := range data.DataPoints {
			labels := formatLabels(dp.Attributes)
			if _, err := fmt.Fprintf(w, "%s%s %d\n", m.Name, labels, dp.Value); err != nil {
				return err
			}
		}

	case metricdata.Sum[float64]:
		if len(data.DataPoints) == 0 {
			return nil
		}
		typ := "counter"
		if !data.IsMonotonic {
			typ = "gauge"
		}
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", m.Name, m.Description, m.Name, typ); err != nil {
			return err
		}
		for _, dp := range data.DataPoints {
			labels := formatLabels(dp.Attributes)
			if _, err := fmt.Fprintf(w, "%s%s %g\n", m.Name, labels, dp.Value); err != nil {
				return err
			}
		}

	case metricdata.Gauge[int64]:
		if len(data.DataPoints) == 0 {
			return nil
		}
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n", m.Name, m.Description, m.Name); err != nil {
			return err
		}
		for _, dp := range data.DataPoints {
			labels := formatLabels(dp.Attributes)
			if _, err := fmt.Fprintf(w, "%s%s %d\n", m.Name, labels, dp.Value); err != nil {
				return err
			}
		}

	case metricdata.Gauge[float64]:
		if len(data.DataPoints) == 0 {
			return nil
		}
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n", m.Name, m.Description, m.Name); err != nil {
			return err
		}
		for _, dp := range data.DataPoints {
			labels := formatLabels(dp.Attributes)
			if _, err := fmt.Fprintf(w, "%s%s %g\n", m.Name, labels, dp.Value); err != nil {
				return err
			}
		}

	case metricdata.Histogram[int64]:
		if len(data.DataPoints) == 0 {
			return nil
		}
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s histogram\n", m.Name, m.Description, m.Name); err != nil {
			return err
		}
		for _, dp := range data.DataPoints {
			if err := writeHistogramDataPoint(w, m.Name, dp.Attributes, dp.Bounds, dp.BucketCounts, dp.Count, float64(dp.Sum)); err != nil {
				return err
			}
		}

	case metricdata.Histogram[float64]:
		if len(data.DataPoints) == 0 {
			return nil
		}
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s histogram\n", m.Name, m.Description, m.Name); err != nil {
			return err
		}
		for _, dp := range data.DataPoints {
			if err := writeHistogramDataPoint(w, m.Name, dp.Attributes, dp.Bounds, dp.BucketCounts, dp.Count, float64(dp.Sum)); err != nil {
				return err
			}
		}
	}

	return nil
}

// writeHistogramDataPoint writes a single histogram data point in Prometheus
// exposition format, including _bucket, _count, and _sum lines.
//
// Two things about the exposition format that this used to get wrong (cleat#2266), and that made
// Prometheus reject the whole scrape rather than one series:
//
//   - formatLabels already returns its labels wrapped in braces, so a bucket line is built by adding
//     `le` INSIDE them. Wrapping the result in a second pair produced `{{a="b"},le="1"}`.
//   - `_bucket` counts are CUMULATIVE: le="x" is the number of observations <= x, and le="+Inf" equals
//     `_count`. OTel's BucketCounts are per-bucket (len(bounds)+1 of them, the last being everything
//     above the top bound), so they are summed here.
func writeHistogramDataPoint(
	w io.Writer,
	name string,
	attrs attribute.Set,
	bounds []float64,
	bucketCounts []uint64,
	count uint64,
	sum float64,
) error {
	labels := formatLabels(attrs)

	var cumulative uint64
	for i, bound := range bounds {
		if i < len(bucketCounts) {
			cumulative += bucketCounts[i]
		}
		if _, err := fmt.Fprintf(w, "%s_bucket%s %d\n", name, labelsWithLE(labels, fmt.Sprintf("%g", bound)), cumulative); err != nil {
			return err
		}
	}
	// +Inf is every observation, so it is _count by definition, not the last bucket's own tally.
	if _, err := fmt.Fprintf(w, "%s_bucket%s %d\n", name, labelsWithLE(labels, "+Inf"), count); err != nil {
		return err
	}

	// _count and _sum.
	if _, err := fmt.Fprintf(w, "%s_count%s %d\n", name, labels, count); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "%s_sum%s %g\n", name, labels, sum); err != nil {
		return err
	}

	return nil
}

// labelsWithLE adds the `le` label to a label string produced by formatLabels, which is either empty
// or `{k="v",...}`.
func labelsWithLE(labels, le string) string {
	if labels == "" {
		return fmt.Sprintf("{le=%q}", le)
	}
	return fmt.Sprintf("%s,le=%q}", strings.TrimSuffix(labels, "}"), le)
}

// formatLabels renders an attribute.Set as a Prometheus label string.
// The result is either empty (no labels) or of the form `{key="val",key2="val2"}`.
func formatLabels(attrs attribute.Set) string {
	if attrs.Len() == 0 {
		return ""
	}
	// Collect and sort keys for deterministic output.
	iter := attrs.Iter()
	kvs := make([]attribute.KeyValue, 0, attrs.Len())
	for iter.Next() {
		kvs = append(kvs, iter.Attribute())
	}
	sort.Slice(kvs, func(i, j int) bool {
		return kvs[i].Key < kvs[j].Key
	})

	var buf strings.Builder
	buf.WriteByte('{')
	for i, kv := range kvs {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(string(kv.Key))
		buf.WriteString(`="`)
		buf.WriteString(escapeLabelValue(kv.Value.AsString()))
		buf.WriteByte('"')
	}
	buf.WriteByte('}')
	return buf.String()
}

// escapeLabelValue escapes a Prometheus label value according to the
// exposition format specification: backslash, double-quote, newline,
// and carriage return are escaped.
func escapeLabelValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	s = strings.ReplaceAll(s, "\r", `\r`)
	return s
}
