package main

import (
	"context"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/auth"
)

// cleat#4631: `cleatctl operator-key create --expires-in` past the limit every dialect can store is refused with the limit named, before a key is generated or
// a store is touched. The store here is nil: a create that reached it would panic, and the helper below would swallow that panic, so the test also checks that
// nothing was printed that looks like a created key.
func TestAnOperatorKeyThatWouldExpirePastTheLimitIsRefusedNamingIt(t *testing.T) {
	code := -1
	stdout, stderr := withExitPanicOutput(t, func() {
		orig := osExit
		defer func() { osExit = orig }()
		osExit = func(c int) { code = c; panic("EXIT") }
		operatorKeyCreate(context.Background(), (*auth.OperatorStore)(nil), []string{"--description", "a century", "--expires-in", "876000h"})
	})
	if code != 2 {
		t.Fatalf("the exit code = %d, want 2 (a usage error); stderr: %s", code, stderr)
	}
	for _, want := range []string{"--expires-in 876000h0m0s", "2038-01-01T00:00:00Z", "MySQL"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %s", want, stderr)
		}
	}
	if strings.Contains(stderr, "auth:") {
		t.Errorf("stderr leaks the package's error prefix: %s", stderr)
	}
	if strings.Contains(stdout, "cleat_op_") || strings.Contains(stdout, "key_id") {
		t.Errorf("something that looks like a created key was printed: %s", stdout)
	}
}
