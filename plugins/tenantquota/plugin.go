// Package tenantquota bounds how much a tenant CONSUMES, as opposed to how
// long any one invocation may run.
//
// cleat#1569. tenant_settings holds four per-tenant ceilings and all four are
// durations: guest execution time, wall clock for one invocation, host retry
// backoff, and whole-execution wall clock. Each is stateless -- min(tenant,
// operator) evaluated at execution time -- and none of them can express "this
// plan includes 10,000 runs a month", which is the unit every product built on
// cleat actually sells.
//
// # Why a plugin rather than core
//
// The enforcement point is an HTTP request, and plugin middleware already
// wraps it. cmd/cleat-worker/main.go registers the CORE route table on the
// plugin mux (`mux := plugMux`, then `registerRoutes(mux, api)`) and serves
// `plugHandler`, which is that mux wrapped in every plugin's Middleware. So a
// plugin sees POST /api/workflows/:name/start exactly as it sees its own
// routes.
//
// That is easy to read the other way -- `plugHandler = p.Middleware(plugHandler)`
// looks like it wraps only plugin routes -- and reading it that way is what
// makes this look like a core change needing migrations on three dialects and
// store methods per dialect. It is not.
//
// # What it deliberately does not do
//
// Not a rate limiter. plugins/ratelimiter bounds requests per second with the
// same bucketed-counter shape; this bounds consumption over a window orders of
// magnitude longer, with a write rate low enough that contention is not the
// design problem it is there.
package tenantquota

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/cleat-team/cleat/plugin"
)

// ResourceWorkflowStarts is the first metered resource, and the only one that is
// COUNTED over a window. ResourceHistoryBytes (cleat#5299) is the second and is
// MEASURED, not counted; see history.go.
//
// Chosen because it is the only candidate that needs no new reporting from
// anything else: a start is already an HTTP request this plugin can see. Token
// and spend quotas need the llm plugin to report usage per call, which it does
// not do today, so those are a second change with a dependency rather than the
// first one.
const ResourceWorkflowStarts = "workflow_starts"

// ResourceHistoryBytes is the tenant_quota resource that overrides the history
// ceiling for one tenant. limit_count is a number of BYTES; window_seconds is
// ignored (the column is NOT NULL and CHECK > 0, so a row still carries one).
const ResourceHistoryBytes = "history_bytes"

func init() {
	plugin.Register(plugin.PluginInfo{
		Name:        "tenant-quota",
		Version:     "0.1.0",
		Description: "Per-tenant consumption quotas over a rolling window",
		Author:      "cleat",
	}, func() plugin.Plugin {
		return &Plugin{}
	})
}

// New creates a new Plugin instance.
func New() plugin.Plugin { return &Plugin{} }

// Plugin counts what a tenant consumes and, where a quota says so, refuses
// further consumption.
type Plugin struct {
	db      plugin.PluginDB
	logger  *slog.Logger
	dialect plugin.Dialect

	// history is the stored-history-bytes ceiling's state (cleat#5299). Its zero
	// value is "off", which is what a Plugin built as a struct literal in a test
	// has: only Init turns it on.
	history historyState
}

// Info returns plugin metadata for discovery and documentation.
func (p *Plugin) Info() plugin.PluginInfo {
	return plugin.PluginInfo{
		Name:        "tenant-quota",
		Version:     "0.1.0",
		Description: "Per-tenant consumption quotas over a rolling window",
		Author:      "cleat",
	}
}

// Init wires the plugin to its database and logger and reads its configuration.
//
// NO MODE, AND ONLY THE HISTORY KEYS ARE CONFIG. ratelimiter has a memory mode and
// a db mode, and cleat#1581 is the cost of that choice: an unrecognised mode
// silently selected per-process limiting, which is the outcome configuring the
// field was meant to prevent. A quota is meaningless per-process -- N workers
// would each grant the full allowance -- so there is no in-memory variant to
// select wrongly. The keys below tune the stored-history ceiling (history.go);
// none of them selects a mode, and a malformed value stops the worker
// (plugin.ErrFatalMisconfiguration) rather than falling back to a default.
//
// A missing database is refused rather than degraded, for the same reason
// #1588 gives about a cluster-wide limit that cannot be honoured: starting
// without one would leave every quota silently unenforced while the operator's
// configuration said otherwise.
func (p *Plugin) Init(ctx context.Context, env *plugin.Environment) error {
	if env.Logger != nil {
		p.logger = env.Logger
	} else {
		p.logger = slog.Default()
	}
	p.db = env.DB
	p.dialect = env.Dialect

	if p.db == nil {
		return errNoDatabase
	}
	if err := p.initHistory(ctx, env.Config); err != nil {
		return err
	}
	p.logger.Info("tenant-quota: initialized")
	return nil
}

