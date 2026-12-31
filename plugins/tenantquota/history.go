package tenantquota

// The stored-history ceiling (cleat#5299).
//
// # What is counted
//
// Per tenant, from the schema: the byte length of the twelve payload columns of
// every event_history row of that tenant (request, response, error,
// signal_payload, child_input, new_input, plugin_input, plugin_output,
// plugin_error, promise_result, promise_error, payload), plus the compacted
// history compaction removed from event_history: workflow_instances.compaction_state
// on MySQL and SQL Server, workflow_payloads.compaction_state on PostgreSQL.
//
// Not counted: identifier and metadata columns (service, operation, *_name, *_id,
// signal_names, defer_description, checksum, timestamps, integers), workflow
// input, result and query_state, row, index and TOAST overhead, other plugins'
// tables, and payloads offloaded elsewhere. The unit is bytes of stored event and
// compaction payload text, not on-disk size, and it differs by dialect: PostgreSQL
// counts UTF-8 bytes (jsonb in its canonical text form), MySQL UTF-8 bytes, SQL
// Server UTF-16 bytes (an ASCII character counts twice). No cross-dialect byte
// identity is claimed.
//
// # What the ceiling does
//
// A workflow START is refused (429) when the tenant's measured history is at or
// over its ceiling. Workflows already running keep appending: this is a bound on
// starting more, not on writing. It is not a hard cap: growth between
// measurements, running workflows, starts that do not come through
// POST /api/workflows/:name/start (schedules, triggers, children, continue-as-new,
// retries, re-runs) and, on PostgreSQL, history whose workflow row has been swept
// all escape it.
//
// # Fail closed
//
// A ceiling that is in effect and cannot be checked REFUSES the start (503). This
// is the opposite of the start-rate quota, which fails open (middleware.go), and it
// is deliberate: the start-rate quota is an accounting bound over days where a
// refused legitimate start costs more than an overshoot; this one is a bound on
// growth, and an unmeasurable tenant growing without limit is the thing it exists
// to prevent. One exception keeps the start-rate promise: when NO ceiling is in
// effect for a tenant (the key is 0, or the default is off) and its own quota row
// cannot be read, the start is allowed with a warning, exactly as the start-rate
// quota does.
//
// # How it is measured
//
// One aggregate statement per tenant (O(that tenant's rows): event_history is keyed
// (tenant_id, workflow_id, step) on all three dialects), cached per tenant for a
// TTL, coalesced so concurrent misses issue one query, run on a detached context
// with its own deadline so a client that gives up does not discard a scan, capped
// at historyMeasureSlots concurrent measurements per process so the shared plugin
// pool is not drained, and backed off after a failed query so a tenant whose scan
// always times out does not occupy a slot continuously.
//
// A start waits for a measurement for at most historyRequestWait (45 s), not for
// the measurement's own timeout, so that its reply is written before the API
// server's write timeout (60 s by default) drops it. When the wait runs out the
// start is refused with 503 and a Retry-After, and the scan carries on and caches
// its result for the retry. A panic in a measurement is recovered inside it and
// counts as a failed one.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/cleat-team/cleat/plugin"
)

