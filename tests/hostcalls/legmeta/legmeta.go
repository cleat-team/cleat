// Package legmeta holds the parts of a leg's identity that the aggregate command must compute the same way: the
// invocation id (design section 7.4 step 4), the run identity it is composed from, and the header a result file
// carries. It lives outside package hostcalls because the aggregate cannot call a _test.go function, and outside
// runner because runner is cgo-only (runner/build.go) while the aggregate reads JSON and nothing else.
package legmeta

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// EnvInvocation is the explicit override for the invocation id.
const EnvInvocation = "CLEAT_HOSTCALLS_INVOCATION"

// RunIdentity is the invocation id section 7.4 step 4 asks for, in the order the design gives it: an explicit
// CLEAT_HOSTCALLS_INVOCATION, then the CI run identity, then a random nonce this process prints at start. The CI
// form is `<GITHUB_RUN_ID>.<GITHUB_RUN_ATTEMPT>`, so two attempts of one run are two invocations; the aggregate
// composes the same string from the same variables.
func RunIdentity(getenv func(string) string) string {
	if v := getenv(EnvInvocation); v != "" {
		return v
	}
	if run := getenv("GITHUB_RUN_ID"); run != "" {
		if attempt := getenv("GITHUB_RUN_ATTEMPT"); attempt != "" {
			return run + "." + attempt
		}
		return run
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Header is this run's header for one SDK's result file: the head sha, every file the tuples came from, and the
// invocation id. The digest's inputs are the case files the tree holds plus the three JSON inputs; the aggregate
// passes its own header to guard.Fresh as the want, so the two derivations of the digest are one function.
//
// The invocation is explicit rather than read here: the leg's TestMain holds it in a sync.Once and prints it before
// any tuple runs, and the aggregate composes the same value from the same environment itself.
func Header(root string, tree guard.Tree, sdk, invocation string, partial bool) (guard.Header, error) {
	sha, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return guard.Header{}, fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	files, err := digestInputs(root, tree)
	if err != nil {
		return guard.Header{}, err
	}
	return guard.Header{
		Invocation:  invocation,
		HeadSHA:     strings.TrimSpace(string(sha)),
		SDK:         sdk,
		Schema:      guard.ResultsSchema,
		CasesDigest: guard.CasesDigest(files),
		Partial:     partial,
	}, nil
}

// digestInputs reads the files the cases_digest covers: every case file the tree holds, plus the call table, the
// inventory and the known-failures ledger under tests/hostcalls/. It is separate from Header so a fixture can pin
// the file list against a root that is not a repository.
func digestInputs(root string, tree guard.Tree) (map[string][]byte, error) {
	files := make(map[string][]byte)
	for path := range tree.Cases {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return nil, err
		}
		files[path] = data
	}
	for _, name := range []string{"calls.json", "inventory.json", "known-failures.json"} {
		data, err := os.ReadFile(filepath.Join(root, "tests/hostcalls", name))
		if err != nil {
			return nil, err
		}
		files["tests/hostcalls/"+name] = data
	}
	return files, nil
}
