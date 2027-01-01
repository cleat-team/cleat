//go:build cgo

package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// wakeKeySettles is the closed set of `wake` block keys, and the seed kind each settlement names. `deliver_signal`, `enqueue_update` and `advance_clock` are not
// settlements of a seed: a signal is not seeded (`host.signals.deliveries` and the wake are its two sources), an update request is queued by the wake, and the clock is the runner's. The
// design's replay table (cross-sdk-conformance.md §3.5) names the four expectations; the key set is the contract's and is what S4c writes against.
var wakeKeySettles = map[string]string{
	"complete_child":  "child",
	"fail_child":      "child",
	"resolve_promise": "promise",
	"reject_promise":  "promise",
	// free_lock is named for what the RUNNER does (frees a seeded key), not for a guest call: `release_lock` is already the step op of
	// durable-release-lock, and a wake block that said it would read as the guest releasing.
	"free_lock": "lock",
}

// wakeUpdate is one request of an `enqueue_update` wake key: an update request the runner queues between the fresh run and the replay, so the replay
// meets a pending update that the fresh run's own poll did not (cleat#5183). RequestID and Name are required; the payload is the request's own text.
type wakeUpdate struct {
	RequestID string `json:"request_id"`
	Name      string `json:"name"`
	Payload   string `json:"payload"`
}

// parseWakeUpdates reads an enqueue_update value, a single object or a list of them, strictly (the settlements' shape, read off the first byte).
func parseWakeUpdates(raw json.RawMessage) ([]wakeUpdate, error) {
	var list []wakeUpdate
	if trimmed := bytes.TrimSpace(raw); len(trimmed) != 0 && trimmed[0] == '[' {
		if err := strictJSON(raw, &list); err != nil {
			return nil, fmt.Errorf("wake enqueue_update: %w", err)
		}
	} else {
		var one wakeUpdate
		if err := strictJSON(raw, &one); err != nil {
			return nil, fmt.Errorf("wake enqueue_update: %w", err)
		}
		list = []wakeUpdate{one}
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("wake enqueue_update: the list is empty, so it queues nothing")
	}
	for _, u := range list {
		if strings.TrimSpace(u.RequestID) == "" || strings.TrimSpace(u.Name) == "" {
			return nil, fmt.Errorf("wake enqueue_update: an update needs a request_id and a name (got request_id %q, name %q), and a request with neither is not one the engine can complete", u.RequestID, u.Name)
		}
	}
	return list, nil
}

// wakeSettlement is one object of a settlement list. The guard's wakeSettlements reads the same `name`, and the contract pins the same
// single-or-list shape; the other fields are the ones a settlement may carry (a result for a completed child, a message for a failure).
type wakeSettlement struct {
	Name   string `json:"name"`
	Result string `json:"result"`
	Error  string `json:"error"`
}

// wakeRules is what distinguishes one wake-shaped mode from another. The `wake` replay mode's rules are the strict ones; the g2 scaffold
// mode's are looser in exactly two places, neither of which weakens the wake mode.
type wakeRules struct {
	// RequireReplayBlock refuses a case with no replay block. The wake mode sets it because effectsOf reads a wake tuple's effects from
	// replay.effects and would otherwise silently compare the fresh half's want.effects. A g2 case has no replay block at all
	// (guard/modes.go:32 requires only a wake block), so g2 clears it.
	RequireReplayBlock bool
	// MustBeWake refuses a replay.expect other than `wake`. g2 clears it and refuses a replay block outright: a g2 case's second half is a
	// replay of the g1 script, so a stated block would be dropped rather than run.
	MustBeWake bool
	// RefuseReplayBlock refuses a case that states a replay block at all. g2 sets it: its second half replays the g1 script unchanged, and a
	// stated block (steps or expect) would be dropped rather than run.
	RefuseReplayBlock bool
	// RefuseFreshAlias refuses `equal_across: fresh`: the fresh half of a wake pair suspends and writes no outcomes, so the relation would
	// compare against nothing. Both modes set it.
	RefuseFreshAlias bool
}

var (
	wakeModeRules = wakeRules{RequireReplayBlock: true, MustBeWake: true, RefuseFreshAlias: true}
	g2ModeRules   = wakeRules{RefuseReplayBlock: true, RefuseFreshAlias: true}
)

