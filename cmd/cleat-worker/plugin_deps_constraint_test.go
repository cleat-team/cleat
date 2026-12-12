package main

import (
	"reflect"
	"strings"
	"testing"
)

// cleat#1260: this check compared a workflow's plugin CONSTRAINT to the
// worker's VERSION with `!=`, so every constraint form the documentation shows
// permanently failed a workflow on a worker that satisfied it.
//
// EVERY FORM IS ASSERTED, including the ones that already worked and the ones
// that must still be refused. The bug was that the accepted set was far too
// small; a fix that makes it too large is the obvious way to overshoot, and a
// table with only the previously-failing rows could not tell the two apart.
func TestEveryDocumentedConstraintFormIsHonoured(t *testing.T) {
	worker := map[string]string{"llm": "1.3.0", "blobstore": "2.0.0"}

	cases := []struct {
		dep    map[string]string
		wantOK bool
		why    string
	}{
		// The documented example from cleat/version.go. Both forms failed.
		{map[string]string{"llm": ">=1.2.0"}, true, "the documented example; 1.3.0 satisfies it"},
		{map[string]string{"blobstore": "~2.0.0"}, true, "the documented example; 2.0.0 satisfies it"},

		{map[string]string{"llm": "^1.0.0"}, true, "caret: 1.3.0 is in [1.0.0, 2.0.0)"},
		{map[string]string{"llm": "~1.3.0"}, true, "tilde: 1.3.0 is in [1.3.0, 1.4.0)"},
		{map[string]string{"llm": "=1.3.0"}, true, "explicit exact, matching"},
		{map[string]string{"llm": "1.3.0"}, true, "bare exact, matching -- the one form that always worked"},
		{map[string]string{"llm": ""}, true, "no constraint means any installed version"},
		{map[string]string{"llm": "*"}, true, "explicit wildcard"},

		// Still refused. A constraint the worker genuinely does not satisfy
		// must keep failing, or the repair has replaced one wrong answer with
		// another.
		{map[string]string{"llm": ">=2.0.0"}, false, "1.3.0 does not satisfy >=2.0.0"},
		{map[string]string{"llm": "^2.0.0"}, false, "1.3.0 is not in [2.0.0, 3.0.0)"},
		{map[string]string{"llm": "~1.2.0"}, false, "1.3.0 is not in [1.2.0, 1.3.0)"},
		{map[string]string{"llm": "1.2.0"}, false, "a bare exact that does not match"},
		{map[string]string{"llm": "=1.2.0"}, false, "an explicit exact that does not match"},
		{map[string]string{"absent": "*"}, false, "a plugin the worker does not have, whatever the constraint"},
	}

	for _, tc := range cases {
		var name, constraint string
		for k, v := range tc.dep {
			name, constraint = k, v
		}
		problems := pluginDepProblems(worker, tc.dep)
		gotOK := len(problems) == 0
		if gotOK != tc.wantOK {
			verdict := "accepted"
			if !gotOK {
				verdict = "rejected: " + strings.Join(problems, "; ")
			}
			t.Errorf("worker has %s=%s, workflow declares %q -> %s, want ok=%v\n  %s",
				name, worker[name], constraint, verdict, tc.wantOK, tc.why)
		}
	}
}

// The missing-plugin arm is separate from the version arm, and it must not have
// been widened by the repair: a workflow naming a plugin the worker has not
// loaded fails regardless of how permissive its constraint is. An "any version"
// constraint is the case most likely to slip through a change that treats the
// wildcard as "skip the check".
func TestAWildcardDoesNotExcuseAMissingPlugin(t *testing.T) {
	problems := pluginDepProblems(map[string]string{"llm": "1.3.0"}, map[string]string{"blobstore": "*"})
	if len(problems) == 0 {
		t.Fatal("a wildcard constraint accepted a plugin the worker does not have; " +
			"the wildcard means any installed VERSION, not any plugin")
	}
}

// cleat#4857: the error a run ends with at the plugin_check bound names EVERY unmet dependency. the check used to return the first
// problem it met, and map iteration order is random, so which plugin it named varied between runs and the others were not named at all.
func TestEveryUnmetPluginDependencyIsNamedInNameOrder(t *testing.T) {
	worker := map[string]string{"llm": "1.0.0"}
	deps := map[string]string{
		"zeta-missing":  "*",
		"alpha-missing": ">=1.0.0",
		"llm":           ">=2.0.0", // installed, but too old: a mismatch, not a missing plugin
		"present-ok":    "",
	}
	worker["present-ok"] = "1.0.0"

	first := pluginDepProblems(worker, deps)
	if len(first) != 3 {
		t.Fatalf("got %d problems %q, want 3 (two missing plugins and one version mismatch)", len(first), first)
	}
	// Plugin-name order: alpha-missing, llm, zeta-missing.
	for i, want := range []string{`missing plugin: workflow requires plugin "alpha-missing"`, `plugin version mismatch: workflow requires plugin "llm"`, `missing plugin: workflow requires plugin "zeta-missing"`} {
		if !strings.HasPrefix(first[i], want) {
			t.Errorf("problem %d = %q, want it to start %q", i, first[i], want)
		}
	}
	// The same on every call, which a map walk is not.
	for i := 0; i < 20; i++ {
		if got := pluginDepProblems(worker, deps); !reflect.DeepEqual(got, first) {
			t.Fatalf("call %d returned %q, the first returned %q: the order depends on map iteration", i, got, first)
		}
	}
	if joined := strings.Join(first, "; "); !strings.Contains(joined, "alpha-missing") || !strings.Contains(joined, "zeta-missing") {
		t.Errorf("the joined problems = %q, want both missing plugins named", joined)
	}
	if got := pluginDepProblems(worker, map[string]string{"llm": "<2.0.0"}); len(got) != 0 {
		t.Errorf("a satisfied dependency reported %q", got)
	}
}
