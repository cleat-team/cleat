package main

// cleat#4526. Which plugins does a TypeScript workflow call?
//
// build.sh bundles the entry and everything it imports, relative paths included, wherever they resolve
// (packages/cleat-ts/build.sh labels files outside SRC_ROOT "external/<base>"). So the file set read here is the
// entry plus every relative import, transitively, and nothing else: a sibling the entry never imports is not in
// the artifact, and a name found in it would be a false hard dependency.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cleat-team/cleat/internal/plugindeps"
)

// scanTS reads entry and the relative imports reachable from it. The error is for the ENTRY being unreadable,
// which fails the stamp; an imported file that cannot be read becomes one Unknown entry carrying only the error
// type, never a path.
//
// Not done, and stated: `import type { ... } from "./x"` is erased and tree-shaking can drop an unused
// side-effect-free module, so such a file may be scanned though esbuild leaves it out. A plugin name found there
// is a name, and a name is a hard dependency.
func scanTS(entry string) (plugindeps.Result, error) {
	var res plugindeps.Result
	entry, err := filepath.Abs(entry)
	if err != nil {
		return res, err
	}
	if _, err := os.ReadFile(entry); err != nil {
		return res, fmt.Errorf("reading the workflow source: %w", err)
	}
	visited := map[string]bool{}
	todo := []string{entry}
	for len(todo) > 0 {
		path := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if visited[path] {
			continue
		}
		visited[path] = true
		base := filepath.Base(path)
		orig, err := os.ReadFile(path)
		if err != nil {
			res.Unknown = append(res.Unknown, fmt.Sprintf("%s: not scanned (%T)", base, err))
			continue
		}
		code := plugindeps.TSCodeOnly(orig)
		res.Merge(plugindeps.ScanCode("ts", base, orig, code))
		for _, ref := range relativeRefs(orig, code) {
			if !ref.consumed {
				res.Unknown = append(res.Unknown, fmt.Sprintf("%s: relative path %s not followed", base, clip(ref.spec)))
				continue
			}
			target := resolveTS(filepath.Dir(path), ref.spec)
			if target == "" {
				res.Unknown = append(res.Unknown, fmt.Sprintf("%s: import not resolved (%s)", base, clip(ref.spec)))
				continue
			}
			todo = append(todo, target)
		}
	}
	return res, nil
}

func clip(s string) string {
	if len(s) > 80 {
		return s[:80]
	}
	return s
}

type tsRef struct {
	spec     string
	consumed bool // an import form read this specifier as a path to follow
}

// relativeRefs returns every string literal whose text starts with ./ or ../. consumed is true for the ones an
// import form reads: `from "x"` (import and export), a bare `import "x"`, `import("x")` and `require("x")`. The
// rest are the loose reading: a relative-looking string that no import form consumed, which is reported as
// not followed, so a fifth import syntax nobody listed is never silent. It over-reports on purpose.
func relativeRefs(orig, code []byte) []tsRef {
	var refs []tsRef
	for _, sp := range plugindeps.TSStringSpans(orig) {
		spec := string(orig[sp.Start:sp.End])
		if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
			continue
		}
		consumed := !strings.Contains(spec, "${") && importFormBefore(code, sp.Start-1)
		refs = append(refs, tsRef{spec: spec, consumed: consumed})
	}
	return refs
}

// importFormBefore reports whether the quote at q is the specifier of an import form, reading the blanked code
// backwards from it.
func importFormBefore(code []byte, q int) bool {
	i := q - 1
	skip := func() {
		for i >= 0 && (code[i] == ' ' || code[i] == '\t' || code[i] == '\n' || code[i] == '\r') {
			i--
		}
	}
	word := func() string {
		end := i + 1
		for i >= 0 && (code[i] == '_' || code[i] == '$' || code[i] >= '0' && code[i] <= '9' || code[i] >= 'a' && code[i] <= 'z' || code[i] >= 'A' && code[i] <= 'Z') {
			i--
		}
		return string(code[i+1 : end])
	}
	skip()
	if i >= 0 && code[i] == '(' { // import("x") / require("x")
		i--
		skip()
		w := word()
		return w == "import" || w == "require"
	}
	w := word()
	return w == "from" || w == "import"
}

// resolveTS finds the file a relative specifier names, or "".
func resolveTS(dir, spec string) string {
	base := filepath.Join(dir, spec)
	cands := []string{base, base + ".ts", base + ".tsx", filepath.Join(base, "index.ts")}
	// The ESM convention of writing ./x.js for x.ts.
	for _, pair := range [][2]string{{".js", ".ts"}, {".mjs", ".mts"}, {".cjs", ".cts"}} {
		if strings.HasSuffix(spec, pair[0]) {
			cands = append(cands, strings.TrimSuffix(base, pair[0])+pair[1])
		}
	}
	for _, c := range cands {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() && isTSFile(c) {
			return c
		}
	}
	return ""
}

func isTSFile(p string) bool {
	switch filepath.Ext(p) {
	case ".ts", ".tsx", ".mts", ".cts":
		return true
	}
	return false
}