const (
	keyHistoryCeiling        = "tenant_history_bytes_ceiling"
	keyHistoryCacheSeconds   = "tenant_history_bytes_cache_seconds"
	keyHistoryMeasureTimeout = "tenant_history_bytes_measure_timeout_seconds"

	// defaultHistoryBytesCeiling is 10 GiB. A choice, not a measurement of real
	// tenants.
	defaultHistoryBytesCeiling int64 = 10 << 30

	// The cache and timeout defaults come from a rule fixed BEFORE the scans were
	// timed: timeout = max(30 s, ceil(3 x t)) and TTL = min(600 s, max(60 s, ceil(20 x t)))
	// where t is the time to scan a tenant AT the default ceiling, extrapolated from
	// two timed sizes (100,000 and 300,000 rows of about 1 KB). Measured on a
	// 2026-12-31 development host: PostgreSQL 16 13.4 s, MySQL 8.4 29.6 s (a
	// linear fit; the second size ran 3.8x the first, so this is a floor), SQL Server
	// 2022 127.9 s (an amd64 image EMULATED on arm64, so an upper bound of unknown
	// looseness; UNMEASURED natively). The rule also says that a t above 30 s means
	// the design is reopened. The review of that PR found the first answer, which
	// took PostgreSQL's and MySQL's t for every dialect, put SQL Server's timeout
	// (89 s) below the time to scan a tenant at about 70% of the ceiling, so every
	// start for that tenant was a 503 well under the ceiling. The defaults are
	// therefore PER DIALECT: SQL Server takes its own t (timeout 384 s, TTL 600 s,
	// the cap), the others take t = 29.6 s (timeout 89 s, TTL 592 s). A scan longer
	// than the timeout is still refused (503) until the operator raises it. Whether
	// these defaults are accepted is an owner decision; a native SQL Server timing
	// is the open item. Re-measure before changing any of these numbers.
	defaultHistoryCacheSeconds          int64 = 592
	defaultHistoryMeasureTimeoutSeconds int64 = 89

	// The SQL Server pair, from t = 127.9 s: max(30, ceil(3 x 127.9)) and
	// min(600, max(60, ceil(20 x 127.9))).
	defaultHistoryCacheSecondsMSSQL          int64 = 600
	defaultHistoryMeasureTimeoutSecondsMSSQL int64 = 384

	// historyMeasureSlots caps concurrent measurements per process. Each holds a
	// pooled connection for its run, and --max-plugin-connections defaults to 10
	// across ALL plugins, so 2 leaves 8 for quotaFor, usage, webhook ingest and the
	// rest.
	historyMeasureSlots = 2

	// historyRequestWait bounds how long ONE start request waits for a
	// measurement it is not allowed to skip. It is chosen, not measured: 15 s
	// under the worker's default 60 s --http-write-timeout (cmd/cleat-worker),
	// which does not cancel a handler, it only makes the reply fail to send. A
	// start that waited the whole measurement timeout (89 s, 384 s on SQL Server)
	// would, for a scan between 60 s and that timeout, run to completion and then
	// lose its 201 or its 429/503, and a client that retried the dropped
	// connection would start the workflow twice. The scan itself is not cut
	// short: it runs on a detached context and caches its result, so the retry
	// after the 503 below finds it. An operator who LOWERS --http-write-timeout
	// under this value gets the old behaviour back for the difference.
	historyRequestWait = 45 * time.Second

	// maxStaleMultiple and maxStaleCap bound how long an old sample is still served
	// (while one background refresh runs). 5x the TTL, but never more than
	// maxStaleCap unless the TTL itself is longer: an operator's long TTL does not
	// stretch the overshoot window to 5x.
	maxStaleMultiple = 5
	maxStaleCap      = 3000 * time.Second
)

// historyState is the history ceiling's configuration and measurement state. The
// zero value is off.
type historyState struct {
	on       bool          // Init ran
	ceiling  int64         // default ceiling in bytes; 0 = none
	explicit bool          // the ceiling key was set in the config
	ttl      time.Duration // how long a sample is fresh
	timeout  time.Duration // deadline of one measurement
	wait     time.Duration // how long one request waits for it; 0 means historyRequestWait

	// nowFn is the clock; nil means time.Now. A field so a test can move time.
	nowFn func() time.Time

	mu      sync.Mutex
	entries map[uuid.UUID]*historyEntry
	group   singleflight.Group
	slots   chan struct{}
}

// historyEntry is one tenant's last sample and last failure.
type historyEntry struct {
	bytes      int64
	at         time.Time
	has        bool
	failedAt   time.Time
	failed     bool
	refreshing bool
}

// historyDefaults returns the dialect's default cache and timeout seconds.
func historyDefaults(d plugin.Dialect) (cacheSeconds, timeoutSeconds int64) {
	if d == plugin.DialectMSSQL {
		return defaultHistoryCacheSecondsMSSQL, defaultHistoryMeasureTimeoutSecondsMSSQL
	}
	return defaultHistoryCacheSeconds, defaultHistoryMeasureTimeoutSeconds
}

