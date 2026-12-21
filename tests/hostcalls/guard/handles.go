package guard

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

var handleKinds = map[string]string{
	"await_child": "child", "poll_child": "child",
	"await_all_children": "child", "await_any_child": "child",
	"await_promise": "promise", "resolve_promise": "promise", "reject_promise": "promise",
}

type seed struct {
	kind  string
	state string
}

type handleStep struct {
	op    string
	names []string
}

func (v *violations) checkHandles(label string, c Case) {
	seeds := make(map[string]seed)
	for key, raw := range c.Host.SeedValues {
		kind, name, ok := strings.Cut(key, ":")
		// A lock seed's NAME is the engine's key, and a virtual object's key is `vo:<type>:<instance>` (engine/scope.go's scopeKeyOf), so colons
		// are part of the name a lock seed must carry. A child's or a promise's name is the runner's own (`SeedID`), which never contains one.
		if !ok || name == "" || (strings.Contains(name, ":") && kind != "lock") || (kind != "child" && kind != "promise" && kind != "lock") {
			v.add("%s: invalid host seed %q", label, key)
			continue
		}
		if _, exists := seeds[name]; exists {
			v.add("%s: ambiguous host seed name %s", label, name)
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			v.add("%s: seed %s must be an object", label, key)
			continue
		}
		if _, exists := fields["completed_at"]; kind == "child" && exists {
			v.add("%s: seed %s: completed_at belongs to the runner", label, key)
		}
		var state string
		if rawState, exists := fields["state"]; exists && json.Unmarshal(rawState, &state) != nil {
			v.add("%s: invalid state for seed %s", label, key)
		}
		seeds[name] = seed{kind, state}
	}
	settled := wakeSettlements(c.Wake)
	modes := caseModes(c)
	var scaffold Mode
	for _, mode := range []Mode{"d0", "d0reg", "g1", "g2", "h"} {
		if modes[mode] {
			scaffold = mode
			break
		}
	}
	var forbidden string
	for _, credit := range c.Credits {
		if strings.HasPrefix(credit.Outcome, "U.") || strings.HasPrefix(credit.Outcome, "D") {
			forbidden = credit.Outcome
			break
		}
	}
	walk := func(steps []Step, script string) map[string]handleStep {
		seen := make(map[string]bool)
		handles := make(map[string]handleStep)
		walkSteps(steps, "", func(path string, step Step) {
			stepLabel := label + " " + script + "step " + path
			record := handleStep{op: step.Op}
			for _, key := range slices.Sorted(maps.Keys(step.Args)) {
				arg := step.Args[key]
				var value any
				if err := json.Unmarshal(arg, &value); err != nil {
					v.add("%s: invalid argument: %v", stepLabel, err)
					continue
				}
				walkReferences(value, func(key, name string, valid bool) {
					if !valid {
						v.add("%s: %s must be a single nonempty string reference", stepLabel, key)
						return
					}
					switch key {
					case "$handle":
						object, ok := seeds[name]
						expected := handleKinds[step.Op]
						if !ok || (expected != "" && object.kind != expected) {
							v.add("%s: $handle %s has no matching seed of kind %q", stepLabel, name, expected)
						}
						record.names = append(record.names, name)
						if step.Op == "poll_child" && settled["child:"+name] {
							v.add("%s: poll_child on %s, which a wake block settles", stepLabel, name)
						}
					case "$from":
						if scaffold != "" {
							v.add("%s: $from %s in a case whose credits derive scaffold mode %s; use a host seed", stepLabel, name, scaffold)
						} else if !seen[name] || bodyOf(name) != bodyOf(path) {
							v.add("%s: $from %s must name an earlier step in the same body", stepLabel, name)
						}
					case "$unknown":
						allowed := slices.ContainsFunc(c.Credits, func(credit Credit) bool {
							return credit.Step == path && (credit.Outcome == "S.unknown-handle" || strings.HasPrefix(credit.Outcome, "F.code"))
						})
						switch {
						case forbidden != "":
							v.add("%s: $unknown %s in a case crediting %s", stepLabel, name, forbidden)
						case !allowed || modes["wake"]:
							v.add("%s: $unknown %s needs an unknown-handle or failure-code credit on this step in fresh/replay", stepLabel, name)
						}
					}
				})
			}
			handles[path] = record
			seen[path] = true
		})
		return handles
	}
	steps := walk(c.Steps, "")
	if c.Replay != nil {
		walk(c.Replay.Steps, "replay ")
	}
	var companions, continuing []handleStep
	for _, credit := range c.Credits {
		path := credit.Step
		if path == "x" {
			path = "0"
		}
		step := steps[path]
		kind := handleKinds[step.op]
		if kind == "" {
			continue
		}
		outcome := credit.Outcome
		switch outcome {
		case "D3.answers", "U.wait", "D1.stop", "D1.wake", "D2.continue", "D0.refused", "D0.suspends":
		default:
			continue
		}
		list := step.op == "await_all_children" || step.op == "await_any_child"
		if len(step.names) == 0 || (!list && len(step.names) != 1) {
			v.add("%s step %s %s: %s needs seeded $handle input", label, credit.Step, step.op, outcome)
			continue
		}
		switch outcome {
		case "D3.answers":
			for _, name := range step.names {
				state := seeds[name].state
				if (kind == "child" && state != "completed" && state != "failed") ||
					(kind == "promise" && state != "resolved" && state != "rejected") {
					v.add("%s step %s: D3.answers on handle %s seeded non-terminal (%s)", label, credit.Step, name, state)
				}
			}
			if modes["d0"] {
				path = "1"
			}
			if answer := c.Want.Answer[path]; len(answer) == 0 || string(answer) == "null" {
				v.add("%s step %s: D3.answers needs answer@%s for seeded handles %v", label, credit.Step, path, step.names)
			}
		case "U.wait", "D1.stop", "D1.wake":
			valid := true
			if step.op == "await_any_child" {
				valid = slices.ContainsFunc(step.names, func(name string) bool { return settled[kind+":"+name] })
				if !valid {
					v.add("%s step %s: %s wake block does not settle any of %v", label, credit.Step, outcome, step.names)
				}
			} else {
				for _, name := range step.names {
					if !settled[kind+":"+name] {
						v.add("%s step %s: %s on handle %s, which the wake block does not settle", label, credit.Step, outcome, name)
						valid = false
					}
				}
			}
			if valid && outcome != "D1.wake" {
				companions = append(companions, step)
			}
		case "D2.continue":
			continuing = append(continuing, step)
		}
	}
	for _, step := range continuing {
		if !slices.ContainsFunc(companions, func(other handleStep) bool {
			return step.op == other.op && slices.Equal(step.names, other.names)
		}) {
			v.add("%s: D2.continue on %s needs a U.wait or D1.stop companion with the same ordered seeded handles %v", label, step.op, step.names)
		}
	}
}

