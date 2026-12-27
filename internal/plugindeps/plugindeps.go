// Package plugindeps reads the plugins a non-Go workflow calls out of its source (cleat#4526).
//
// A Go build learns plugin names from the type checker. The other SDKs have no checker the CLI can run, so
// their build scans source text instead: the first argument of every plugin-call method is either one plain
// string literal, which is a plugin NAME, or anything else, which is recorded as UNKNOWN. A scan never
// returns an empty answer about a call it saw but could not read.
//
// It is shared because cmd/cleat (Rust, Java, C#) and cmd/cleat-ts-meta (TypeScript) are both package main.
// Python reads its own source with the ast module, in python-sdk/scripts/stamp_metadata.py.
package plugindeps

import (
	"regexp"
	"sort"
	"strings"
)

// maxCallBytes bounds how much of a call as written an unknown entry carries.
const maxCallBytes = 80

// Result is what one scan found.
type Result struct {
	// Names are the plugin names passed as plain string literals.
	Names map[string]bool
	// Unknown are the call sites whose plugin name could not be read, "<file base>: <call as written>".
	Unknown []string
}

// Deps returns the names as plugin_deps entries, each with the any-version constraint "*", or nil when empty.
func (r Result) Deps() map[string]string {
	if len(r.Names) == 0 {
		return nil
	}
	m := make(map[string]string, len(r.Names))
	for n := range r.Names {
		m[n] = "*"
	}
	return m
}

