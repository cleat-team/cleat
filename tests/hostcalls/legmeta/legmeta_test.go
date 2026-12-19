package legmeta

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// The digest is the one thing that makes every artifact stale if it is computed over the wrong file set, and the
// leg cannot notice: `finish` passes its own header to guard.Fresh as both artifact and want (conformance_test.go),
// so dropping a file from the list changes both sides together and Fresh stays green. So this pins the list
// directly: rewrite each of the four inputs in turn and the digest must change every time.
//
// The fixture root is created INSIDE this repository on purpose. Header runs `git -C root rev-parse HEAD`, and a
// t.TempDir() root is outside every repository ($TMPDIR locally, a sibling of the checkout on a runner), so Header
// would fail before hashing anything and the test could not assert a digest at all.
func TestHeaderDigestCoversEveryInput(t *testing.T) {
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(repo, ".legmeta-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	const casePath = "tests/hostcalls/cases/fixture.json"
	files := []string{
		casePath,
		"tests/hostcalls/calls.json",
		"tests/hostcalls/inventory.json",
		"tests/hostcalls/known-failures.json",
	}
	for _, path := range files {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(`{"call":"fixture"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tree := guard.Tree{Cases: map[string]guard.CaseFile{casePath: {Call: "fixture", Class: "K3"}}}

	base, err := Header(root, tree, "go", "fixture-invocation", false)
	if err != nil {
		t.Fatalf("Header: %v", err)
	}
	if len(base.CasesDigest) != 64 {
		t.Fatalf("CasesDigest %q is not a sha-256", base.CasesDigest)
	}

	// Rewrite each input in turn: the digest must move every time. A file that has left digestInputs's list stops
	// contributing, and this is what goes red when that happens.
	for _, path := range files {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.WriteFile(full, []byte(`{"call":"fixture","changed":true}`), 0o644); err != nil {
			t.Fatal(err)
		}
		changed, err := Header(root, tree, "go", "fixture-invocation", false)
		if err != nil {
			t.Fatalf("Header after rewriting %s: %v", path, err)
		}
		if changed.CasesDigest == base.CasesDigest {
			t.Errorf("rewriting %s left cases_digest at %s: it is not one of the digest's inputs", path, base.CasesDigest)
		}
		if err := os.WriteFile(full, []byte(`{"call":"fixture"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		restored, err := Header(root, tree, "go", "fixture-invocation", false)
		if err != nil {
			t.Fatalf("Header after restoring %s: %v", path, err)
		}
		if restored.CasesDigest != base.CasesDigest {
			t.Fatalf("restoring %s did not restore the digest: %s, want %s", path, restored.CasesDigest, base.CasesDigest)
		}
	}

	// The other direction: a case file leaving tree.Cases must change the digest, which is the failure mode a
	// symmetric comparison in the leg cannot see.
	without := guard.Tree{Cases: map[string]guard.CaseFile{}}
	got, err := Header(root, without, "go", "fixture-invocation", false)
	if err != nil {
		t.Fatalf("Header without the case file: %v", err)
	}
	if got.CasesDigest == base.CasesDigest {
		t.Error("dropping the case file from tree.Cases left the digest unchanged: the case files are not hashed")
	}

	// And the header fields the aggregate compares must round-trip, so a fixture and a leg agree on identity.
	if base.SDK != "go" || base.Invocation != "fixture-invocation" || base.Schema != guard.ResultsSchema || base.Partial {
		t.Errorf("unexpected header fields: %+v", base)
	}
	if base.HeadSHA == "" {
		t.Error("HeadSHA is empty: git rev-parse HEAD did not run")
	}
}
