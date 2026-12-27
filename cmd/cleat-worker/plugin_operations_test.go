package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// cleat#3874: event-triggers kept three counters that nothing read. They are reported through
// plugin.Environment.CountOperation and become cleat_plugin_operations_total{plugin,tenant_id,operation}.
// The hook is what turns a plugin's report into that series.
func TestThePluginOperationHookFeedsTheCounter(t *testing.T) {
	old := globalWorker
	t.Cleanup(func() { globalWorker = old })
	m := newTestPrometheus()
	globalWorker = &Worker{Metrics: m}

	const tenantA, tenantB = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	hook := pluginOperationHook(m)
	hook("event-triggers", tenantA, "awaiter_reconciled", 1)
	hook("event-triggers", tenantA, "awaiter_reconciled", 1)
	hook("event-triggers", tenantB, "awaiter_reconciled", 1)
	hook("event-triggers", tenantA, "event_dead_lettered", 1)
	hook("event-triggers", tenantA, "event_retry_dispatched", 0) // nothing happened: no series

	rec := httptest.NewRecorder()
	handleMetrics(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, _ := io.ReadAll(rec.Result().Body)
	var lines []string
	for _, l := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(l, "cleat_plugin_operations_total{") {
			lines = append(lines, l)
		}
	}
	find := func(tenant, op string) string {
		for _, l := range lines {
			if strings.Contains(l, `plugin="event-triggers"`) && strings.Contains(l, `tenant_id="`+tenant+`"`) &&
				strings.Contains(l, `operation="`+op+`"`) {
				return l
			}
		}
		return ""
	}
	// Two tenants, the same operation: two series. This is cleat#1097's defect inverted -- one
	// tenant's count must not be the other's.
	if l := find(tenantA, "awaiter_reconciled"); !strings.HasSuffix(l, " 2") {
		t.Errorf("tenant A awaiter_reconciled line = %q, want a total of 2\nall lines: %v", l, lines)
	}
	if l := find(tenantB, "awaiter_reconciled"); !strings.HasSuffix(l, " 1") {
		t.Errorf("tenant B awaiter_reconciled line = %q, want a total of 1\nall lines: %v", l, lines)
	}
	if l := find(tenantA, "event_dead_lettered"); !strings.HasSuffix(l, " 1") {
		t.Errorf("tenant A event_dead_lettered line = %q, want a total of 1", l)
	}
	if l := find(tenantA, "event_retry_dispatched"); l != "" {
		t.Errorf("a count of 0 created a series: %q", l)
	}
	pluginOperationHook(nil)("event-triggers", tenantA, "awaiter_reconciled", 1) // no metrics: must not panic
}

// THE HOOK IS WIRED TO NOTHING UNLESS main() SETS IT, and a counter with a feeder in a test and none
// in production reads as done (the shape of cleat#1673). This reads main.go and requires the
// plugin.Environment literal to set CountOperation from pluginOperationHook.
func TestTheWorkerSetsCountOperationOnThePluginEnvironment(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	found, wired := false, false
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if sel, ok := lit.Type.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Environment" {
			return true
		}
		found = true
		for _, el := range lit.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "CountOperation" {
				if call, ok := kv.Value.(*ast.CallExpr); ok {
					if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "pluginOperationHook" {
						wired = true
					}
				}
			}
		}
		return true
	})
	if !found {
		t.Fatal("main.go has no plugin.Environment literal, so this test measures nothing")
	}
	if !wired {
		t.Error("main.go's plugin.Environment does not set CountOperation from pluginOperationHook: every " +
			"operation a plugin reports would be dropped")
	}
}