func walkReferences(value any, visit func(key, name string, valid bool)) {
	switch object := value.(type) {
	case []any:
		for _, item := range object {
			walkReferences(item, visit)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(object)) {
			item := object[key]
			switch key {
			case "$handle", "$from", "$unknown":
				name, ok := item.(string)
				visit(key, name, ok && strings.TrimSpace(name) != "" && len(object) == 1)
			default:
				walkReferences(item, visit)
			}
		}
	}
}

// Wake actions settle one named seed per object. Lists allow a wake to
// settle several seeds using the same action.
func wakeSettlements(wake map[string]json.RawMessage) map[string]bool {
	settled := make(map[string]bool)
	for action, raw := range wake {
		var kind string
		switch action {
		case "complete_child", "fail_child":
			kind = "child"
		case "resolve_promise", "reject_promise":
			kind = "promise"
		default:
			continue
		}
		type settlement struct {
			Name string `json:"name"`
		}
		var actions []settlement
		if json.Unmarshal(raw, &actions) != nil {
			var single settlement
			if json.Unmarshal(raw, &single) != nil {
				continue
			}
			actions = []settlement{single}
		}
		for _, action := range actions {
			if action.Name != "" {
				settled[kind+":"+action.Name] = true
			}
		}
	}
	return settled
}
