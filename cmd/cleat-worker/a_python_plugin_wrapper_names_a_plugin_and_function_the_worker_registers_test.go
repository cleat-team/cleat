package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/plugin"
)

// cleat#3789: the typed plugin wrappers in the Python, Java and (then)
// AssemblyScript SDKs (`Plugins.await_webhook` and its siblings) name a plugin and a function
// by string, and nothing checked those strings against the worker.
//
// `Plugins.await_webhook` called "webhookingest"; the worker registers
// "webhook-ingest". The call built, deployed and ran, and failed inside the
// guest with `plugin function webhookingest/await_webhook not registered`,
// after the workflow had already slept and taken a signal. Counting every
// wrapper call against the registry then showed it was not one typo: the
// plugin names had been written with the hyphens dropped.
//
// This reads the registry the worker itself builds (plugin.Discover plus each
// plugin's RegisterHostFunctions, recorded rather than run), so a plugin added,
// renamed or unlinked changes the answer without anyone editing this file.
//
// cleat#4518 adds the census's second direction, per SDK. The forward check
// asks whether every pair a wrapper names is registered; the inverse asks
// whether every registered pair a wrapper does not name is listed in that
// SDK's baseline file (plugin_wrapper_census_baseline_<sdk>.txt, beside this
// test). A pair with no wrapper and no baseline line fails, and so does a
// baseline line whose pair a wrapper now names or that no linked plugin
// registers, so the list can only shrink. `wrapperSource.baseline == ""`
// means that SDK has no inverse census yet.
//
// The pairs are read from the wrapper's CALL ARGUMENTS, not from its method
// name: the call argument is what reaches the worker, so it is the mapping,
// while a method name would be a second, unstated convention. (Section 9.3 of
// docs/design/workflow-callable-storage.md says "by method name"; this
// deviates deliberately and the PR records why.)

type recordingRegistry struct{ names []string }

func (r *recordingRegistry) Register(opts plugin.FuncOptions, _ plugin.PluginFunc) error {
	r.names = append(r.names, opts.Name)
	return nil
}

// RegisterStream makes the registry able to see streaming registrations.
// plugins/llm registers chat_stream only through a plugin.StreamFuncRegistry
// type assertion, so a registry with no RegisterStream makes the forward
// check below report llm/chat_stream as unregistered when it is registered.
func (r *recordingRegistry) RegisterStream(opts plugin.FuncOptions, _ plugin.PluginStreamFunc) error {
	r.names = append(r.names, opts.Name)
	return nil
}

// notLinkedOnPurpose names plugins a wrapper may call although the worker does
// not link them. A grant like this covers one thing and says why.
var notLinkedOnPurpose = map[string]string{
	"pgvector": "plugins/pgvector exists but is deliberately not imported by cmd/cleat-worker/main.go " +
		"(its migration needs the pgvector extension; see the comment there), so its wrappers can only " +
		"work on a worker built with that import added",
}

func registeredPluginFunctions(t *testing.T) map[string]map[string]bool {
	t.Helper()
	loaded, err := plugin.Discover()
	if err != nil {
		t.Fatalf("plugin.Discover: %v", err)
	}
	out := map[string]map[string]bool{}
	for _, lp := range loaded {
		name := lp.Plugin.Info().Name
		out[name] = map[string]bool{}
		hf, ok := lp.Plugin.(plugin.HasHostFunctions)
		if !ok {
			continue
		}
		rec := &recordingRegistry{}
		if err := hf.RegisterHostFunctions(rec); err != nil {
			t.Fatalf("%s: RegisterHostFunctions: %v", name, err)
		}
		for _, fn := range rec.names {
			out[name][fn] = true
		}
	}
	return out
}

// wrapperSource is one SDK's typed plugin wrappers: the file that holds them,
// every literal call shape that names a (plugin, function) pair in it, and the
// baseline the inverse census reads. READ: adding a typed SDK requires a table
// entry rather than a separate copy of the checks.
type wrapperSource struct {
	sdk      string           // "python", "rust", "java"
	file     string           // repo-root-relative
	calls    []*regexp.Regexp // each must capture the plugin then the function
	minCalls []int            // per-pattern extractor floors, same length as calls
	baseline string           // repo-root-relative; "" = no inverse census yet
}