// pluginConfig is the part of --plugin-config this plugin reads. Every key is a
// pointer so that absent and 0 differ.
type pluginConfig struct {
	HistoryBytesCeiling          *int64 `json:"tenant_history_bytes_ceiling"`
	HistoryCacheSeconds          *int64 `json:"tenant_history_bytes_cache_seconds"`
	HistoryMeasureTimeoutSeconds *int64 `json:"tenant_history_bytes_measure_timeout_seconds"`
}

// maxHistorySeconds bounds the two seconds keys. 86400 is a day, and it is far
// below the ~9.2e9 seconds at which a time.Duration overflows.
const maxHistorySeconds = 86400

// initHistory resolves the history keys and probes for the table they measure.
func (p *Plugin) initHistory(ctx context.Context, raw []byte) error {
	var c pluginConfig
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &c); err != nil {
			return fmt.Errorf("tenant-quota: invalid config: %v: %w", err, plugin.ErrFatalMisconfiguration)
		}
	}
	h := &p.history
	h.ceiling = defaultHistoryBytesCeiling
	if c.HistoryBytesCeiling != nil {
		if *c.HistoryBytesCeiling < 0 {
			return fmt.Errorf("tenant-quota: %s is %d, want 0 (no default ceiling) or more: %w",
				keyHistoryCeiling, *c.HistoryBytesCeiling, plugin.ErrFatalMisconfiguration)
		}
		h.ceiling = *c.HistoryBytesCeiling
		h.explicit = true
	}
	defTTL, defTimeout := historyDefaults(p.dialect)
	ttl, err := secondsKey(keyHistoryCacheSeconds, c.HistoryCacheSeconds, defTTL, 0)
	if err != nil {
		return err
	}
	timeout, err := secondsKey(keyHistoryMeasureTimeout, c.HistoryMeasureTimeoutSeconds, defTimeout, 1)
	if err != nil {
		return err
	}
	h.ttl, h.timeout = ttl, timeout
	h.init()
	if h.ceiling > 0 {
		if err := p.probeHistoryTable(ctx); err != nil {
			return err
		}
	}
	h.on = true
	return nil
}

// secondsKey resolves one seconds key: absent -> def, else min..maxHistorySeconds.
func secondsKey(key string, v *int64, def int64, min int64) (time.Duration, error) {
	n := def
	if v != nil {
		n = *v
		if n < min || n > maxHistorySeconds {
			return 0, fmt.Errorf("tenant-quota: %s is %d, want %d to %d: %w",
				key, n, min, maxHistorySeconds, plugin.ErrFatalMisconfiguration)
		}
	}
	return time.Duration(n) * time.Second, nil
}

// probeHistoryTable checks, once at Init, that the table the history ceiling
// measures exists in the plugin database, and classifies the answer:
//
//   - a missing relation with the ceiling key set EXPLICITLY is fatal: the operator
//     asked for a ceiling this deployment cannot measure;
//   - a missing relation with the DEFAULT turns the default ceiling off for this
//     process, loudly. --plugin-db makes the plugin pool a distinct database that
//     has no event_history, and every existing such boot has no plugin config; a
//     fatal default would break them on upgrade. A tenant_quota history_bytes row
//     still applies and, being unmeasurable, refuses with 503;
//   - any other error leaves the ceiling ON (a start then fails closed) and warns.
//
// It returns nil for the last two: a non-fatal Init error drops the whole
// middleware, start-rate quota included.
func (p *Plugin) probeHistoryTable(ctx context.Context) error {
	var n int64
	err := plugin.ScanRow(p.db.QueryRow(ctx, `SELECT COUNT(*) FROM event_history WHERE 1 = 0`), &n)
	if err == nil {
		return nil
	}
	if isMissingRelation(err) {
		if p.history.explicit {
			return fmt.Errorf("tenant-quota: %s is set but this plugin database has no event_history table "+
				"(a --plugin-db database does not): %v: %w",
				keyHistoryCeiling, err, plugin.ErrFatalMisconfiguration)
		}
		p.history.ceiling = 0
		p.logger.Error("tenant-quota: the default stored-history ceiling is OFF for this process: "+
			"the plugin database has no event_history table (--plugin-db?). A tenant_quota history_bytes "+
			"row still applies and refuses starts it cannot measure. Set "+keyHistoryCeiling+" to 0 to silence this.",
			"error", err)
		return nil
	}
	p.logger.Warn("tenant-quota: could not probe event_history; the history ceiling stays on and "+
		"starts fail closed until it can be measured", "error", err)
	return nil
}