func (h *historyState) init() {
	h.entries = map[uuid.UUID]*historyEntry{}
	h.slots = make(chan struct{}, historyMeasureSlots)
}

func (h *historyState) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

func (h *historyState) maxStale() time.Duration {
	m := maxStaleMultiple * h.ttl
	if m > maxStaleCap {
		m = maxStaleCap
	}
	if m < h.ttl {
		m = h.ttl
	}
	return m
}

// backoff is how long a tenant issues no query after one failed.
func (h *historyState) backoff() time.Duration {
	if b := 2 * h.timeout; b > h.ttl {
		return b
	}
	return h.ttl
}

// entry returns the tenant's entry, creating it. mu must be held.
func (h *historyState) entry(tid uuid.UUID) *historyEntry {
	e := h.entries[tid]
	if e == nil {
		e = &historyEntry{}
		h.entries[tid] = e
	}
	return e
}

// requestWait is how long a start waits for a measurement before answering 503.
func (h *historyState) requestWait() time.Duration {
	if h.wait > 0 {
		return h.wait
	}
	return historyRequestWait
}

var (
	errHistoryBackoff = errors.New("a recent measurement of this tenant failed; not trying again yet")
	// errHistoryPending is the request's wait running out while the measurement
	// carries on, not a failed measurement: nothing is backed off.
	errHistoryPending = errors.New("the measurement is still running; this request stopped waiting for it")
	errHistoryNoSlot  = errors.New("no measurement slot became free before the deadline")
)

// historyColumns are the twelve payload columns counted from event_history.
var historyColumns = []string{
	"request", "response", "error", "signal_payload", "child_input", "new_input",
	"plugin_input", "plugin_output", "plugin_error", "promise_result", "promise_error", "payload",
}

// historyBytesSQL is the measurement, ONE statement per dialect, never a scan in
// Go. The outer COALESCE(SUM(...), 0) is required: SUM over zero rows is NULL,
// which fails an int64 scan and would refuse a new tenant. The CAST fixes the scan
// type (PostgreSQL's SUM(bigint) is numeric). Each placeholder is numbered once in
// the order it appears, because MySQL binds ? by appearance.
var historyBytesSQL = plugin.Query{
	Default: `SELECT CAST(COALESCE((SELECT SUM(` + sumTerms(func(c string) string {
		if c == "payload" {
			return "COALESCE(octet_length(payload::text), 0)::bigint"
		}
		return "COALESCE(octet_length(" + c + "), 0)::bigint"
	}) + `) FROM event_history WHERE tenant_id = $1), 0)
	+ COALESCE((SELECT SUM(octet_length(compaction_state::text)) FROM workflow_payloads
		WHERE tenant_id = $2 AND id IN (SELECT DISTINCT workflow_id FROM event_history WHERE tenant_id = $3)), 0) AS BIGINT)`,
	MySQL: `SELECT CAST(COALESCE((SELECT SUM(` + sumTerms(func(c string) string {
		return "COALESCE(LENGTH(" + c + "), 0)"
	}) + `) FROM event_history WHERE tenant_id = $1), 0)
	+ COALESCE((SELECT SUM(LENGTH(CAST(compaction_state AS CHAR))) FROM workflow_instances WHERE tenant_id = $2), 0) AS SIGNED)`,
	MSSQL: `SELECT CAST(COALESCE((SELECT SUM(` + sumTerms(func(c string) string {
		return "CAST(COALESCE(DATALENGTH(" + c + "), 0) AS BIGINT)"
	}) + `) FROM event_history WHERE tenant_id = $1), 0)
	+ COALESCE((SELECT SUM(CAST(DATALENGTH(compaction_state) AS BIGINT)) FROM workflow_instances WHERE tenant_id = $2), 0) AS BIGINT)`,
}

func sumTerms(term func(col string) string) string {
	parts := make([]string, len(historyColumns))
	for i, c := range historyColumns {
		parts[i] = term(c)
	}
	return strings.Join(parts, " + ")
}