// pluginWrapperSources are the SDK files that wrap plugin calls in typed
// methods. The Java wrapper was written beside the Python one and carries the
// same names, so the same defect: both are read. (A third, the AssemblyScript
// one, was read until cleat#4023 removed that SDK.)
//
// Python names pairs through three literal call shapes; the cleat#3789
// extractor knew only the first, which left llm/list_models and
// llm/chat_stream unchecked and would report both as inverse gaps.
// READ (design row 15 / section 9.3):
// Python, Rust and Java each have a shrink-only inverse baseline.
var pluginWrapperSources = []wrapperSource{
	{
		sdk:  "python",
		file: filepath.Join("python-sdk", "cleat_sdk", "plugins.py"),
		calls: []*regexp.Regexp{
			regexp.MustCompile(`self\._call\(\s*self\._h,\s*"([^"]+)",\s*"([^"]+)"`),
			regexp.MustCompile(`self\._h\.plugin_call\("([^"]+)",\s*"([^"]+)"`),
			regexp.MustCompile(`self\._h\.plugin_call_streaming\("([^"]+)",\s*"([^"]+)"`),
		},
		minCalls: []int{19, 3, 1},
		baseline: filepath.Join("cmd", "cleat-worker", "plugin_wrapper_census_baseline_python.txt"),
	},
	{
		sdk:      "java",
		file:     filepath.Join("crates", "cleat-java", "src", "main", "java", "cleat", "Plugins.java"),
		calls:    []*regexp.Regexp{regexp.MustCompile(`host\.pluginCall\(\s*"([^"]+)"\s*,\s*"([^"]+)"`), regexp.MustCompile(`host\.pluginCallStreaming\(\s*"([^"]+)"\s*,\s*"([^"]+)"`)},
		minCalls: []int{18, 0},
		baseline: filepath.Join("cmd", "cleat-worker", "plugin_wrapper_census_baseline_java.txt"),
	},

	{
		sdk:  "rust",
		file: filepath.Join("crates", "cleat-sdk", "src", "plugins.rs"),
		// rustfmt breaks a long receiver chain before the method, as in
		// `self.host\n                .plugin_call("llm", "chat", …)`, and the
		// pattern without `\s*` found 14 of the 19 calls once the SDK was
		// formatted (cleat#4667, measured 2026-12-08). `\s*` is allowed at
		// both dots, so a break at either one matches.
		calls: []*regexp.Regexp{
			regexp.MustCompile(`self\s*\.\s*host\s*\.\s*plugin_call\(\s*"([^"]+)",\s*"([^"]+)"`),
			regexp.MustCompile(`self\s*\.\s*host\s*\.\s*plugin_call_streaming\(\s*"([^"]+)",\s*"([^"]+)"`),
		},
		minCalls: []int{18, 0},
		baseline: filepath.Join("cmd", "cleat-worker", "plugin_wrapper_census_baseline_rust.txt"),
	},
}

func TestEveryPluginWrapperNamesAPluginAndFunctionTheWorkerRegisters(t *testing.T) {
	registered := registeredPluginFunctions(t)
	// The registry must be able to say yes: a known pair has to be in it.
	if !registered["webhook-ingest"]["await_webhook"] {
		t.Fatalf("the registry does not contain webhook-ingest/await_webhook, so it cannot vouch for anything: %v", registered)
	}
	var known []string
	for n := range registered {
		known = append(known, n)
	}
	sort.Strings(known)

	for _, src := range pluginWrapperSources {
		t.Run(src.file, func(t *testing.T) {
			wrapperPairs := extractWrapperPairs(t, src)

			var bad []string
			for pair := range wrapperPairs {
				pl, fn := splitPair(pair)
				if _, exempt := notLinkedOnPurpose[pl]; exempt {
					continue
				}
				funcs, linked := registered[pl]
				switch {
				case !linked:
					bad = append(bad, pair+"  (no linked plugin of that name)")
				case !funcs[fn]:
					bad = append(bad, pair+"  (plugin is linked; it registers no function of that name)")
				}
			}
			sort.Strings(bad)
			if len(bad) > 0 {
				t.Errorf("%s has %d wrapper call(s) the worker cannot resolve:\n  %s\n\nlinked plugins: %v",
					src.file, len(bad), joinLines(bad), known)
			}

			if src.baseline == "" {
				return
			}
			failures := censusFailures(registered, wrapperPairs, readBaseline(t, src.baseline))
			if len(failures) > 0 {
				t.Errorf("%s: the wrapper census found %d problem(s):\n  %s",
					src.baseline, len(failures), joinLines(failures))
			}
		})
	}

	// The census's own controls. They hang under this test, not under names
	// of their own, because the census is what `-run 'TestEveryPluginWrapper'`
	// selects, and a separate top-level test would silently not run there.

	// READ: both streaming APIs can name a pair currently in the baseline.
	for _, fixture := range []struct {
		sdk, call string
	}{
		{"java", `host.pluginCallStreaming("llm", "chat_stream", input)`},
		{"rust", `self.host.plugin_call_streaming("llm", "chat_stream", &input)`},
	} {
		t.Run(fixture.sdk+"_streaming_stale_entry", func(t *testing.T) {
			pairs := map[string]bool{}
			for _, src := range pluginWrapperSources {
				if src.sdk != fixture.sdk {
					continue
				}
				for _, re := range src.calls {
					for _, match := range re.FindAllStringSubmatch(fixture.call, -1) {
						pairs[match[1]+"/"+match[2]] = true
					}
				}
			}
			got := censusFailures(map[string]map[string]bool{"llm": {"chat_stream": true}}, pairs, []string{"llm/chat_stream"})
			want := []string{"delete this line: llm/chat_stream (a wrapper names it)"}
			if !equalStrings(got, want) {
				t.Fatalf("streaming census failures = %v, want %v", got, want)
			}
		})
	}

	t.Run("census_known_positive", func(t *testing.T) {
		// A pair the wrappers do not name must be reported. Registered
		// through the registry rather than passed as a bare map literal, so
		// registry-to-failure is the path under test.
		rec := &recordingRegistry{}
		if err := rec.Register(plugin.FuncOptions{Name: "never_wrapped"}, nil); err != nil {
			t.Fatalf("register the scratch pair: %v", err)
		}
		registered := map[string]map[string]bool{"scratch-fixture": {}}
		for _, fn := range rec.names {
			registered["scratch-fixture"][fn] = true
		}
		got := censusFailures(registered, nil, nil)
		want := []string{"registered pair with no wrapper: scratch-fixture/never_wrapped"}
		if !equalStrings(got, want) {
			t.Fatalf("census failures = %v, want %v", got, want)
		}
	})

	t.Run("census_stale_entry", func(t *testing.T) {
		// A baseline line whose pair a wrapper names must be reported for
		// deletion -- that is what keeps the list shrinking.
		registered := map[string]map[string]bool{"blobstore": {"put": true}}
		got := censusFailures(registered, map[string]bool{"blobstore/put": true}, []string{"blobstore/put"})
		want := []string{"delete this line: blobstore/put (a wrapper names it)"}
		if !equalStrings(got, want) {
			t.Fatalf("census failures = %v, want %v", got, want)
		}
	})

	t.Run("census_dead_line", func(t *testing.T) {
		// A baseline line no linked plugin registers must be reported too:
		// dead text must not linger. Its own fixture, so a mutant that
		// removes one rule is unambiguous about which rule died.
		got := censusFailures(nil, nil, []string{"ghost/nothing"})
		want := []string{"delete this line: ghost/nothing (no linked plugin registers it)"}
		if !equalStrings(got, want) {
			t.Fatalf("census failures = %v, want %v", got, want)
		}
	})
}

