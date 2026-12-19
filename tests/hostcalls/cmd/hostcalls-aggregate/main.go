// Command hostcalls-aggregate reconciles the host-call conformance legs' artifacts for one CI run and then runs the
// guard over them (design section 7.4 step 5, section 6.5). It is the only place results are read as a second opinion:
// a leg's own completeness check is not taken on trust, and a required leg's job conclusion is checked from this run
// attempt's jobs API rather than from `needs.<job>.result`, which reports one value for a whole matrix.
//
// Invoked as
//
//	hostcalls-aggregate -results <dir> -jobs <file>
//
// Exit status, per this repository's three-valued convention:
//
//	0  every required leg qualified and every check passed
//	1  a finding -- a leg concluded failure, an artifact disagrees with the tree, or the guard reports a violation
//	2  UNMEASURED -- something the check needed could not be established: a leg was cancelled or skipped, an artifact
//	   is missing for a leg that concluded success, or `-results`/`-jobs` was not given, or a file could not be read
//
// 0 and 2 must not be the same status: a check that measured nothing agrees with every tree, correct or not.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
	"github.com/cleat-team/cleat/tests/hostcalls/legmeta"
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr, summaryWriter()))
}

// run parses flags, loads what the aggregate reads, and calls it. Nothing else lives here: the core takes data it is
// handed, which is what lets the fixtures drive it with no environment, clock or network.
func run(args []string, getenv func(string) string, stdout, stderr io.Writer, summary io.Writer) int {
	fs := flag.NewFlagSet("hostcalls-aggregate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	resultsDir := fs.String("results", "", "directory holding the legs' results-<sdk>.json artifacts")
	jobsPath := fs.String("jobs", "", "this run attempt's jobs API response (--paginate --slurp)")
	rootFlag := fs.String("root", "", "repository root (default: git rev-parse --show-toplevel)")
	invocationFlag := fs.String("invocation", "", "run invocation id (default: composed from the environment)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *resultsDir == "" {
		fmt.Fprintln(stdout, "-results not given: the aggregate has nothing to reconcile, so this is UNMEASURED")
		return 2
	}
	if *jobsPath == "" {
		fmt.Fprintln(stdout, "-jobs not given: the aggregate cannot check any leg's conclusion, so this is UNMEASURED")
		return 2
	}

	root := *rootFlag
	if root == "" {
		var err error
		root, err = repoRoot()
		if err != nil {
			fmt.Fprintf(stdout, "UNMEASURED: %v\n", err)
			return 2
		}
	}
	tree, err := guard.LoadTree(root)
	if err != nil {
		fmt.Fprintf(stdout, "UNMEASURED: loading the tree at %s: %v\n", root, err)
		return 2
	}
	results, err := readResults(*resultsDir)
	if err != nil {
		fmt.Fprintf(stdout, "UNMEASURED: %v\n", err)
		return 2
	}
	invocation := *invocationFlag
	if invocation == "" {
		invocation = legmeta.RunIdentity(getenv)
	}

	findings, exit := aggregate(root, invocation, tree, results, readJobs(*jobsPath), stdout, summary)
	for _, f := range findings {
		fmt.Fprintln(stdout, f.Text)
	}
	return exit
}

// repoRoot resolves the checkout's root the way the guard's own loader requires: a git worktree root, not a
// subdirectory of one.
func repoRoot() (string, error) {
	out, err := runGit("rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// summaryWriter appends to the GitHub step summary when there is one, and discards the matrix otherwise.
func summaryWriter() io.Writer {
	path := os.Getenv("GITHUB_STEP_SUMMARY")
	if path == "" {
		return io.Discard
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644) //nolint:gosec // G703: path is GITHUB_STEP_SUMMARY, a path the runner sets for this step's own summary file. Nothing a request or a workflow input carries reaches it, and it is the only channel the aggregate has to write the matrix.
	if err != nil {
		return io.Discard
	}
	return f
}

// readResults reads every `results-*.json` in dir, keyed by the SDK in its header. The `-json` go test stream the leg
// also uploads is deliberately NOT an artifact this reads: a `*.json` glob would feed a stream of `{"Action":…}`
// events to guard.ParseResults, whose decoder rejects unknown fields.
func readResults(dir string) (map[string]guard.Results, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading -results %s: %w", dir, err)
	}
	results := make(map[string]guard.Results)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "results-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", filepath.Join(dir, name), err)
		}
		parsed, err := guard.ParseResults(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, name), err)
		}
		sdk := parsed.Header.SDK
		if _, dup := results[sdk]; dup {
			return nil, fmt.Errorf("%s: a second artifact for SDK %q", filepath.Join(dir, name), sdk)
		}
		results[sdk] = parsed
	}
	return results, nil
}
