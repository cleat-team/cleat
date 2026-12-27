package eventtriggers

import "sync"

// operationLog records what a plugin reports through plugin.Environment.CountOperation
// (cleat#3874), which is what the worker turns into cleat_plugin_operations_total. A test that
// asserts on it asserts on the same call the worker receives, so a counter that is incremented
// and never reported fails here instead of reading as done.
type operationLog struct {
	mu  sync.Mutex
	got []operationCount
}

type operationCount struct {
	plugin, tenant, operation string
	n                         int64
}

func (l *operationLog) count(pluginName, tenantID, operation string, n int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.got = append(l.got, operationCount{pluginName, tenantID, operation, n})
}

func (l *operationLog) all() []operationCount {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]operationCount(nil), l.got...)
}
