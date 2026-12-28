package main

// `cleat capability-check` (cleat#4946 slice 2).
//
// It judges one built workflow .wasm against a tier advertisement: the file form
// (--deployment-tier), or a running worker's served form (--worker-url). The
// required call set is derived from the artefact's own import section, never
// from a source-level prediction, and the verdict is one of §9.7's three:
//
//	0  every required id is present in the target
//	1  a finding about the workflow or the inputs
//	2  the verdict could not be established (UNMEASURED: a failure of the check,
//	   not a finding about the workflow)
//
// The command is dispatched BEFORE main's switch (beside setup-wasmtime and
// version), because the bare form `cleat capability-check` must reach this code
// and exit 2 as a usage error: main refuses len(args) < 2 with exit 1 before the
// switch, which would be the wrong status for a usage error.

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/cleat-team/cleat/contract/validate"
)

const capabilityCheckUsage = `Usage:
  cleat capability-check --deployment-tier <file> <workflow.wasm>
  cleat capability-check --worker-url <base-url> <workflow.wasm>

Flags must come before the workflow path. Exactly one of --deployment-tier and
--worker-url is required.

  --deployment-tier <file>        judge against a tier advertisement file
  --worker-url <base-url>         judge against a running worker's served form;
                                  the credential, an admin-scoped operator key,
                                  comes from CLEAT_API_KEY_FILE or CLEAT_API_KEY,
                                  never from the URL
  --registry <file>               override the embedded capability registry (tests)
  --known-deployment-tiers <dir>  override the embedded known-tier set (tests)
  --json                          print the declared JSON report instead of text
`

// runCapabilityCheck returns the exit status and never calls os.Exit, so a test
// can run it in-process (the runSetupWasmtime pattern).
func runCapabilityCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("capability-check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	targetFile := fs.String("deployment-tier", "", "the tier advertisement file to judge against")
	workerURL := fs.String("worker-url", "", "the base URL of a running worker to judge against")
	registryPath := fs.String("registry", "", "override the embedded capability registry (tests)")
	knownDir := fs.String("known-deployment-tiers", "", "override the embedded known-tier set (tests)")
	jsonOut := fs.Bool("json", false, "print the declared JSON report")
	fs.Usage = func() { fmt.Fprint(stderr, capabilityCheckUsage) }

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			// A help request is not a usage error; every flag.ExitOnError
			// subcommand exits 0 for -h.
			return 0
		}
		return 2
	}

	// TRAILING FLAGS RUN FIRST, before the target and positional-count checks.
	// These are not interchangeable in practice, and the obvious order is the
	// wrong one: flag.Parse stops at the first positional, so every trailing
	// flag is ITSELF an extra element (`workflow.wasm --json` gives
	// Args() = ["workflow.wasm","--json"], NArg() == 2). A positional-count
	// check placed first would return through its generic branch for every such
	// input and this check would never fire -- a condition that never decides
	// anything. The order is pinned by a test asserting the suggestion TEXT, not
	// only the exit status.
	if dropped := trailingFlags(fs.Args()); len(dropped) > 0 {
		fmt.Fprintf(stderr, "Error: %s\n", flagAfterPositionalMessage(
			"capability-check", fs.Arg(0), fs.Args()[1:], dropped))
		return 2
	}

	if (*targetFile == "") == (*workerURL == "") {
		fmt.Fprint(stderr, "Error: exactly one of --deployment-tier <file> and --worker-url <base-url> is required.\n\n")
		fs.Usage()
		return 2
	}

	if fs.NArg() != 1 {
		fmt.Fprint(stderr, "Error: exactly one workflow .wasm path is required.\n\n")
		fs.Usage()
		return 2
	}

	res := validate.Check(validate.Options{
		ArtifactPath:  fs.Arg(0),
		TargetFile:    *targetFile,
		WorkerURL:     *workerURL,
		RegistryPath:  *registryPath,
		KnownTiersDir: *knownDir,
	})

	if *jsonOut {
		if err := validate.WriteJSON(stdout, res); err != nil {
			fmt.Fprintf(stderr, "UNMEASURED: the JSON report could not be written: %v\n  This is a failure of the check, not a finding about the workflow.\n", err)
			return 2
		}
	} else {
		validate.WriteText(stdout, res)
	}

	if res.Unmeasured != "" {
		fmt.Fprintf(stderr, "UNMEASURED: %s\n  This is a failure of the check, not a finding about the workflow.\n", res.Unmeasured)
	}
	return res.Exit()
}
