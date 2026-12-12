package main

import (
	"errors"
	"testing"
)

func TestSuiteDatabaseFate(t *testing.T) {
	name := map[suiteDatabaseFate]string{
		dropSuiteDatabases:    "dropSuiteDatabases",
		keepBecauseExitCode:   "keepBecauseExitCode",
		keepBecauseUnmeasured: "keepBecauseUnmeasured",
	}
	var zero suiteDatabaseFate
	if zero == dropSuiteDatabases {
		t.Errorf("the zero verdict is %s; it must be a keep", name[zero])
	}
	for _, c := range []struct {
		code       int
		unmeasured bool
		want       suiteDatabaseFate
	}{
		{0, false, dropSuiteDatabases},
		{1, false, keepBecauseExitCode},
		{2, false, keepBecauseExitCode},
		{0, true, keepBecauseUnmeasured},
		{1, true, keepBecauseUnmeasured},
	} {
		if got := suiteDatabaseFateFor(c.code, c.unmeasured); got != c.want {
			t.Errorf("suiteDatabaseFateFor(%d, %v) = %s, want %s", c.code, c.unmeasured, name[got], name[c.want])
		}
	}
}

// finishGuarded gets the drop as a parameter so this can run without a
// database, and without touching the package's real handed-out set.
func TestFinishGuardedDropsOnlyOnADropVerdictAndKeepsTheExitCode(t *testing.T) {
	for _, c := range []struct {
		name       string
		code       int
		unmeasured bool
		dropErr    error
		wantDrops  int
	}{
		{"passed_and_measured", 0, false, nil, 1},
		{"drop_fails_exit_code_unchanged", 0, false, errors.New("boom"), 1},
		{"failed_run_is_kept", 3, false, nil, 0},
		{"unmeasured_run_is_kept", 0, true, nil, 0},
		{"failed_and_unmeasured_is_kept", 3, true, nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			drops := 0
			got := finishGuarded(c.code, c.unmeasured, func() error { drops++; return c.dropErr })
			if got != c.code {
				t.Errorf("finishGuarded returned %d, want %d unchanged", got, c.code)
			}
			if drops != c.wantDrops {
				t.Errorf("drop called %d times, want %d", drops, c.wantDrops)
			}
		})
	}
}
