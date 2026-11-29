package main

import (
	"flag"
	"testing"
)

// Fuel is configured on the wasmtime engine only when an instruction limit is asked for (engine/a_guest_is_handed_no_reference_no_http_and_no_directory_test.go reads the engine half of that). This is the other half: the flag that feeds it must default to "no limit". Which wasmtime
// advisories apply to cleat depends on fuel being off unless an operator turns it on, so a default of anything but 0 is meant to be a deliberate, reviewed change, and this test is where it becomes one.

// instructionLimitDefaultProblem reports why fs does not carry a "no limit" default for --wasm-instruction-limit, or "" when it does. A missing flag is a problem, not a pass: a renamed flag would otherwise leave this guarding nothing.
func instructionLimitDefaultProblem(fs *flag.FlagSet) string {
	f := fs.Lookup("wasm-instruction-limit")
	if f == nil {
		return "the flag --wasm-instruction-limit is not defined: it was renamed or removed, and this test no longer guards the fuel default"
	}
	if f.DefValue != "0" {
		return "--wasm-instruction-limit defaults to " + f.DefValue + ", so fuel is on for every worker that is not told otherwise; the default must be 0 (no limit)"
	}
	return ""
}

func TestTheInstructionLimitDefaultsToNoLimit(t *testing.T) {
	if p := instructionLimitDefaultProblem(flag.CommandLine); p != "" {
		t.Error(p)
	}
}

func TestTheInstructionLimitGuardReportsItsOwnViolations(t *testing.T) {
	missing := flag.NewFlagSet("x", flag.ContinueOnError)
	if instructionLimitDefaultProblem(missing) == "" {
		t.Error("a flag set with no --wasm-instruction-limit passed the guard")
	}
	nonzero := flag.NewFlagSet("x", flag.ContinueOnError)
	nonzero.Int("wasm-instruction-limit", 1000, "")
	if instructionLimitDefaultProblem(nonzero) == "" {
		t.Error("a default of 1000 passed the guard")
	}
	zero := flag.NewFlagSet("x", flag.ContinueOnError)
	zero.Int("wasm-instruction-limit", 0, "")
	if p := instructionLimitDefaultProblem(zero); p != "" {
		t.Errorf("a default of 0 was reported: %s", p)
	}
}
