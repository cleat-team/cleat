//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// Unmeasured is the third outcome (section 7.4): a precondition failed, so the tuple says nothing about the SDK. It is never a pass and never a
// failure of the thing under test, and a ledger entry may not name it.
type Unmeasured struct{ Reason string }

func (u *Unmeasured) Error() string { return "UNMEASURED: " + u.Reason }

// SeedSpec is one host seed: a child or a promise created before the script runs, so a step that takes a handle takes an id that exists.
type SeedSpec struct {
	Kind, ID, State, Result, Error string
	// InstantMs overrides the completion instant the runner writes for a terminal child. It exists for the self-test that proves the instant is
	// load-bearing; a case cannot set it, because `completed_at` is the runner's.
	InstantMs int64
}

// ParseSeeds reads a case's host.seed: keys `child:<id>` and `promise:<id>`, values `{"state": ..., "result": ..., "error": ...}`.
func ParseSeeds(raw map[string]json.RawMessage) ([]SeedSpec, error) {
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []SeedSpec
	for _, key := range keys {
		kind, id, ok := strings.Cut(key, ":")
		if !ok || id == "" || (kind != "child" && kind != "promise") {
			return nil, fmt.Errorf("seed %q: key must be child:<id> or promise:<id>", key)
		}
		var body struct {
			State  string `json:"state"`
			Result string `json:"result"`
			Error  string `json:"error"`
		}
		d := json.NewDecoder(strings.NewReader(string(raw[key])))
		d.DisallowUnknownFields()
		if err := d.Decode(&body); err != nil {
			return nil, fmt.Errorf("seed %q: %w (completed_at is the runner's, not the case's)", key, err)
		}
		allowed := map[string][]string{"child": {"running", "completed", "failed"}, "promise": {"pending", "resolved", "rejected"}}[kind]
		if !contains(allowed, body.State) {
			return nil, fmt.Errorf("seed %q: state %q, want one of %v", key, body.State, allowed)
		}
		out = append(out, SeedSpec{Kind: kind, ID: id, State: body.State, Result: body.Result, Error: body.Error})
	}
	return out, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// completionInstant is the instant the runner gives a terminal child: a second before S0, so the parent's durable clock has already passed it.
func completionInstant(s SeedSpec) int64 {
	if s.InstantMs != 0 {
		return s.InstantMs
	}
	return S0 - 1000
}

// Apply writes the seeds into the boundary fakes. It is not the read-back: a fake that drops a write answers Apply without complaint, which is why
// Verify exists and why a run never starts on Apply alone.
func Apply(seeds []SeedSpec, promises *PromiseStore, children *ChildStore) {
	for _, s := range seeds {
		switch {
		case s.Kind == "promise":
			promises.Put(promises.Workflow(), s.ID, s.State, s.Result, s.Error)
		case s.State == "running":
			children.SeedRunning(s.ID)
		default:
			children.Complete(s.ID, s.State == "failed", s.Result, s.Error, completionInstant(s))
		}
	}
}

// ReadBackOptions is the self-test's switch: SkipInstantCheck lets a run proceed past a missing or late completion instant so the downstream value
// can be observed. A real run never sets it.
type ReadBackOptions struct{ SkipInstantCheck bool }

// Verify reads every seed back through every read the engine makes of it, and returns Unmeasured when any answer is not the declared state. A child
// is read through both of PollChild's reads, GetChildResult and GetChildCompletedAtMs (a completed child with no instant answers `failed`, so the
// outcome alone proves nothing); a promise through GetPromise under the store's workflow.
func Verify(ctx context.Context, seeds []SeedSpec, promises *PromiseStore, children *ChildStore, opts ReadBackOptions) *Unmeasured {
	for _, s := range seeds {
		if s.Kind == "promise" {
			status, result, _, err := promises.GetPromise(ctx, promises.Workflow(), s.ID)
			switch {
			case err != nil:
				return &Unmeasured{fmt.Sprintf("seed %s: GetPromise: %v", s.ID, err)}
			case status != s.State:
				return &Unmeasured{fmt.Sprintf("seed %s read back %s, declared %s", s.ID, status, s.State)}
			case s.State == "resolved" && result != s.Result:
				return &Unmeasured{fmt.Sprintf("seed %s read back result %q, declared %q", s.ID, result, s.Result)}
			}
			continue
		}
		out, err := children.GetChildResult(ctx, s.ID)
		if err != nil {
			return &Unmeasured{fmt.Sprintf("seed %s: GetChildResult: %v", s.ID, err)}
		}
		got := "running"
		switch {
		case out.Completed && out.Failed:
			got = "failed"
		case out.Completed:
			got = "completed"
		}
		if got != s.State {
			return &Unmeasured{fmt.Sprintf("seed %s read back %s, declared %s", s.ID, got, s.State)}
		}
		if s.State == "running" || opts.SkipInstantCheck {
			continue
		}
		at, ok, err := children.GetChildCompletedAtMs(ctx, s.ID)
		switch {
		case err != nil:
			return &Unmeasured{fmt.Sprintf("seed %s: GetChildCompletedAtMs: %v", s.ID, err)}
		case !ok:
			return &Unmeasured{fmt.Sprintf("seed %s: GetChildCompletedAtMs ok=false, want S0-1000", s.ID)}
		case at > S0:
			return &Unmeasured{fmt.Sprintf("seed %s completes after S0 (%d > %d)", s.ID, at, S0)}
		}
	}
	return nil
}

// ResolveFrom answers a `$from <path>` reference: the value of an earlier step, which exists only when that step's outcome is `ok`. A step that
// raised (or was unsupported, interrupted, timed out) produced no value, so the tuple that reads it measured nothing about the step that took it and
// is UNMEASURED, `$from 0` named, never passed and never failed.
func ResolveFrom(steps []guard.StepResult, path string) *Unmeasured {
	for _, s := range steps {
		if s.Path != path {
			continue
		}
		if s.Outcome != guard.OK {
			return &Unmeasured{fmt.Sprintf("`$from %s` is not ok: step %s ended %s", path, path, s.Outcome)}
		}
		return nil
	}
	return &Unmeasured{fmt.Sprintf("`$from %s` names a step that did not run", path)}
}
