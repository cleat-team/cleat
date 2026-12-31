package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/plugin"
)

// fakeListPlugin is a minimal Plugin so the test can put a name into the
// registry that no production package uses.
type fakeListPlugin struct{ name string }

func (f *fakeListPlugin) Info() plugin.PluginInfo {
	return plugin.PluginInfo{Name: f.name, Version: "9.9.9", Description: "registered by list_plugins_test"}
}
func (f *fakeListPlugin) Init(context.Context, *plugin.Environment) error { return nil }

// TestListPluginsReportsTheRegistryAndNotAConstant is written against the
// failure mode this flag exists to prevent: a diagnostic that prints something
// plausible without consulting the thing it claims to report.
//
// It therefore asserts in both directions, per CLAUDE.md -- a name that IS
// registered must appear (known-positive), and a name that is NOT registered
// must not (negative control). A function returning a hardcoded list passes the
// first and fails the second; a function returning an empty list fails the
// first. Neither alone is sufficient.
func TestListPluginsReportsTheRegistryAndNotAConstant(t *testing.T) {
	const registered = "zz-list-plugins-test-fixture"
	const neverRegistered = "zz-this-plugin-does-not-exist"

	plugin.Register(plugin.PluginInfo{
		Name:        registered,
		Version:     "9.9.9",
		Description: "registered by list_plugins_test",
	}, func() plugin.Plugin { return &fakeListPlugin{name: registered} })

	var buf bytes.Buffer
	if code := runListPlugins(&buf); code != 0 {
		t.Fatalf("runListPlugins returned %d, want 0; output:\n%s", code, buf.String())
	}
	out := buf.String()

	if !strings.Contains(out, registered) {
		t.Errorf("a plugin registered moments ago is missing from the output -- this "+
			"function is not reading the registry.\ngot:\n%s", out)
	}
	if strings.Contains(out, neverRegistered) {
		t.Errorf("output names %q, which was never registered -- the function is "+
			"printing something other than the registry.\ngot:\n%s", neverRegistered, out)
	}
}

// TestListPluginsReportsTheBinarysActualImportBlock asserts the product fact
// that IMPROVEMENT-PLAN.md 3.315 recorded: a plugin appears here only if
// cmd/cleat-worker/main.go blank-imports it.
//
// It deliberately does NOT assert a count. The count is a product decision that
// changes as plugins are wired in -- and it did: 3.315 found one plugin linked,
// every bundled plugin except pgvector was linked after that, and pgvector joined
// in cleat#3890.
//
// pgvector was the negative control until then, and a real one: its migration
// created an `embedding vector(1536)` column and plugin.RunMigrations is FATAL at
// boot, so linking it would have stopped cleat-worker starting on any PostgreSQL
// without the vector extension. It is a positive case now that the migrations
// are extension-free; a plugin that is NOT linked has to be named here instead
// if a new negative control is wanted.
func TestListPluginsReportsTheBinarysActualImportBlock(t *testing.T) {
	var buf bytes.Buffer
	runListPlugins(&buf)
	out := buf.String()

	// Linked, and each was reachable from nothing before 3.315 was acted on
	// (pgvector, from cleat#3890).
	for _, name := range []string{"llm", "event-triggers", "eventstore", "webhook-ingest", "kafka-connect", "pgvector"} {
		if !strings.Contains(out, name) {
			t.Errorf("%s is blank-imported by main.go but is not listed:\n%s", name, out)
		}
	}
	// Negative control: a name nothing links must not appear, or the loop above
	// would pass for any output that happens to be long enough.
	if strings.Contains(out, "zz-nonexistent-plugin") {
		t.Errorf("a plugin nothing links is listed:\n%s", out)
	}
}
