package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/cleat-team/cleat/wasm"
)

// runBuildRust compiles a Rust workflow crate to WASM using cargo.
// Uses wasm32-unknown-unknown (no WASI) to avoid non-deterministic
// WASI imports (environ_get etc.) that break replay determinism.
func runBuildRust(pattern, outDir, channel string, workflowVersion int) {
	cargoDir := pattern

	// Validate Cargo.toml exists.
	cargoToml := filepath.Join(cargoDir, "Cargo.toml")
	if _, err := os.Stat(cargoToml); os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "Error: no Cargo.toml found in %s\n", cargoDir)
		fmt.Fprintf(os.Stderr, "Rust workflows require a Cargo.toml with cleat-sdk and cleat-macro dependencies.\n")
		os.Exit(1)
	}

	// Determinism gate. The Go target runs the whole-program analysis in
	// runBuild before emitting anything; every other target reached its
	// builder through an early return and emitted an artifact with no
	// determinism checking at all (cleat#1770).
	//
	// It runs BEFORE the cargo lookup deliberately. runVetRust is pure Go and
	// needs no toolchain, so a crate with determinism errors is refused on a
	// machine that could not have compiled it either way. Refusing for the
	// real reason beats refusing for an incidental one -- see the comment on
	// the known-limit fixture in rust_build_refuses_nondeterminism_test.go for
	// what that distinction costs when it is missing.
	//
	// Note what this check is and is not. Since cleat#1811 it resolves `use`
	// declarations and matches the RESOLVED path, so grouped imports, nested
	// groups and `as` aliases are all seen -- but there is no type resolution,
	// so a METHOD call names no module and escapes. Passing it is therefore not
	// evidence of determinism; it is evidence that no path resolving to a
	// listed module is named in code. The fixture pair in that test states the
	// limit rather than leaving it implied, and
	// docs/contributor/design/rust-determinism-checker.md says why the limit is
	// where it is.
	if code := runVetRust(cargoDir); code != 0 {
		fmt.Fprintf(os.Stderr, "\nError: determinism check failed for %s -- no artifact was emitted.\n", cargoDir)
		fmt.Fprintf(os.Stderr, "Fix the errors above, or run 'cleat vet --lang rust %s' to see them again.\n", cargoDir)
		os.Exit(1)
	}

	// Check for cargo.
	if _, err := exec.LookPath("cargo"); err != nil {
		fmt.Fprintf(os.Stderr, "Error: cargo not found. Install Rust: https://rustup.rs\n")
		os.Exit(1)
	}

	fmt.Printf("  Compiling Rust WASM module (wasm32-unknown-unknown)...\n")
	cmd := exec.Command("cargo", "build", "--target", "wasm32-unknown-unknown", "--release")
	cmd.Dir = cargoDir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if channel != "" {
		cmd.Env = append(cmd.Env, "CLEAT_CHILD_BINDING_POLICY="+channel)
	}

	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: cargo build failed: %v\n", err)
		fmt.Fprintf(os.Stderr, "Make sure the wasm32-unknown-unknown target is installed:\n")
		fmt.Fprintf(os.Stderr, "  rustup target add wasm32-unknown-unknown\n")
		os.Exit(1)
	}

	// Locate the output .wasm file.
	crateName := extractCrateName(cargoToml)
	wasmBuildDir := filepath.Join(cargoDir, "target", "wasm32-unknown-unknown", "release")
	srcWasm := filepath.Join(wasmBuildDir, crateName+".wasm")

	if _, err := os.Stat(srcWasm); os.IsNotExist(err) {
		// Try to find any .wasm file in the build directory.
		entries, _ := os.ReadDir(wasmBuildDir)
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".wasm") {
				srcWasm = filepath.Join(wasmBuildDir, entry.Name())
				break
			}
		}
	}

	input, err := os.ReadFile(srcWasm)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: could not read WASM output: %v\n", err)
		fmt.Fprintf(os.Stderr, "Looked in: %s\n", wasmBuildDir)
		os.Exit(1)
	}

	// entryPoints is read from the "cleat_entry_points" custom section the
	// #[cleat_entry] proc macro itself emits at expansion (cleat#2113) --
	// authoritative, not a source-level guess: its presence is proof the
	// compiler saw every declared entry, so there is nothing left for a
	// regex to get wrong. See wasm.ReadEntryPointsSection and
	// crates/cleat-macro/src/entry.rs for how the section is assembled by
	// the linker from one static per #[cleat_entry] expansion.
	//
	// A missing section means a crate built against a cleat-sdk/cleat-macro
	// old enough to predate this mechanism -- refused rather than silently
	// falling back to source-level prediction, which would reopen exactly
	// the silent-miss risk this section exists to close.
	entryPoints, epErr := wasm.ReadEntryPointsSection(input)
	if epErr != nil {
		if errors.Is(epErr, wasm.ErrEntryPointsSectionMissing) {
			fmt.Fprintf(os.Stderr, "Error: rust build: the compiled .wasm carries no \"cleat_entry_points\" "+
				"section. This crate's cleat-macro dependency predates cleat#2113 and does not emit it. "+
				"Upgrade cleat-macro (and cleat-sdk) to a version that emits cleat_entry_points, then rebuild.\n")
		} else {
			fmt.Fprintf(os.Stderr, "Error: rust build: %v\n", epErr)
		}
		os.Exit(1)
	}
	// The other direction still matters: the section can only name what the
	// macro expanded over, and says nothing about whether the linker
	// actually kept the export alive under this crate's own LTO/strip
	// settings. See verifyEntryPointsAreExports's own doc comment.
	if verifyErr := verifyEntryPointsAreExports("rust", input, entryPoints); verifyErr != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", verifyErr)
		os.Exit(1)
	}

	// Inject cleat.metadata. Must pass wasm.Metadata.Validate(), which
	// `cleat deploy` runs and exits 1 on; see cleat#1077.
	scan, scanErr := scanRustPluginDeps(cargoDir)
	if scanErr != nil {
		fmt.Fprintf(os.Stderr, "Error: rust build: %v\n", scanErr)
		os.Exit(1)
	}
	if enriched, metaErr := wasm.WriteMetadata(input,
		nonGoMetadataWithScan(input, "rust", crateName, workflowVersion, entryPoints, scan)); metaErr == nil {
		input = enriched
	}

	dstWasm := filepath.Join(outDir, crateName+".wasm")
	if err := os.WriteFile(dstWasm, input, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "Error: writing WASM output: %v\n", err)
		os.Exit(1)
	}

	fi, _ := os.Stat(dstWasm)
	fmt.Printf("  Wrote %s (%s)\n", dstWasm, formatSize(fi.Size()))
}

// extractCrateName parses [package] name = "..." from a Cargo.toml.
func extractCrateName(cargoTomlPath string) string {
	data, err := os.ReadFile(cargoTomlPath)
	if err != nil {
		return "rust_workflow"
	}
	inPackage := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "[package]" {
			inPackage = true
			continue
		}
		if inPackage && strings.HasPrefix(line, "[") {
			break
		}
		if inPackage && strings.HasPrefix(line, "name") {
			parts := strings.SplitN(line, "=", 2)
			if len(parts) == 2 {
				name := strings.TrimSpace(parts[1])
				name = strings.Trim(name, "\"'")
				return strings.ReplaceAll(name, "-", "_")
			}
		}
	}
	return "rust_workflow"
}
