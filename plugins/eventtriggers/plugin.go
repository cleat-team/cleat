// Package eventtriggers provides event-driven workflow triggers.
// It lets workflows subscribe to domain events via HTTP API,
// evaluates filter expressions, and automatically starts workflow
// instances when matching events are published.
package eventtriggers

import (
	"context"
	"log/slog"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

var currentDialect plugin.Dialect

func init() {
	plugin.Register(plugin.PluginInfo{
		Name:        "event-triggers",
		Version:     "0.1.0",
		Description: "Event-driven workflow triggers — subscribe workflows to domain events",
		Author:      "cleat",
	}, func() plugin.Plugin { return &Plugin{} })
}

// New creates a new Plugin instance.
func New() plugin.Plugin {
	return &Plugin{}
}

// Plugin implements event-driven workflow triggers with tenant-isolated
// event subscriptions, idempotent event ingestion, and filter expressions.
type Plugin struct {
	db      plugin.PluginDB
	mux     plugin.Dispatcher
	logger  *slog.Logger
	env     *plugin.Environment
	dialect plugin.Dialect

	// Awaiter reconciler (reconcile.go): backoff is its per-worker delay table.
	//
	// The three counters this plugin kept (events retried, events dead-lettered, awaiters
	// reconciled) were atomics with a writer and no reader (cleat#3874). They are reported through
	// plugin.Environment.CountOperation now, by count below.
	backoff reconcileBackoff
}

// The operations this plugin reports through plugin.Environment.CountOperation, as the "operation"
// label of cleat_plugin_operations_total. Fixed words: never error text.
const (
	// opEventRetryDispatched is a stored event the background retry sweep dispatched to at least one workflow.
	opEventRetryDispatched = "event_retry_dispatched"
	// opEventDeadLettered is an event the retry sweep gave up on.
	opEventDeadLettered = "event_dead_lettered"
	// opAwaiterReconciled is a stored event the reconcile sweep delivered to a waiter nobody signalled.
	opAwaiterReconciled = "awaiter_reconciled"
)

// count reports one occurrence of op for tenantID. A plugin built without Init, or in a host that
// does not count (cleattest, the embedded runner), reports nothing.
func (p *Plugin) count(tenantID uuid.UUID, op string) {
	if p.env == nil || p.env.CountOperation == nil {
		return
	}
	p.env.CountOperation("event-triggers", tenantID.String(), op, 1)
}

// Info returns plugin metadata for discovery and documentation.
func (p *Plugin) Info() plugin.PluginInfo {
	return plugin.PluginInfo{
		Name:        "event-triggers",
		Version:     "0.1.0",
		Description: "Event-driven workflow triggers — subscribe workflows to domain events",
		Author:      "cleat",
	}
}

// Init initializes the plugin with the given environment.
func (p *Plugin) Init(ctx context.Context, env *plugin.Environment) error {
	if env.Logger != nil {
		p.logger = env.Logger
	} else {
		p.logger = slog.Default()
	}

	p.db = env.DB
	p.mux = env.Mux
	p.env = env
	p.dialect = env.Dialect
	currentDialect = env.Dialect

	p.logger.Info("event-triggers: initialized")
	return nil
}