// historyBytes measures one tenant's stored history now, with no cache.
func (p *Plugin) historyBytes(ctx context.Context, tid uuid.UUID) (int64, error) {
	args := []any{tid, tid}
	if p.dialect != plugin.DialectMySQL && p.dialect != plugin.DialectMSSQL {
		args = append(args, tid) // PostgreSQL's compaction term reads the tenant twice
	}
	var n int64
	if err := plugin.ScanRow(p.db.QueryRow(ctx, historyBytesSQL.For(p.dialect), args...), &n); err != nil {
		return 0, err
	}
	return n, nil
}

// sampleHistory returns the tenant's history size from the cache or, when it has
// to, by measuring. See the file comment for the lifecycle.
func (p *Plugin) sampleHistory(ctx context.Context, tid uuid.UUID) (int64, error) {
	h := &p.history
	key := tid.String()
	base := context.WithoutCancel(ctx) // the scan outlives this request

	h.mu.Lock()
	now := h.now()
	e := h.entry(tid)
	inBackoff := e.failed && now.Sub(e.failedAt) < h.backoff()
	if e.has {
		age := now.Sub(e.at)
		if age < h.ttl {
			b := e.bytes
			h.mu.Unlock()
			return b, nil
		}
		if age < h.maxStale() {
			b := e.bytes
			if !e.refreshing && !inBackoff && len(h.slots) < cap(h.slots) {
				e.refreshing = true
				// plugin.RecoverGoroutine, not a bare go func: an unrecovered
				// panic here kills the worker PROCESS and every in-flight
				// workflow (cleat#1769). The flag is cleared in a defer so a
				// recovered panic does not leave this tenant refreshing forever.
				go func() {
					plugin.RecoverGoroutine("tenant-quota", nil, func() {
						defer func() {
							h.mu.Lock()
							e.refreshing = false
							h.mu.Unlock()
						}()
						_, _, _ = h.group.Do(key, func() (any, error) { return p.measureHistory(base, tid) })
					})
				}()
			}
			h.mu.Unlock()
			return b, nil
		}
	}
	if inBackoff {
		h.mu.Unlock()
		return 0, errHistoryBackoff
	}
	h.mu.Unlock()

	ch := h.group.DoChan(key, func() (any, error) { return p.measureHistory(base, tid) })
	timer := time.NewTimer(h.requestWait())
	defer timer.Stop()
	select {
	case res := <-ch:
		if res.Err != nil {
			return 0, res.Err
		}
		return res.Val.(int64), nil
	case <-timer.C:
		return 0, errHistoryPending
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// measureHistory runs one measurement under a slot and its own deadline, and
// records the outcome. The backoff starts only when a query actually ran and
// failed: giving up while waiting for a slot issued no query.
//
// A panic in the measurement is recovered HERE and becomes a failed measurement
// (backoff included). It cannot be left to a recover in the caller:
// singleflight re-raises a panic on a goroutine of its own, which nothing can
// recover and which ends the process, whenever a DoChan waiter is attached to
// the flight, and the foreground path always has one (cleat#1769).
func (p *Plugin) measureHistory(base context.Context, tid uuid.UUID) (v any, err error) {
	h := &p.history
	defer func() {
		if r := recover(); r != nil {
			p.logger.Error("tenant-quota: the history measurement panicked; treating it as failed",
				"tenant_id", tid, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			h.mu.Lock()
			e := h.entry(tid)
			e.failed, e.failedAt = true, h.now()
			h.mu.Unlock()
			v, err = int64(0), fmt.Errorf("history measurement panicked: %v", r)
		}
	}()
	ctx, cancel := context.WithTimeout(base, h.timeout)
	defer cancel()
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	case <-ctx.Done():
		return int64(0), errHistoryNoSlot
	}
	n, err := p.historyBytes(ctx, tid)
	now := h.now()
	h.mu.Lock()
	e := h.entry(tid)
	if err != nil {
		e.failed, e.failedAt = true, now
	} else {
		e.bytes, e.at, e.has, e.failed = n, now, true, false
	}
	h.mu.Unlock()
	if err != nil {
		return int64(0), err
	}
	return n, nil
}

// refuseOverHistoryCeiling enforces the history ceiling for one start and reports
// whether it answered (refused) the request.
func (p *Plugin) refuseOverHistoryCeiling(w http.ResponseWriter, r *http.Request, tid uuid.UUID) bool {
	h := &p.history
	if !h.on {
		return false
	}
	ctx := r.Context()
	// Read even when the default is 0: a tenant_quota row still applies then.
	q, found, err := p.quotaFor(ctx, tid, ResourceHistoryBytes)
	if err != nil {
		if h.ceiling <= 0 {
			p.logger.WarnContext(ctx, "tenant-quota: reading the history quota failed and no default ceiling "+
				"is in effect; allowing the start",
				"tenant_id", tid, "resource", ResourceHistoryBytes, "error", err)
			return false
		}
		p.logger.ErrorContext(ctx, "tenant-quota: reading the history quota failed; refusing the start",
			"tenant_id", tid, "resource", ResourceHistoryBytes, "error", err)
		writeHistoryError(w, http.StatusServiceUnavailable,
			"tenant history quota could not be read; refusing the start")
		return true
	}
	var ceiling int64
	switch {
	case found && !q.enforce:
		return false // exempt: no measurement, no refusal
	case found:
		ceiling = q.limitCount
	case h.ceiling > 0:
		ceiling = h.ceiling
	default:
		return false
	}

	used, err := p.sampleHistory(ctx, tid)
	if errors.Is(err, errHistoryPending) {
		p.logger.WarnContext(ctx, "tenant-quota: the tenant's history is still being measured; refusing "+
			"this start so the reply is written before the write timeout. A retry finds the result.",
			"tenant_id", tid, "resource", ResourceHistoryBytes, "waited", h.requestWait())
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(h.requestWait())))
		writeHistoryError(w, http.StatusServiceUnavailable,
			"tenant history size is still being measured; retry the start shortly")
		return true
	}
	if err != nil {
		p.logger.ErrorContext(ctx, "tenant-quota: measuring the tenant's history failed; refusing the start",
			"tenant_id", tid, "resource", ResourceHistoryBytes, "error", err,
			"timeout_key", keyHistoryMeasureTimeout)
		writeHistoryError(w, http.StatusServiceUnavailable,
			"tenant history size could not be measured within "+keyHistoryMeasureTimeout+"; refusing the start")
		return true
	}
	if used >= ceiling {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprintf(w, `{"error":"tenant history bytes ceiling reached","resource":"%s","limit":%d,"used":%d}`,
			ResourceHistoryBytes, ceiling, used)
		p.logger.WarnContext(ctx, "tenant-quota: refused a start over the history ceiling",
			"tenant_id", tid, "resource", ResourceHistoryBytes, "used", used, "limit", ceiling)
		return true
	}
	return false
}

// retryAfterSeconds is the Retry-After for a start that stopped waiting: the
// time it waited, which is what the measurement has had, rounded up.
func retryAfterSeconds(d time.Duration) int {
	return int((d + time.Second - 1) / time.Second)
}

func writeHistoryError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":%q,"resource":"%s"}`, msg, ResourceHistoryBytes)
}

// isMissingRelation reports "this table is not here", by CODE and never by driver
// text: PostgreSQL 42P01 (undefined_table), SQL Server 208 (invalid object name),
// MySQL 1146 (ER_NO_SUCH_TABLE). Mirrors engine/tenant_incarnation_lock.go.
func isMissingRelation(err error) bool {
	var my *mysql.MySQLError
	var pg interface{ SQLState() string }
	var ms interface{ SQLErrorNumber() int32 }
	switch {
	case errors.As(err, &my):
		return my.Number == 1146
	case errors.As(err, &pg):
		return pg.SQLState() == "42P01"
	case errors.As(err, &ms):
		return ms.SQLErrorNumber() == 208
	}
	return false
}
