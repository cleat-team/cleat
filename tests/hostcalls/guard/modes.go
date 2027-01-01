package guard

import (
	"fmt"
	"slices"
	"strings"
)

type Mode string

type ModeRule struct {
	Mode        Mode
	TraceSource string
	Block       string
}

type outcomeModes struct {
	selectors []string
	rules     []ModeRule
}

// Selectors ending with a dot match a family of outcome IDs.
var modeTable = []outcomeModes{
	{[]string{"S.", "F.", "L.", "V.", "N.", "R.recorded", "R.reenter", "R.diverge"}, []ModeRule{
		{"fresh", "want.trace.fresh", ""}, {"replay", "want.trace.replay", "replay"},
	}},
	// An interruption (code 9) exists only where an update is pending at a wake, and only the wake replay applies a wake block (runner/replay.go), so an
	// `I.*` credit is measured by the wake tuple alone: the fresh half of a wake tuple is the run that suspended, and a fresh or replay tuple of the same
	// case would measure a wait that was never interrupted (cleat#5183).
	{[]string{"I."}, []ModeRule{{"wake", "want.trace.wake", "wake"}}},
	{[]string{"U.", "R.wake"}, []ModeRule{
		{"fresh", "want.trace.fresh", ""}, {"wake", "want.trace.wake", "wake"},
	}},
	{[]string{"D0.refused", "D0.suspends", "D3.answers"}, []ModeRule{{"d0", "d0 template", ""}}},
	{[]string{"D0.registration"}, []ModeRule{{"d0reg", "d0reg template", ""}}},
	{[]string{"D1.stop", "D1.wake"}, []ModeRule{{"g1", "g1 template", ""}, {"g2", "g2 template", "wake"}}},
	{[]string{"D2.continue"}, []ModeRule{{"h", "h template", ""}}},
}

// ReplayExpects is the closed set of `replay.expect` values section 3.5 names. An absent replay block, or an absent value, means `recorded`.
var ReplayExpects = []string{"recorded", "reenter", "wake", "diverge"}

// ValidReplayExpect says whether value is one the design names. The leg maps these onto its modes; `wake` is the replay of a fresh run that
// suspended, run by the runner's wake mode (runner/wake.go), and `diverge` by its diverge replay.
func ValidReplayExpect(value string) bool {
	return value == "" || slices.Contains(ReplayExpects, value)
}

func ModesForOutcome(outcome string) []ModeRule {
	for _, row := range modeTable {
		for _, selector := range row.selectors {
			if outcome == selector || (strings.HasSuffix(selector, ".") && strings.HasPrefix(outcome, selector) && len(outcome) > len(selector)) {
				return append([]ModeRule(nil), row.rules...)
			}
		}
	}
	return nil
}

func stepPaths(steps []Step, prefix string, paths map[string]bool) {
	for i, step := range steps {
		path := fmt.Sprintf("%s%d", prefix, i)
		paths[path] = true
		stepPaths(step.Body, path+".", paths)
	}
}

func (v *violations) checkCase(label string, c Case, required map[string]bool, credited map[string]bool) {
	paths := make(map[string]bool)
	stepPaths(c.Steps, "", paths)
	replayPaths := paths
	if c.Replay != nil && c.Replay.Steps != nil {
		replayPaths = make(map[string]bool)
		stepPaths(c.Replay.Steps, "", replayPaths)
	}
	// An unrecognised `expect` is a case-file error, never a recorded replay: the leg cannot tell a typo from the mode it names.
	if c.Replay != nil && !ValidReplayExpect(c.Replay.Expect) {
		v.add("%s: replay.expect %q is not one of %s", label, c.Replay.Expect, strings.Join(ReplayExpects, ", "))
	}
	modes := make(map[Mode]ModeRule)
	for _, credit := range c.Credits {
		if !required[credit.Outcome] {
			v.add("%s: credit %s is not required", label, credit.Outcome)
		}
		if paths[credit.Step] || (credit.Step == "x" && c.Scaffold == "defer" && len(c.Steps) == 1) {
			credited[credit.Outcome] = true
		} else {
			v.add("%s: credit %s names unknown step %q", label, credit.Outcome, credit.Step)
		}
		rules := ModesForOutcome(credit.Outcome)
		if len(rules) == 0 {
			v.add("%s: credit %s has no mode rule", label, credit.Outcome)
		}
		for _, rule := range rules {
			modes[rule.Mode] = rule
			if rule.Mode == "replay" && !replayPaths[credit.Step] {
				v.add("%s: credit %s names unknown replay step %q", label, credit.Outcome, credit.Step)
			}
			if (rule.Block == "replay" && c.Replay == nil) || (rule.Block == "wake" && c.Wake == nil) {
				v.add("%s: credit %s needs mode %s, which needs a %s block", label, credit.Outcome, rule.Mode, rule.Block)
			}
		}
	}
	for mode, rule := range modes {
		if !strings.HasPrefix(rule.TraceSource, "want.trace.") {
			continue
		}
		if _, ok := c.Want.Trace[mode]; !ok {
			v.add("%s: missing %s", label, rule.TraceSource)
		}
	}
	for mode, trace := range c.Want.Trace {
		if trace.AliasFresh {
			fresh, ok := c.Want.Trace["fresh"]
			if mode == "fresh" || !ok || fresh.AliasFresh {
				v.add("%s %s: fresh alias needs a literal fresh sequence", label, mode)
				continue
			}
			trace.Sequence = fresh.Sequence
		}
		modePaths := paths
		if mode == "replay" {
			modePaths = replayPaths
		}
		v.checkTrace(label+" "+string(mode), modePaths, trace)
	}
}

