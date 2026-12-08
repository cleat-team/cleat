package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4545. classifyDeployError is pure, so every arm is testable without a store.
// The fifth arm (ok=false) is the control: a classifier that claimed every error would
// turn the handler's 500 path into a wrong status for any unrelated failure.
func TestClassifyDeployError(t *testing.T) {
	t.Run("the no-op is 200 with the digest", func(t *testing.T) {
		c, ok := classifyDeployError(&engine.WorkflowDefUnchangedError{Name: "wf", Version: 3, Digest: "digest-1"})
		if !ok {
			t.Fatal("classifyDeployError did not claim the no-op; the handler would answer 500")
		}
		if c.Status != http.StatusOK {
			t.Errorf("status = %d, want 200: the no-op is a success", c.Status)
		}
		if c.Body["status"] != "unchanged" || c.Body["name"] != "wf" || c.Body["version"] != 3 || c.Body["source_digest"] != "digest-1" {
			t.Errorf("body = %v, want status=unchanged name=wf version=3 source_digest=digest-1", c.Body)
		}
		if c.LogMsg == "" {
			t.Error("LogMsg is empty; the handler logs it")
		}
	})

	t.Run("the no-op omits an empty digest rather than sending one", func(t *testing.T) {
		c, ok := classifyDeployError(&engine.WorkflowDefUnchangedError{Name: "wf", Version: 1})
		if !ok {
			t.Fatal("classifyDeployError did not claim the no-op")
		}
		if _, present := c.Body["source_digest"]; present {
			t.Errorf("body = %v carries source_digest for an empty digest", c.Body)
		}
	})

	t.Run("a wrapped no-op is still a no-op", func(t *testing.T) {
		wrapped := fmt.Errorf("deploy: %w", &engine.WorkflowDefUnchangedError{Name: "wf", Version: 1, Digest: "d"})
		if c, ok := classifyDeployError(wrapped); !ok || c.Status != http.StatusOK {
			t.Fatalf("a wrapped no-op classified as %+v, ok=%v; want 200", c, ok)
		}
	})

	t.Run("the four refusals stay 409 with their own bodies", func(t *testing.T) {
		cases := []struct {
			name    string
			err     error
			wantSub string
		}{
			{"open runs keeps the higher-version hint", &engine.WorkflowDefInUseError{Name: "wf", Version: 1, OpenRuns: 2}, "higher --version"},
			{"deploy in progress", &engine.WorkflowDefDeployInProgressError{Name: "wf", Version: 1, Waited: time.Second}, "cross-shard deploy lock"},
			{"library member", &engine.WorkflowDefIsLibraryMemberError{Name: "wf", Version: 1, Library: "acme-lib"}, "immutable"},
			{"name under a library prefix", &engine.WorkflowNameUnderLibraryPrefixError{Name: "acme-lib.wf", Library: "acme-lib"}, "acme-lib"},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				got, ok := classifyDeployError(c.err)
				if !ok {
					t.Fatalf("classifyDeployError did not claim %T; the handler would answer 500", c.err)
				}
				if got.Status != http.StatusConflict {
					t.Errorf("status = %d, want 409", got.Status)
				}
				msg, _ := got.Body["error"].(string)
				if !strings.Contains(msg, c.wantSub) {
					t.Errorf("body error %q does not mention %q", msg, c.wantSub)
				}
			})
		}
	})

	t.Run("control: any other error is not claimed", func(t *testing.T) {
		if c, ok := classifyDeployError(errors.New("disk on fire")); ok {
			t.Fatalf("an unrelated error was claimed as %+v; the handler's 500 path must stay reachable", c)
		}
	})
}
