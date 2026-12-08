package main

// cleat#4526. The Rust, Java and C# builds do not run a type checker, so which plugins a workflow calls is read
// from its source with internal/plugindeps. This file chooses, per SDK, the files that are compiled into the
// artifact: a false NAME is a hard dependency, so each set errs toward what the build really includes, and a
// plugin call outside the set is a stated limit, which the deploy output says (formatPluginDeps).

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cleat-team/cleat/internal/plugindeps"
	"github.com/cleat-team/cleat/wasm"
)

// scanFiles reads each file and scans it. An unreadable file fails the scan: a build that cannot read its own
// sources must not stamp "no plugins".
func scanFiles(lang string, files []string, codeOnly func([]byte) []byte) (plugindeps.Result, error) {
	var res plugindeps.Result
	for _, f := range files {
		orig, err := os.ReadFile(f)
		if err != nil {
			return plugindeps.Result{}, fmt.Errorf("scanning %s for plugin calls: %w", f, err)
		}
		res.Merge(plugindeps.ScanCode(lang, filepath.Base(f), orig, codeOnly(orig)))
	}
	return res, nil
}

// walkFiles lists the files under root that keep reports, sorted. skipDir prunes a directory.
func walkFiles(root string, skipDir func(path string, name string) bool, keep func(path string) bool) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDir(path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if keep(path) {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

// scanRustPluginDeps reads <crate>/src/**/*.rs, minus src/bin/ (separate binary targets) and minus
// #[cfg(test)] items (not linked). A file in src/ that no `mod` reaches is over-included: a stated limit.
func scanRustPluginDeps(crateDir string) (plugindeps.Result, error) {
	src := filepath.Join(crateDir, "src")
	files, err := walkFiles(src,
		func(path, name string) bool { return path == filepath.Join(src, "bin") || strings.HasPrefix(name, ".") },
		func(path string) bool { return strings.HasSuffix(path, ".rs") })
	if err != nil {
		return plugindeps.Result{}, fmt.Errorf("listing %s: %w", src, err)
	}
	return scanFiles("rust", files, func(b []byte) []byte { return withoutCfgTest(rustCodeOnly(b)) })
}

// scanJavaPluginDeps reads every src/main/**/*.java under the project, which is what Gradle compiles; src/test
// is not packaged.
func scanJavaPluginDeps(javaDir string) (plugindeps.Result, error) {
	sep := string(filepath.Separator)
	files, err := walkFiles(javaDir,
		func(path, name string) bool { return name == "build" || name == "bin" || strings.HasPrefix(name, ".") },
		func(path string) bool {
			return strings.HasSuffix(path, ".java") && strings.Contains(path, sep+"src"+sep+"main"+sep)
		})
	if err != nil {
		return plugindeps.Result{}, fmt.Errorf("listing %s: %w", javaDir, err)
	}
	return scanFiles("java", files, javaCodeOnly)
}

// scanCSharpPluginDeps reads the project's .cs files (MSBuild's default Compile glob: the project directory
// minus bin, obj and dot-directories), minus any subdirectory holding its own .csproj, which is a different
// artifact. A <Compile Remove> in the csproj is not modelled: a stated limit.
func scanCSharpPluginDeps(projectDir string) (plugindeps.Result, error) {
	all, err := csharpSourceFiles(projectDir)
	if err != nil {
		return plugindeps.Result{}, fmt.Errorf("listing %s: %w", projectDir, err)
	}
	nested := map[string]bool{}
	_ = filepath.WalkDir(projectDir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".csproj") && filepath.Dir(path) != projectDir {
			nested[filepath.Dir(path)] = true
		}
		return nil
	})
	var files []string
next:
	for _, f := range all {
		for d := filepath.Dir(f); d != projectDir && d != filepath.Dir(d); d = filepath.Dir(d) {
			if nested[d] {
				continue next
			}
		}
		files = append(files, f)
	}
	return scanFiles("csharp", files, csharpCodeOnly)
}

// nonGoMetadataWithScan builds cleat.metadata for a non-Go build, with the plugin names the scan found merged
// into any a declaration already put there (Rust's inject_metadata, for one). WriteMetadata replaces the whole
// section, so the existing one is read first; a declared constraint wins over the scan's "*".
func nonGoMetadataWithScan(input []byte, language, name string, version int, entryPoints []string, scan plugindeps.Result) *wasm.Metadata {
	var declared map[string]string
	if existing, err := wasm.ReadMetadata(input); err == nil && existing != nil {
		declared = existing.PluginDeps
	}
	return nonGoMetadata(language, name, version, entryPoints, plugindeps.MergeDeclared(declared, scan), scan.UnknownSites())
}