// runWake runs one wake tuple: the fresh half on a store set the replay shares, the case's wake block applied to that set, and the replay over the
// history the fresh run wrote. The two halves are one ReplayRun, so the caller observes them the way it observes a replay.
//
// The wake half's access mark is the fresh half's log length, so Observed.Accesses on the replay are the accesses the replay made and not the
// fresh run's: the whole point of the mode is that the replay answers where the fresh run suspended, and an effects block that still held the fresh
// run's accesses could not say so.
func (e *Env) runWake(ctx context.Context, c guard.Case, steps []guard.Step, nonce string) (ReplayRun, *Unmeasured, error) {
	return e.runWakeRules(ctx, c, steps, nonce, wakeModeRules, 0)
}

// runWakeRules is runWake with the mode's own rules and an optional clock offset. g2 passes g2ModeRules and one hour (the rule test's clock, so
// a `durable-sleep(60000)` has elapsed); the wake replay mode passes the strict rules and zero, taking the offset from the case's advance_clock.
func (e *Env) runWakeRules(ctx context.Context, c guard.Case, steps []guard.Step, nonce string, rules wakeRules, advanceMs int64) (ReplayRun, *Unmeasured, error) {
	var out ReplayRun
	// A wake tuple's effects live on the replay block (effectsOf reads them there), so a case with no replay block has no block to assert, and the
	// tuple would silently fall back to the fresh half's want.effects. The design's replay table (cross-sdk-conformance.md §3.5) pairs `wake` with the
	// replay block; refuse by name rather than compare the wrong block.
	if rules.RequireReplayBlock && c.Replay == nil {
		return out, &Unmeasured{"a wake case needs a replay block: its second half's effects are replay.effects, and without one the tuple would compare the fresh half's want.effects"}, nil
	}
	if rules.RefuseReplayBlock && c.Replay != nil {
		return out, &Unmeasured{"a g2 case may not state a replay block: its second half replays the g1 script unchanged, so a stated block would be dropped rather than run"}, nil
	}
	if c.Replay != nil {
		// A wake case may not state `replay.steps`: the mode's whole point is that the replay runs the FRESH history unchanged, over the script the
		// fresh half ran, so a variant would contradict the mode and — because the tuple arm keeps `steps = freshSteps` and the guard swaps to
		// replay paths only for `expect: replay` — pass the tree check and then vanish without a word. Refuse it by name, as the arm already refuses a
		// missing replay block and `equal_across: fresh`.
		if c.Replay.Steps != nil {
			return out, &Unmeasured{"a wake case may not state replay.steps: the replay runs the fresh history unchanged, so a variant would be dropped rather than run"}, nil
		}
		mode, err := replayMode(c.Replay)
		if err != nil {
			return out, &Unmeasured{err.Error()}, nil
		}
		switch {
		case rules.MustBeWake && mode != Wake:
			return out, &Unmeasured{fmt.Sprintf("a wake tuple's replay.expect is %q: a wake case states expect wake, and any other replay is run by the replay mode", c.Replay.Expect)}, nil
		}
	}
	// A wake case may not state `equal_across: fresh`: the fresh half of a wake tuple SUSPENDS at the call the wake settles, and a stopped run
	// writes no outcome list, so there would be nothing to compare the replay's value with and the relation would pass on zero evidence. Widening
	// the comparison to wake tuples would make it vacuous rather than measured, so the arm refuses the case by name instead.
	if rules.RefuseFreshAlias {
		for _, want := range c.Want.Outcomes {
			if slices.Contains(want.EqualAcross, "fresh") {
				return out, &Unmeasured{"a wake case may not state equal_across fresh: its fresh half suspends and writes no outcomes, so the relation would compare against nothing"}, nil
			}
		}
	}
	block, err := parseHost(c.Host)
	if err != nil {
		return out, nil, err
	}
	seeds, err := ParseSeeds(c.Host.SeedValues)
	if err != nil {
		return out, nil, err
	}
	// The wake is validated before the seeds take their case-derived ids: a wake names a seed by the name the case wrote, which is what the
	// reader of the case file and the guard's wakeSettlements see, and SeedID is the runner's own translation of it.
	clockMs, err := validateWake(c.Wake, seeds)
	if err != nil {
		return out, nil, err
	}
	if advanceMs > clockMs {
		clockMs = advanceMs
	}
	for i := range seeds {
		seeds[i].ID = seedID(c.ID, seeds[i])
	}
	st := e.newStores(block, seeds)
	args := scriptInput(nonce, false, steps)
	freshIn, u, err := e.fixtureOver(ctx, block, c.ID, seeds, args, nonce, nil, st, true)
	if err != nil {
		return out, nil, err
	}
	if u != nil {
		return out, u, nil
	}
	fresh, err := Run(ctx, e.Wasm, freshIn)
	if err != nil {
		return out, nil, err
	}
	out.Fresh = fresh
	if err := applyWake(c.Wake, st, c.ID, clockMs); err != nil {
		return out, nil, err
	}
	replayIn, u, err := e.fixtureOver(ctx, block, c.ID, seeds, args, nonce, nil, st, false)
	if err != nil {
		return out, nil, err
	}
	if u != nil {
		return out, u, nil
	}
	replayIn.History = fresh.History
	replayIn.WakeMs = clockMs
	replayIn.AccessMark = st.Log.Mark()
	replay, err := Run(ctx, e.Wasm, replayIn)
	if err != nil {
		return out, nil, err
	}
	out.Replay = replay
	return out, nil, nil
}

