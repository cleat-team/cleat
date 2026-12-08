package wasm

import (
	"go/token"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/internal/analyzer"
	"github.com/cleat-team/cleat/internal/callgraph"
	"github.com/cleat-team/cleat/internal/closure"
)

// cleat#4526. The build used to learn only THAT a workflow makes plugin calls, never which plugin, so the
// deploy-time dependency check had nothing to check. These fixtures (testdata/plugindeps/*) call plugins every
// way the build must read, and every way it must admit it cannot.

func pluginUsage(t *testing.T, fixture string) *UsageInfo {
	t.Helper()
	pkg := "github.com/cleat-team/cleat/testdata/plugindeps/" + fixture
	result, err := analyzer.LoadPackages(pkg, token.NewFileSet())
	if err != nil {
		t.Fatalf("LoadPackages(%s): %v", pkg, err)
	}
	cg, err := callgraph.Build(result)
	if err != nil {
		t.Fatalf("callgraph.Build: %v", err)
	}
	return AnalyzeUsage(result, closure.Compute(result, cg))
}

func pluginNames(u *UsageInfo) string {
	var names []string
	for n := range u.Plugins {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func unresolvedCalls(u *UsageInfo) string {
	var out []string
	seen := map[string]bool{}
	for _, x := range u.UnresolvedPlugins {
		if !seen[x.Call] {
			seen[x.Call] = true
			out = append(out, x.Call)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func TestPluginNamesAreReadFromTheBuild(t *testing.T) {
	for _, c := range []struct {
		fixture string
		names   string // sorted, comma-joined
		unknown string // sorted calls of the unresolved sites
	}{
		{"literal", "audit-log,notifications", ""},
		{"constname", "audit-log", ""},
		{"typedclient", "audit-log,email-notify,notifications,typed-helper", ""},
		{"helperpkg", "helper-plugin", "github.com/cleat-team/cleat/testdata/plugindeps/helperpkg/helper.NotifyNamed"},
		{"localvar", "local-single,own-package", "c.Call,f.Call"},
		{"nonliteral", "audit-log", "h.PluginCall,h.PluginCallStreaming"},
		{"waitfor", "webhook-ingest", "h.WaitForEvent"},
		// A method value names nothing the build can read.
		{"methodvalue", "", "h.PluginCall"},
	} {
		t.Run(c.fixture, func(t *testing.T) {
			u := pluginUsage(t, c.fixture)
			if got := pluginNames(u); got != c.names {
				t.Errorf("plugin names = %q, want %q", got, c.names)
			}
			if got := unresolvedCalls(u); got != c.unknown {
				t.Errorf("unresolved calls = %q, want %q (sites: %+v)", got, c.unknown, u.UnresolvedPlugins)
			}
		})
	}
}
