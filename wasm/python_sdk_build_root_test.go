package wasm

import (
	"os"
	"path/filepath"
	"testing"
)

// TestPythonSDKBuildRootIsTheBuildsOwnResolution pins cleat#4545's [S1] fix: the
// source digest's sdk= line must name the SDK the build compiled from, so it asks the
// BUILD'S lookup rather than cmd/cleat's findPythonSDKDir (which never walks up and
// answers "" from a directory below the repo root).
//
// A regression here is silent: a wrong root still produces a 64-hex digest, just one
// computed against a different SDK version. That is why the wiring gets its own test
// rather than being implied by the digest's value.
func TestPythonSDKBuildRootIsTheBuildsOwnResolution(t *testing.T) {
	_, wantWorkDir, findErr := findPythonBuildScript()

	root, err := PythonSDKBuildRoot()

	if (err == nil) != (findErr == nil) {
		t.Fatalf("PythonSDKBuildRoot err = %v, findPythonBuildScript err = %v; they must agree on error-ness", err, findErr)
	}
	if err != nil {
		return
	}
	if root != wantWorkDir {
		t.Fatalf("PythonSDKBuildRoot = %q, want findPythonBuildScript's workDir %q", root, wantWorkDir)
	}
	if root == "" {
		// An installed-package build: "" is the correct, documented answer.
		return
	}
	// A non-empty root must look like an SDK source tree, not any directory with a
	// coincidental name.
	info, statErr := os.Stat(root)
	if statErr != nil || !info.IsDir() {
		t.Fatalf("PythonSDKBuildRoot = %q, which is not a directory (%v)", root, statErr)
	}
	for _, rel := range []string{filepath.Join("scripts", "build_wasm.py"), "pyproject.toml"} {
		if _, statErr := os.Stat(filepath.Join(root, rel)); statErr != nil {
			t.Errorf("the reported SDK root %q has no %s: %v", root, rel, statErr)
		}
	}
}
