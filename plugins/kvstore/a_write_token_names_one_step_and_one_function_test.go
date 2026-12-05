package kvstore

// The dedup token names ONE step of ONE function of ONE run of ONE tenant
// (design 5.4). This is a unit test: it proves the derivation, not the table.

import (
	"encoding/hex"
	"testing"

	"github.com/google/uuid"
)

func TestAWriteTokenNamesOneStepAndOneFunction(t *testing.T) {
	tidA, tidB := uuid.New(), uuid.New()

	base := writeToken(tidA, "put", "wf-1", "run-1", 3)

	if len(base) != 64 {
		t.Fatalf("token is %d characters (%q), want 64 (a SHA-256 hex digest)", len(base), base)
	}
	if _, err := hex.DecodeString(base); err != nil {
		t.Fatalf("token %q is not hex: %v", base, err)
	}
	if again := writeToken(tidA, "put", "wf-1", "run-1", 3); again != base {
		t.Fatalf("identical input produced two tokens: %q and %q", base, again)
	}

	cases := []struct {
		name string
		got  string
	}{
		{"a different tenant", writeToken(tidB, "put", "wf-1", "run-1", 3)},
		{"a different function at the same step", writeToken(tidA, "delete", "wf-1", "run-1", 3)},
		{"a different workflow", writeToken(tidA, "put", "wf-2", "run-1", 3)},
		{"a different run", writeToken(tidA, "put", "wf-1", "run-2", 3)},
		{"a different step", writeToken(tidA, "put", "wf-1", "run-1", 4)},
	}
	for _, tc := range cases {
		if tc.got == base {
			t.Errorf("%s produced the same token as the base case (%q); it must not", tc.name, base)
		}
	}
}