// extractWrapperPairs returns every (plugin, function) pair the SDK's wrapper
// calls name, enforcing each call shape's extractor floor: a regexp that
// stopped matching would turn every assertion into a pass.
func extractWrapperPairs(t *testing.T, src wrapperSource) map[string]bool {
	t.Helper()
	if len(src.minCalls) != len(src.calls) {
		t.Fatalf("%s: %d call shapes but %d extractor floors", src.sdk, len(src.calls), len(src.minCalls))
	}
	body, err := os.ReadFile(filepath.Join("..", "..", src.file))
	if err != nil {
		t.Fatal(err)
	}
	pairs := map[string]bool{}
	for i, re := range src.calls {
		calls := re.FindAllSubmatch(body, -1)
		if len(calls) < src.minCalls[i] {
			t.Fatalf("found %d wrapper calls for %s in %s; there are %d, so the extractor has stopped matching",
				len(calls), re, src.file, src.minCalls[i])
		}
		for _, c := range calls {
			pairs[string(c[1])+"/"+string(c[2])] = true
		}
	}
	return pairs
}

// censusFailures reports the census's failures in both directions for one SDK:
// registered pairs with neither a wrapper nor a baseline line, and baseline
// lines that must be deleted (a wrapper now names the pair, or no linked
// plugin registers it). One message per line, sorted.
//
// A pair is keyed "plugin/function"; neither name contains a slash, so the
// key is unambiguous.
func censusFailures(registered map[string]map[string]bool, wrapperPairs map[string]bool, baseline []string) []string {
	inBaseline := make(map[string]bool, len(baseline))
	for _, pair := range baseline {
		inBaseline[pair] = true
	}

	var out []string
	for pl, funcs := range registered {
		for fn := range funcs {
			pair := pl + "/" + fn
			if wrapperPairs[pair] || inBaseline[pair] {
				continue
			}
			out = append(out, "registered pair with no wrapper: "+pair)
		}
	}
	for _, pair := range baseline {
		pl, fn := splitPair(pair)
		switch {
		case wrapperPairs[pair]:
			out = append(out, "delete this line: "+pair+" (a wrapper names it)")
		case !registered[pl][fn]:
			out = append(out, "delete this line: "+pair+" (no linked plugin registers it)")
		}
	}
	sort.Strings(out)
	return out
}

// readBaseline reads one SDK's shrink-only baseline. A missing or unreadable
// file fails rather than skips: it is the list of pairs that SDK does not wrap
// yet, so without it the census cannot say whether a gap is known. Comment
// lines and blank or whitespace-only lines are skipped, and entries are
// trimmed, so a hand-written file with a trailing newline reads cleanly.
func readBaseline(t *testing.T, rel string) []string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatalf("the census baseline %s is unreadable: %v", rel, err)
	}
	var entries []string
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		entries = append(entries, line)
	}
	return entries
}

// splitPair splits a "plugin/function" key. A key with no slash is returned as
// (pair, ""), so a malformed baseline line is reported as a dead line rather
// than silently matching something.
func splitPair(pair string) (plugin, function string) {
	if i := strings.Index(pair, "/"); i >= 0 {
		return pair[:i], pair[i+1:]
	}
	return pair, ""
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func joinLines(s []string) string {
	out := ""
	for i, l := range s {
		if i > 0 {
			out += "\n  "
		}
		out += l
	}
	return out
}