// UnknownSites returns the unknown entries sorted and de-duplicated, or nil when there are none.
func (r Result) UnknownSites() []string {
	if len(r.Unknown) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, u := range r.Unknown {
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	sort.Strings(out)
	return out
}

// Merge adds o's findings to r.
func (r *Result) Merge(o Result) {
	for n := range o.Names {
		if r.Names == nil {
			r.Names = map[string]bool{}
		}
		r.Names[n] = true
	}
	r.Unknown = append(r.Unknown, o.Unknown...)
}

// MergeDeclared returns declared plus scanned. A name already declared keeps the constraint it was declared
// with; a scanned name that was not declared gets "*". It returns nil when both are empty.
func MergeDeclared(declared map[string]string, scanned Result) map[string]string {
	if len(declared) == 0 && len(scanned.Names) == 0 {
		return nil
	}
	out := make(map[string]string, len(declared)+len(scanned.Names))
	for n, c := range declared {
		out[n] = c
	}
	for n := range scanned.Names {
		if _, ok := out[n]; !ok {
			out[n] = "*"
		}
	}
	return out
}

// Methods lists, per language, the SDK methods whose FIRST parameter is the plugin's name. Each list is kept
// honest by the tests that read the SDK source (TestPluginMethodTablesMatchTheSDK).
//
// The wait-for-event family is in every list that has one: the engine routes every attempt of a wait through
// the same plugin call a PluginCall makes (engine/wait_for_event.go), so a wait's plugin is a run-time
// dependency exactly as a call's is.
var Methods = map[string][]string{
	"rust": {
		"plugin_call", "plugin_call_streaming", "plugin_call_typed", "plugin_call_streaming_typed",
		"coded_plugin_call", "coded_plugin_call_streaming",
		"wait_for_event", "wait_for_event_ms", "wait_for_event_resumable_ms",
		"coded_wait_for_event", "coded_wait_for_event_resumable",
	},
	"java": {
		"pluginCall", "pluginCallStreaming", "pluginCallTyped", "pluginCallOutcome",
		"waitForEvent", "waitForEventMs",
	},
	"csharp": {"PluginCall", "PluginCallStreaming", "WaitForEvent", "WaitForEventMs"},
	"ts":     {"pluginCall", "pluginCallStreaming", "waitForEvent"},
}

var (
	callRE  = map[string]*regexp.Regexp{}
	looseRE = map[string]*regexp.Regexp{}
)

// wrapperRE finds a use of the SDK's typed `Plugins` wrapper, which names a plugin by a method rather than by a
// string (`plugins.send_webhook(...)` calls the notifications plugin). Which plugin each wrapper method calls is a
// table nobody keeps here, so a file that uses the wrapper is reported as unknown instead of as having no plugin.
var wrapperRE = map[string]*regexp.Regexp{
	"rust": regexp.MustCompile(`\bPlugins\s*(?:::|\{)`),
	"java": regexp.MustCompile(`\bnew\s+Plugins\s*\(`),
}

func init() {
	for lang, names := range Methods {
		alt := strings.Join(names, "|")
		callRE[lang] = regexp.MustCompile(`\.\s*(?:<[^()]*>\s*)?(` + alt + `)\s*(?:::<[^()]*>)?\s*(?:<[^()]*>)?\s*\(`)
		looseRE[lang] = regexp.MustCompile(`\b(` + alt + `)\b`)
	}
}

var (
	dqLiteral   = regexp.MustCompile(`^"([^"\\]*)"$`)
	sqLiteral   = regexp.MustCompile(`^'([^'\\]*)'$`)
	tmplLiteral = regexp.MustCompile("^`([^`\\\\$]*)`$")
	namedArg    = regexp.MustCompile(`^pluginName\s*:\s*("[^"\\]*")$`)
)

// literalName returns the plugin name when arg (read from the ORIGINAL bytes) is exactly one plain string
// literal for the language.
func literalName(lang, arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	if lang == "csharp" {
		if m := namedArg.FindStringSubmatch(arg); m != nil {
			arg = m[1]
		}
	}
	if m := dqLiteral.FindStringSubmatch(arg); m != nil && m[1] != "" {
		return m[1], true
	}
	if lang == "ts" {
		if m := sqLiteral.FindStringSubmatch(arg); m != nil && m[1] != "" {
			return m[1], true
		}
		if m := tmplLiteral.FindStringSubmatch(arg); m != nil && m[1] != "" {
			return m[1], true
		}
	}
	return "", false
}

// ScanCode finds the plugin-call sites in one file. code is orig with comments and strings blanked and every
// offset preserved (len(code) == len(orig)); call sites are found in code, and the first argument is read from
// orig, because the literal is exactly what code blanked.
//
// It makes two readings that are deliberately different. The strict one matches `.method(` and reads the
// first argument. The loose one then looks for ANY occurrence of a plugin-call method name in code that the
// strict reading did not consume, and reports each as unknown: a destructured method, a C# `using static`, a
// TypeScript generic containing parentheses. The loose reading over-reports on purpose, since an extra
// `unknown` costs one line of output and a missed name is the failure this package exists to fix.
func ScanCode(lang, fileBase string, orig, code []byte) Result {
	var res Result
	re := callRE[lang]
	if re == nil || len(orig) != len(code) {
		res.Unknown = append(res.Unknown, fileBase+": not scanned (the source could not be read as code)")
		return res
	}
	consumed := map[int]bool{}
	for _, m := range re.FindAllSubmatchIndex(code, -1) {
		consumed[m[2]] = true
		open := m[1] - 1
		end := firstArgEnd(code, open+1)
		arg := string(orig[open+1 : end])
		if name, ok := literalName(lang, arg); ok {
			if res.Names == nil {
				res.Names = map[string]bool{}
			}
			res.Names[name] = true
			continue
		}
		call := string(code[m[2]:m[3]]) + "(" + strings.Join(strings.Fields(arg), " ")
		if len(call) > maxCallBytes {
			call = call[:maxCallBytes] + "..."
		}
		res.Unknown = append(res.Unknown, fileBase+": "+call+")")
	}
	if re := wrapperRE[lang]; re != nil && re.Match(code) {
		res.Unknown = append(res.Unknown, fileBase+": uses the SDK's Plugins wrapper; its plugin names are not extracted")
	}
	seen := map[string]bool{}
	for _, m := range looseRE[lang].FindAllSubmatchIndex(code, -1) {
		if consumed[m[2]] {
			continue
		}
		name := string(code[m[2]:m[3]])
		if seen[name] {
			continue
		}
		seen[name] = true
		res.Unknown = append(res.Unknown, fileBase+": "+name+" referenced but not read as a call")
	}
	return res
}

// firstArgEnd returns the index of the top-level `,` or `)` that ends the first argument starting at i. code
// has its strings blanked, so a delimiter inside a string cannot be mistaken for one.
func firstArgEnd(code []byte, i int) int {
	depth := 0
	for ; i < len(code); i++ {
		switch code[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return i
			}
			depth--
		case ',':
			if depth == 0 {
				return i
			}
		}
	}
	return len(code)
}
