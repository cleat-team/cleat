package main

import (
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// cleat#4526. The file set a TypeScript workflow's plugin names are read from is the entry plus every relative
// import reachable from it, wherever it resolves, and nothing else. A name found in a file the bundle does not
// contain would be a false hard dependency.
func TestScanTSFollowsOnlyWhatTheEntryImports(t *testing.T) {
	res, err := scanTS(filepath.Join("testdata", "fileset", "src", "workflow.ts"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for n := range res.Names {
		names = append(names, n)
	}
	sort.Strings(names)
	got := strings.Join(names, ",")
	want := "lazy,notifications,outside,via-import-equals,via-js-specifier,via-require,workflow-plugin"
	if got != want {
		t.Errorf("names = %s\nwant    %s", got, want)
	}
	if res.Names["other"] {
		t.Errorf("sibling.ts, which nothing imports, contributed a name")
	}
	unknown := strings.Join(res.UnknownSites(), "\n")
	// Only the unconsumed relative string is reported; the comments and the bare specifier are not.
	if want := "workflow.ts: relative path ./nope not followed"; unknown != want {
		t.Errorf("unknown =\n%s\nwant\n%s", unknown, want)
	}
	for _, e := range res.Unknown {
		if strings.Contains(e, "/") && !strings.Contains(e, "./") {
			t.Errorf("an unknown entry carries a path: %q", e)
		}
	}
}

func TestScanTSAnUnresolvedImportIsUnknownNotSilent(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "w.ts")
	writeFile(t, entry, `import { x } from "./gone"; export const a = (c: any) => c.pluginCall("n", "f", {});`)
	res, err := scanTS(entry)
	if err != nil {
		t.Fatal(err)
	}
	u := res.UnknownSites()
	if len(u) != 1 || !strings.Contains(u[0], "import not resolved") || !res.Names["n"] {
		t.Errorf("names=%v unknown=%v, want the name n and one `import not resolved`", res.Names, u)
	}
}

func TestScanTSAnUnreadableEntryIsAnError(t *testing.T) {
	if _, err := scanTS(filepath.Join(t.TempDir(), "missing.ts")); err == nil {
		t.Fatal("an unreadable entry returned no error: the stamp would say `none recorded`")
	}
}
