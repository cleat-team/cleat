package main

import (
	"context"

	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// pluginOperationHook is what plugin.Environment.CountOperation is set to (cleat#3874). A plugin
// reports each operation an operator wants counted here, and it becomes
// cleat_plugin_operations_total{plugin,tenant_id,operation}. event-triggers' retry, dead-letter and
// reconcile counters were atomics nothing read; this is their reader.
//
// The context is Background, not the worker's, for the reason pluginEventsLostHook gives: a count
// taken during shutdown is still a count. A nil Metrics reports nothing.
func pluginOperationHook(m *prometheus.Metrics) func(pluginName, tenantID, operation string, n int64) {
	return func(pluginName, tenantID, operation string, n int64) {
		if m == nil {
			return
		}
		m.RecordPluginOperation(context.Background(), pluginName, tenantID, operation, n)
	}
}
