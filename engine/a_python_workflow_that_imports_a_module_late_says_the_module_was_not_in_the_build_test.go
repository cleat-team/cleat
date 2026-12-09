//go:build cgo

package engine

import (
	"errors"
	"strings"
	"testing"
)

// The two phrases the hint is asserted by. They are literals here and not
// moduleNotFoundHint, on purpose: a test that compares against the constant cannot
// notice the hint being reworded into nonsense.
const (
	hintPhraseBuilt    = "not imported when the component was built"
	hintPhraseTopLevel = "top level of the workflow module"
)

// TestAPythonWorkflowThatImportsAModuleLateSaysTheModuleWasNotInTheBuild is
// cleat#4356. A componentize-py component carries only the modules imported when
// it was built, so a module a workflow first imports inside a function body is
// missing at run time. The guest's text names the module (`No module named
// 'colorsys'`) and nothing says why it is missing, which no amount of reading the
// workflow shows. The run's error now adds one sentence saying so.
//
// A REAL Python workflow, built through the same helper as the raises tests and
// run on wasmtime: what is being tested is what the component does NOT contain,
// which only a built component can show. The guest's own text must survive
// verbatim and come first; the hint is an addition after it.
func TestAPythonWorkflowThatImportsAModuleLateSaysTheModuleWasNotInTheBuild(t *testing.T) {
	_, _, _, err := pythonExecuteFixture(t, "wf-python-late-import",
		"../../engine/testdata/pymissingmodule/late_import_workflow.py", "late_import")

	if err == nil {
		t.Fatalf("the late-import fixture did not fail the run, so this test proves nothing. " +
			"The fixture imports colorsys inside a function body and relies on it not being in the component; " +
			"colorsys may have entered python-sdk/cleat_sdk/_stdlib_preload.py. Pick a stdlib module that is not there.")
	}
	msg := err.Error()

	const guestText = "ModuleNotFoundError: No module named 'colorsys'"
	if !strings.Contains(msg, guestText) {
		t.Errorf("the run's error does not carry the guest's own text %q verbatim: %v", guestText, err)
	}
	for _, phrase := range []string{hintPhraseBuilt, hintPhraseTopLevel} {
		if !strings.Contains(msg, phrase) {
			t.Errorf("the run's error does not carry the hint phrase %q, so a reader is not told why the module is missing: %v", phrase, err)
		}
	}
	// The hint is an addition AFTER the guest's text, never a replacement.
	if i, j := strings.Index(msg, "No module named 'colorsys'"), strings.Index(msg, hintPhraseBuilt); i < 0 || j <= i {
		t.Errorf("the hint does not follow the guest's text (guest text at %d, hint at %d): %v", i, j, err)
	}
	// The guest reported this itself; the module did not fault.
	var guestErr *GuestReturnedError
	if !errors.As(err, &guestErr) {
		t.Errorf("the failure is not marked as one the guest reported (GuestReturnedError): %v", err)
	}
	if strings.Contains(msg, "wasm trap") {
		t.Errorf("the failure is labelled a wasm trap, which sends a reader hunting a memory fault: %v", err)
	}
}

// TestAPythonWorkflowThatRaisesSomethingElseCarriesNoModuleHint is the other
// half of cleat#4356: the hint is for a missing module and nothing else. A
// workflow that raises ValueError("boom") keeps its failure text exactly, with
// no sentence about imports.
//
// A sibling of TestAPythonWorkflowThatRaisesFailsTheRun and not an edit to it,
// so that test stays the untouched control.
func TestAPythonWorkflowThatRaisesSomethingElseCarriesNoModuleHint(t *testing.T) {
	_, _, _, err := pythonExecuteFixture(t, "wf-python-raises-other", "raises_workflow.py", "raises")

	if err == nil {
		t.Fatalf("a Python workflow that raised ValueError(\"boom\") did not fail the run")
	}
	msg := err.Error()
	if !strings.Contains(msg, "ValueError") || !strings.Contains(msg, "boom") {
		t.Errorf("the run failed, but its error does not carry the exception's type and message: %v", err)
	}
	for _, phrase := range []string{hintPhraseBuilt, hintPhraseTopLevel, "(hint:"} {
		if strings.Contains(msg, phrase) {
			t.Errorf("a workflow that did not raise ModuleNotFoundError got the module hint (%q): %v", phrase, err)
		}
	}
}

// TestWithModuleNotFoundHintKeepsTheGuestTextAndAddsOnlyForModuleNotFound pins
// the helper's rule with no toolchain, so it runs in every CI job, including those
// where the two tests above skip. The hint is added when the guest raised
// ModuleNotFoundError, and never otherwise; the guest's text is always the
// verbatim prefix.
//
// The two "mentions it" rows pin a decision: the match is on the exception's
// type, the prefix of the guest's text, and not on the name appearing anywhere.
// A workflow that catches a ModuleNotFoundError and raises something else around
// it did not fail on a missing module, and a hint telling its author to move an
// import would be wrong. A later loosening to "contains" fails these rows.
func TestWithModuleNotFoundHintKeepsTheGuestTextAndAddsOnlyForModuleNotFound(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		hint     bool
	}{
		{"a missing module", "ModuleNotFoundError: No module named 'x'", true},
		{"a missing module with no message", "ModuleNotFoundError", true},
		{"an unrelated exception", "ValueError: boom", false},
		{"a sibling import failure", "ImportError: cannot import name 'y'", false},
		{"an empty failure", "", false},
		{"another type that mentions it", "RuntimeError: wrapped ModuleNotFoundError: No module named 'x'", false},
		{"a message that mentions it", "ValueError: while handling ModuleNotFoundError", false},
		{"a type that merely starts with its name", "ModuleNotFoundErrorish: no", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := withModuleNotFoundHint(tc.in)
			if !strings.HasPrefix(out, tc.in) {
				t.Fatalf("the guest's text is not the verbatim prefix of the result: in=%q out=%q", tc.in, out)
			}
			if !tc.hint {
				if out != tc.in {
					t.Errorf("a failure that is not ModuleNotFoundError was changed: in=%q out=%q", tc.in, out)
				}
				return
			}
			if len(out) <= len(tc.in) {
				t.Fatalf("ModuleNotFoundError was not given the hint: in=%q out=%q", tc.in, out)
			}
			for _, phrase := range []string{hintPhraseBuilt, hintPhraseTopLevel} {
				if !strings.Contains(out, phrase) {
					t.Errorf("the hint does not carry %q: %q", phrase, out)
				}
			}
		})
	}
}