type bracket struct {
	closed  bool
	stopped bool
}

func bodyOf(path string) string {
	if pos := strings.LastIndexByte(path, '.'); pos >= 0 {
		return path[:pos]
	}
	return ""
}

// guestRunsOnAfterSuspension names the ops whose `suspends` leaves the guest running: the call answers an ordinary word, the host arms the
// suspension, and the guest opens its next step, which the host refuses with the stop word (continue-as-new, engine/lifecycle.go; a contended
// set-scope outside a defer drain, engine/scope.go; inside one it answers the stop word, cleat#5191). Every other `suspends` is a wait that unwinds the guest at the call: no later call is made (design section 3.2).
var guestRunsOnAfterSuspension = map[string]bool{"continue_as_new": true, "continue_as_new_versioned": true, "set_scope": true}

func (v *violations) checkTrace(label string, paths map[string]bool, trace Trace) {
	opened := make(map[string]*bracket)
	var openOrder []string
	omitted := make(map[string]bool)
	stoppedBodies := make(map[string]bool)
	// suspendedBodies are bodies a step suspended without the guest being told: the call answered an ordinary word and armed the suspension
	// (guestRunsOnAfterSuspension), so the guest goes on and opens its next step. That step is a call the host refuses, and the trace
	// has to say so: a later dispatch that carries no `stop` would be a fresh call made after a suspension.
	suspendedBodies := make(map[string]bool)
	refusedFirst := make(map[string]bool)
	for _, path := range trace.Omitted {
		if !paths[path] || omitted[path] {
			v.add("%s: invalid or repeated omitted step %s", label, path)
		}
		omitted[path] = true
	}
	for i, record := range trace.Sequence {
		fields := strings.Fields(record)
		if len(fields) == 0 {
			v.add("%s: empty trace token", label)
			continue
		}
		switch fields[0] {
		case "end":
			if i != len(trace.Sequence)-1 {
				v.add("%s: end token is not terminal", label)
			}
		case "open", "close":
			if len(fields) != 2 || !paths[fields[1]] {
				v.add("%s: invalid bracket %q", label, record)
				continue
			}
			path := fields[1]
			b := opened[path]
			if fields[0] == "open" {
				if b != nil {
					v.add("%s: step %s opened twice", label, path)
				} else {
					opened[path] = &bracket{}
					openOrder = append(openOrder, path)
				}
				if stoppedBodies[bodyOf(path)] {
					v.add("%s: step %s opened after stop in the same body", label, path)
				} else if suspendedBodies[bodyOf(path)] {
					refusedFirst[path] = true
				}
			} else if b == nil || b.closed {
				v.add("%s: step %s has close without an unmatched open", label, path)
			} else {
				b.closed = true
				if refusedFirst[path] {
					delete(refusedFirst, path)
					v.add("%s: step %s closed with no dispatch after an earlier step of its body suspended, so nothing says the call was refused with stop", label, path)
				}
			}
		case "return", "drain":
			// Engine and guest events do not carry a step path.
		default:
			path := fields[0]
			b := opened[path]
			if len(fields) < 2 || b == nil || b.closed {
				v.add("%s: dispatch %q outside its bracket", label, record)
				continue
			}
			stop := len(fields) >= 3 && slices.Contains(fields[2:], "stop")
			if refusedFirst[path] {
				delete(refusedFirst, path)
				if !stop {
					v.add("%s: step %s dispatched after an earlier step of its body suspended, and the dispatch is not refused with stop", label, path)
				}
			}
			switch {
			case stop:
				b.stopped = true
				stoppedBodies[bodyOf(path)] = true
			case len(fields) >= 3 && slices.Contains(fields[2:], "suspends"):
				b.stopped = true
				// Only a call that answers an ordinary word and arms the suspension leaves the guest running. A wait (sleep, an await) unwinds
				// the guest at the call, so a later step in its body is a step opened after the stop, which the first check refuses.
				if guestRunsOnAfterSuspension[fields[1]] {
					suspendedBodies[bodyOf(path)] = true
				} else {
					stoppedBodies[bodyOf(path)] = true
				}
			}
		}
	}
	if n := len(trace.Sequence); n == 0 || !strings.HasPrefix(trace.Sequence[n-1], "end ") {
		v.add("%s: trace needs a final end token", label)
	}
	unclosed := make(map[string][]string)
	for path := range paths {
		b := opened[path]
		switch {
		case b == nil && !omitted[path]:
			v.add("%s: step %s in neither sequence nor omitted", label, path)
		case b != nil && omitted[path]:
			v.add("%s: step %s in both sequence and omitted", label, path)
		}
	}
	// Keep unclosed paths in trace order for diagnostics.
	for _, path := range openOrder {
		b := opened[path]
		if !b.closed {
			body := bodyOf(path)
			unclosed[body] = append(unclosed[body], path)
			if !b.stopped {
				v.add("%s: step %s has open and no close, and its dispatch carries no stop token", label, path)
			}
		}
	}
	for body, steps := range unclosed {
		if len(steps) > 1 {
			v.add("%s: body %q has %d unclosed steps: %s", label, body, len(steps), strings.Join(steps, ", "))
		}
	}
}