// validateWake checks the wake block against the case's seeds and returns the clock offset it asks for. Every key must be one the runner has; a
// settlement must name a seed the case declared, of the kind the key settles; deliver_signal must carry a name; enqueue_update must carry a request_id and a name; advance_clock must carry a
// non-negative ms.
func validateWake(wake map[string]json.RawMessage, seeds []SeedSpec) (int64, error) {
	var clockMs int64
	byName := make(map[string]string, len(seeds))
	for _, s := range seeds {
		byName[s.ID] = s.Kind
	}
	for _, key := range slices.Sorted(maps.Keys(wake)) {
		raw := wake[key]
		if kind, ok := wakeKeySettles[key]; ok {
			settlements, err := parseSettlements(key, raw)
			if err != nil {
				return 0, err
			}
			for _, s := range settlements {
				seedKind, declared := byName[s.Name]
				switch {
				case !declared:
					return 0, fmt.Errorf("wake %s names %q, which no host seed of the case declares", key, s.Name)
				case seedKind != kind:
					return 0, fmt.Errorf("wake %s names %q, a %s seed; %s settles a %s", key, s.Name, seedKind, key, kind)
				}
			}
			continue
		}
		switch key {
		case "deliver_signal":
			var d struct {
				Name    string `json:"name"`
				Payload string `json:"payload"`
			}
			if err := strictJSON(raw, &d); err != nil {
				return 0, fmt.Errorf("wake deliver_signal: %w", err)
			}
			if strings.TrimSpace(d.Name) == "" {
				return 0, fmt.Errorf("wake deliver_signal: name is empty, and a delivery with no name wakes nothing")
			}
		case "enqueue_update":
			if _, err := parseWakeUpdates(raw); err != nil {
				return 0, err
			}
		case "advance_clock":
			var a struct {
				Ms int64 `json:"ms"`
			}
			if err := strictJSON(raw, &a); err != nil {
				return 0, fmt.Errorf("wake advance_clock: %w", err)
			}
			if a.Ms < 0 {
				return 0, fmt.Errorf("wake advance_clock: ms %d is negative", a.Ms)
			}
			clockMs = a.Ms
		default:
			return 0, fmt.Errorf("wake %q is not a wake key (complete_child, fail_child, resolve_promise, reject_promise, free_lock, deliver_signal, enqueue_update, advance_clock)", key)
		}
	}
	return clockMs, nil
}

