//go:build cgo

package runner

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestOpTableMatchesTheSurface(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	surface, err := LoadSurface(context.Background(), root)
	if err != nil {
		if _, lookErr := exec.LookPath("python3"); lookErr != nil && os.Getenv("CLEAT_REQUIRE_TOOLCHAINS") == "" {
			t.Skip("python3 is not installed: the surface check imports scripts/sdk-host-call-coverage.py")
		}
		t.Fatal(err)
	}
	assertViolations(t, CheckOpTable(OpTable, surface))
	// Known positives, so a check that never looks cannot read clean.
	cases := []struct {
		name  string
		table map[string][]OpRow
		want  string
	}{
		{"a typo", map[string][]OpRow{"go": {{Op: "call", Method: "DurableCal"}}}, "method DurableCal (go, op call) is not in the surface scripts/sdk-host-call-coverage.py computes"},
		{"composite without the declaration", map[string][]OpRow{"go": {{Op: "side_effect_recorded", Method: "SideEffectRecorded"}}},
			"method SideEffectRecorded (go, op side_effect_recorded) is not in the surface; it is in COMPOSITE_ONLY_ADAPTER_FIELDS: declare composite-only"},
		{"composite typo", map[string][]OpRow{"go": {{Op: "side_effect_recorded", Method: "SideEffect", CompositeOnly: "SideEffectRecordd", Reason: "the lookup SideEffect makes first"}}},
			"SideEffectRecordd (go, op side_effect_recorded) is not in COMPOSITE_ONLY_ADAPTER_FIELDS"},
		{"composite on another SDK", map[string][]OpRow{"python": {{Op: "side_effect_recorded", Method: "side_effect", CompositeOnly: "SideEffectRecorded", Reason: "the lookup SideEffect makes first"}}},
			"composite-only applies only to an SDK whose surface subtracts that set (go), not python"},
		{"composite without a reason", map[string][]OpRow{"go": {{Op: "side_effect_recorded", Method: "SideEffect", CompositeOnly: "SideEffectRecorded"}}},
			"needs a reason of at least 16 characters"},
		{"an SDK the script does not measure", map[string][]OpRow{"typescript": {{Op: "call", Method: "call"}}}, "n/a: typescript is not measured by scripts/sdk-host-call-coverage.py"},
		{"a python typo", map[string][]OpRow{"python": {{Op: "call", Method: "Call"}}}, "method Call (python, op call) is not in the surface scripts/sdk-host-call-coverage.py computes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { assertViolations(t, CheckOpTable(c.table, surface), c.want) })
	}
}

// TestOpTableRowsAreTheGuestsArms: every op the table lists has an arm in the guest and every NoArm op has none, and each op is in the call table.
func TestOpTableRowsAreTheGuestsArms(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(root + "/" + GoGuestPath + "/workflow.go")
	if err != nil {
		t.Fatal(err)
	}
	arms := string(src)
	for _, row := range OpTable["go"] {
		if !strings.Contains(arms, `"`+row.Op+`"`) || !strings.Contains(arms, "h."+row.Method+"(") {
			t.Errorf("op %s has no arm calling h.%s in the guest", row.Op, row.Method)
		}
	}
	for _, op := range NoArm["go"] {
		if strings.Contains(arms, "case \""+op+"\"") || strings.Contains(arms, ", \""+op+"\"") {
			t.Errorf("op %s must have no arm in the Go guest (section 3.4), and the guest has one", op)
		}
	}
	rows := OpTable["go"]
	if !slices.ContainsFunc(rows, func(r OpRow) bool { return r.CompositeOnly == "SideEffectRecorded" }) {
		t.Error("side_effect_recorded must be declared composite-only")
	}
}

// TestPythonOpTableRowsAreTheGuestsArms: every python op the table lists has an arm in the python guest, and that arm calls the table's method
// with an `h.<method>(` call -- the same pattern scripts/sdk-host-call-coverage.py reads for Python. A row with no arm, or an arm calling another
// method, is a table that describes a guest nobody wrote.
func TestPythonOpTableRowsAreTheGuestsArms(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(root + "/" + PythonGuestPath + "/workflow.py")
	if err != nil {
		t.Fatal(err)
	}
	arms := string(src)
	for _, row := range OpTable["python"] {
		if !strings.Contains(arms, `"`+row.Op+`"`) || !strings.Contains(arms, "h."+row.Method+"(") {
			t.Errorf("op %s has no arm calling h.%s in the python guest", row.Op, row.Method)
		}
	}
	for _, op := range NoArm["python"] {
		if strings.Contains(arms, `"`+op+`"`) {
			t.Errorf("op %s must have no arm in the python guest (section 3.4), and the guest has one", op)
		}
	}
}
