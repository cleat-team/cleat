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

// SeedSpec is one host seed: a child or a promise created before the script runs, so a step that takes a handle takes an id that exists, or a lock
// a contended call finds held.
type SeedSpec struct {
	Kind, ID, State, Result, Error string
	// Holder is a `lock:` seed's holder label ("self", "other", or a workflow id). It is a label and not engine state: Acquire answers not-acquired
	// for any present key, whatever its holder (LockStore's comment).
	Holder string
	// InstantMs overrides the completion instant the runner writes for a terminal child. It exists for the self-test that proves the instant is
	// load-bearing; a case cannot set it, because `completed_at` is the runner's.
	InstantMs int64
}

// seedKinds is the closed set of seed kinds. A `lock:` key's NAME is the engine's key, which is why it may carry colons (`vo:order:o-1`): the
// engine's scope key is that string (engine/scope.go's scopeKeyOf), and a seed whose name differed from the key would seed a row nothing reads.
var seedKinds = []string{"child", "promise", "lock"}

// ParseSeeds reads a case's host.seed: keys `child:<id>`, `promise:<id>` and `lock:<key>`. A child or promise value is
// `{"state": ..., "result": ..., "error": ...}`; a lock value is `{"holder": ...}`, a distinct shape decoded into its own struct so that
// DisallowUnknownFields refuses a state on a lock and a holder on a child rather than accepting a field the kind has no meaning for.
func ParseSeeds(raw map[string]json.RawMessage) ([]SeedSpec, error) {
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []SeedSpec
	for _, key := range keys {
		kind, id, ok := strings.Cut(key, ":")
		if !ok || id == "" || !contains(seedKinds, kind) {
			return nil, fmt.Errorf("seed %q: key must be child:<id>, promise:<id> or lock:<key>", key)
		}
		if kind == "lock" {
			var body struct {
				Holder string `json:"holder"`
			}
			if err := strictSeed(key, raw[key], &body); err != nil {
				return nil, err
			}
			out = append(out, SeedSpec{Kind: kind, ID: id, Holder: body.Holder})
			continue
		}
		var body struct {
			State  string `json:"state"`
			Result string `json:"result"`
			Error  string `json:"error"`
		}
		if err := strictSeed(key, raw[key], &body); err != nil {
			return nil, err
		}
		allowed := map[string][]string{"child": {"running", "completed", "failed"}, "promise": {"pending", "resolved", "rejected"}}[kind]
		if !contains(allowed, body.State) {
			return nil, fmt.Errorf("seed %q: state %q, want one of %v", key, body.State, allowed)
		}
		out = append(out, SeedSpec{Kind: kind, ID: id, State: body.State, Result: body.Result, Error: body.Error})
	}
	return out, nil
}

// strictSeed decodes one seed body, refusing an unknown field and naming the seed.
func strictSeed(key string, raw json.RawMessage, dst any) error {
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return fmt.Errorf("seed %q: %w (completed_at is the runner's, not the case's)", key, err)
	}
	return nil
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
// Verify exists and why a run never starts on Apply alone. A `lock:` seed with no store is a case error, not a silent skip: the case selected a
// contended key and the run would acquire it.
func Apply(seeds []SeedSpec, promises *PromiseStore, children *ChildStore, locks *LockStore) error {
	for _, s := range seeds {
		switch {
		case s.Kind == "lock":
			if locks == nil {
				return fmt.Errorf("seed lock:%s: the case seeds a held lock and builds no lock store (select it with host.stores [\"lock\"] or any lock: seed)", s.ID)
			}
			locks.SetHeld(s.ID, s.Holder)
		case s.Kind == "promise":
			if promises == nil {
				return fmt.Errorf("seed promise:%s: the case seeds a promise and builds no promise store (it selects no-promise-store)", s.ID)
			}
			promises.Put(promises.Workflow(), s.ID, s.State, s.Result, s.Error)
		case s.State == "running":
			children.SeedRunning(s.ID)
		default:
			children.Complete(s.ID, s.State == "failed", s.Result, s.Error, completionInstant(s))
		}
	}
	return nil
}

// ReadBackOptions is the self-test's switch: SkipInstantCheck lets a run proceed past a missing or late completion instant so the downstream value
// can be observed. A real run never sets it.
type ReadBackOptions struct{ SkipInstantCheck bool }

// Verify reads every seed back through every read the engine makes of it, and returns Unmeasured when any answer is not the declared state. A child
// is read through both of PollChild's reads, GetChildResult and GetChildCompletedAtMs (a completed child with no instant answers `failed`, so the
// outcome alone proves nothing); a promise through GetPromise under the store's workflow; a lock through the read the engine's own acquisition
// makes — an Acquire on that key, which must answer not-acquired.
func Verify(ctx context.Context, seeds []SeedSpec, promises *PromiseStore, children *ChildStore, locks *LockStore, opts ReadBackOptions) *Unmeasured {
	workflow := "w"
	if promises != nil {
		workflow = promises.Workflow()
	}
	for _, s := range seeds {
		if s.Kind == "lock" {
			if locks == nil {
				return &Unmeasured{fmt.Sprintf("seed lock:%s: no lock store to read it back from", s.ID)}
			}
			// The read is the engine's own: a scope's acquisition on this key, which must answer not-acquired. It is the read-back and not an
			// access of the run, so the store's log is detached for it: a Verify that wrote a `lock.acquire` would put an access in the log that
			// no step made, and a case asserting `lock: []` would fail on the runner's own read.
			acquired, err := locks.acquireUnlogged(s.ID, workflow)
			switch {
			case err != nil:
				return &Unmeasured{fmt.Sprintf("seed lock:%s: AcquireConcurrencyKey: %v", s.ID, err)}
			case acquired:
				return &Unmeasured{fmt.Sprintf("seed lock:%s read back unheld, declared held", s.ID)}
			}
			continue
		}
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