// parseSettlements reads a settlement key's value, a single object or a list of them (guard.wakeSettlements' try-single-then-list shape). The shape
// is read off the first byte rather than by trying one decode and falling back, so a list element that carries a typo'd field is reported as that
// typo: both forms decode through strictJSON, so `{"name":"p1","reslut":"7"}` is refused by name whether it is the object or an element, rather
// than accepted with `result` silently empty and the promise settled with nothing.
func parseSettlements(key string, raw json.RawMessage) ([]wakeSettlement, error) {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) != 0 && trimmed[0] == '[' {
		var list []wakeSettlement
		if err := strictJSON(raw, &list); err != nil {
			return nil, fmt.Errorf("wake %s: %w", key, err)
		}
		if len(list) == 0 {
			return nil, fmt.Errorf("wake %s: the list is empty, so it settles nothing", key)
		}
		for _, s := range list {
			if s.Name == "" {
				return nil, fmt.Errorf("wake %s: an element names no seed", key)
			}
		}
		return list, nil
	}
	var single wakeSettlement
	if err := strictJSON(raw, &single); err != nil {
		return nil, fmt.Errorf("wake %s: %w", key, err)
	}
	if single.Name == "" {
		return nil, fmt.Errorf("wake %s: no seed name", key)
	}
	return []wakeSettlement{single}, nil
}

// applyWake settles the case's wake block against the stores the fresh run used. It runs after the fresh half and before the replay, which is what
// makes the mode a measurement: a settlement written to a fresh store would be invisible to the replay, and the replay would suspend where the case
// says it answers.
//
// It takes no seeds: validateWake has already refused a settlement naming a seed the case did not declare, of the wrong kind, so every id here is
// SeedID's translation of a name that was checked against the seed list.
func applyWake(wake map[string]json.RawMessage, st *stores, caseID string, clockMs int64) error {
	// The completion instant is after the fresh run's last event: it matters only for a poll_child, which the guard already forbids on a
	// wake-settled handle, so the exact value is a label rather than an input. S0 is the pinned start of both runs.
	at := S0 + clockMs + 1000
	for _, key := range slices.Sorted(maps.Keys(wake)) {
		if kind, ok := wakeKeySettles[key]; ok {
			settlements, err := parseSettlements(key, wake[key])
			if err != nil {
				return err
			}
			for _, s := range settlements {
				// The settlement names a seed, and the id is the one that seed was created under: a child's and a promise's is SeedID's, and a lock's
				// is the engine's own key, verbatim (seedID, runner/leg.go:151-156).
				if kind == "lock" {
					if st.Locks == nil {
						return fmt.Errorf("wake %s: the case has no lock store", key)
					}
					st.Locks.freeHeld(s.Name)
					continue
				}
				id := SeedID(caseID, s.Name)
				if kind == "child" {
					if st.Children == nil {
						return fmt.Errorf("wake %s: the case has no child store", key)
					}
					st.Children.Complete(id, key == "fail_child", s.Result, s.Error, at)
					continue
				}
				if st.Promises == nil {
					return fmt.Errorf("wake %s: the case has no promise store", key)
				}
				var err error
				if key == "resolve_promise" {
					err = st.Promises.ResolvePromise(context.Background(), id, s.Result)
				} else {
					err = st.Promises.RejectPromise(context.Background(), id, s.Error)
				}
				if err != nil {
					return fmt.Errorf("wake %s %s: %w", key, s.Name, err)
				}
			}
			continue
		}
		switch key {
		case "deliver_signal":
			var d struct {
				Name    string `json:"name"`
				Payload string `json:"payload"`
			}
			if err := strictJSON(wake[key], &d); err != nil {
				return err
			}
			if st.Signals == nil {
				return fmt.Errorf("wake deliver_signal %s: the case selects no signal store", d.Name)
			}
			// Deliver, the pre-run queue, and not DeliverSignal (the guest's own write): the wake is the runner's delivery between the two runs, so
			// the replay's await finds it where a queued delivery is found. A case that also lists it under host.signals.deliveries delivers it
			// twice, and the guard cannot warn: the two halves' deliveries are the case's to keep apart.
			st.Signals.Deliver(d.Name, d.Payload)
		case "enqueue_update":
			updates, err := parseWakeUpdates(wake[key])
			if err != nil {
				return err
			}
			if st.Updates == nil {
				return fmt.Errorf("wake enqueue_update: the case selects no update store (host.stores: [\"update\"]), so the request would be queued nowhere")
			}
			// After the fresh run, so the fresh run's own poll found nothing and the replay's is the first to meet the request: that ordering is the
			// whole reason the key exists (check I needs an update that arrives after the wait began).
			for _, u := range updates {
				st.Updates.Enqueue(u.RequestID, u.Name, u.Payload)
			}
		case "advance_clock":
			// The clock is Input.WakeMs, set by runWake from validateWake's answer; there is nothing to write here.
		}
	}
	return nil
}
