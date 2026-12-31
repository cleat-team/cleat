package main

import (
	"context"
	"go/parser"
	"go/token"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/plugin"
)

// cleat#3890: plugins/index.yaml is the catalogue `cleat plugin` resolves
// bundled plugins from, and main.go's import block is what the worker actually
// links. Nothing kept them in step: the catalogue named four plugins while 22
// were linked, and pgvector sat in the catalogue as "bundled" for as long as it
// was deliberately NOT linked -- an entry that promised a binary a feature it
// did not have.
//
// This test compares the two SETS and names the difference in each direction.
// It reads the import block with go/parser rather than grepping it, because a
// commented-out `_ "…/plugins/x"` line (which is what pgvector was) contains
// the text of an import and is not one.
//
// The linked side is mapped from import path to plugin NAME through the
// registry, by the package each registered plugin's type lives in, so a plugin
// whose Info().Name differs from its directory (kafkaconnect is kafka-connect)
// is compared by the name the catalogue uses.
func TestThePluginCatalogueListsExactlyTheLinkedPlugins(t *testing.T) {
	const pluginsPrefix = "github.com/cleat-team/cleat/plugins/"

	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parsing main.go: %v", err)
	}
	var imports []string
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			t.Fatalf("import path %s: %v", imp.Path.Value, err)
		}
		if strings.HasPrefix(path, pluginsPrefix) {
			imports = append(imports, path)
		}
	}
	// A floor on the INPUT: a parse that found nothing would make both
	// comparisons below pass for a set that was never examined.
	if len(imports) < 10 {
		t.Fatalf("main.go imports only %d plugin packages; this test is reporting on nothing", len(imports))
	}

	loaded, err := plugin.Discover()
	if err != nil {
		t.Fatalf("discovering registered plugins: %v", err)
	}
	byPackage := map[string][]string{}
	for _, lp := range loaded {
		ty := reflect.TypeOf(lp.Plugin)
		if ty.Kind() == reflect.Pointer {
			ty = ty.Elem()
		}
		byPackage[ty.PkgPath()] = append(byPackage[ty.PkgPath()], lp.Plugin.Info().Name)
	}

	linked := map[string]bool{}
	for _, path := range imports {
		names := byPackage[path]
		if len(names) == 0 {
			t.Errorf("main.go imports %s, and no plugin registered from it: the import is not a plugin, or its init() "+
				"registers a type from another package. Either way this test cannot name what it links.", path)
		}
		for _, n := range names {
			linked[n] = true
		}
	}

	idx, err := plugin.FetchIndex(context.Background(), "../../plugins/index.yaml")
	if err != nil {
		t.Fatalf("reading plugins/index.yaml: %v", err)
	}
	catalogued := map[string]bool{}
	for _, e := range idx.Plugins {
		for _, v := range e.Versions {
			if v.Bundled {
				catalogued[e.Name] = true
			}
		}
	}
	if len(catalogued) == 0 {
		t.Fatal("the catalogue lists no bundled plugin; this test is reporting on nothing")
	}

	var unlisted, notLinked []string
	for n := range linked {
		if !catalogued[n] {
			unlisted = append(unlisted, n)
		}
	}
	for n := range catalogued {
		if !linked[n] {
			notLinked = append(notLinked, n)
		}
	}
	sort.Strings(unlisted)
	sort.Strings(notLinked)
	if len(unlisted) > 0 {
		t.Errorf("linked into cleat-worker (cmd/cleat-worker/main.go) but absent from plugins/index.yaml as bundled: %v", unlisted)
	}
	if len(notLinked) > 0 {
		t.Errorf("listed in plugins/index.yaml as bundled but NOT linked into cleat-worker: %v\n"+
			"  A bundled entry promises that the worker binary carries the plugin. Link it, or remove the entry.", notLinked)
	}
}
