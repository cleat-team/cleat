package guard

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/cleat-team/cleat/engine"
)

// Limit.Of values (design section 3.7): which engine ceiling a case sets for its run.
const (
	LimitPayload  = "payload"  // engine.MaxWasmStringLen, the ceiling on a string the guest hands the host
	LimitResponse = "response" // engine.MaxHostCallResponseBytes, the ceiling on what a host call hands back on the component path
)

// Fill values: `{"$fill": "at"}` expands to a string of exactly Limit.Bytes bytes, `{"$fill": "over"}` to one byte more. The -json forms are the same
// sizes written as a JSON string document (the quotes count), for an argument the engine parses as JSON before it uses it (a cron's input).
const (
	FillAt       = "at"
	FillOver     = "over"
	FillAtJSON   = "at-json"
	FillOverJSON = "over-json"
)

// ValidFill says whether name is a fill the runner can expand.
func ValidFill(name string) bool {
	return name == FillAt || name == FillOver || name == FillAtJSON || name == FillOverJSON
}

// limitRule says what a credited L.* id needs of the case: which limit, which fill, and where the fill sits.
var limitRules = map[string]struct {
	of      string
	fills   []string
	service bool // the fill sits in host.service (the host's ANSWER) rather than in the credited step's arguments
}{
	"L.payload.at":    {of: LimitPayload, fills: []string{FillAt, FillAtJSON}},
	"L.payload.over":  {of: LimitPayload, fills: []string{FillOver, FillOverJSON}},
	"L.response.over": {of: LimitResponse, fills: []string{FillOver, FillOverJSON}, service: true},
}

// checkLimit is rules G1-G5. A limit that no `$fill` reads, or a `$fill` with no limit, would run a case that measured nothing, so each is refused by name.
func (v *violations) checkLimit(label string, c Case) {
	stepFills := make(map[string][]string) // by step path
	var sent []string                      // every fill the case sends: step arguments, the service answer, wake
	collect := func(prefix string, steps []Step) {
		walkSteps(steps, prefix, func(path string, step Step) {
			for _, key := range slices.Sorted(maps.Keys(step.Args)) {
				fills := v.fillsIn(label+" step "+path+" arg "+key, step.Args[key])
				stepFills[path] = append(stepFills[path], fills...)
				sent = append(sent, fills...)
			}
		})
	}
	collect("", c.Steps)
	if c.Replay != nil {
		collect("replay ", c.Replay.Steps)
	}
	service := v.fillsIn(label+" host.service", c.Host.Service)
	sent = append(sent, service...)
	// wake is what the case SENDS the run, so it counts with the steps and the service answer; want.answer is what the case ASSERTS, so it counts with
	// want.history. Both are expanded by the runner, and a `$fill` in either is read like any other.
	for _, key := range slices.Sorted(maps.Keys(c.Wake)) {
		sent = append(sent, v.fillsIn(label+" wake."+key, c.Wake[key])...)
	}
	var history []string
	for i, row := range c.Want.History {
		for _, field := range slices.Sorted(maps.Keys(row)) {
			history = append(history, v.fillsIn(fmt.Sprintf("%s want.history.%d.%s", label, i, field), row[field])...)
		}
	}
	asserted := slices.Clone(history)
	for _, key := range slices.Sorted(maps.Keys(c.Want.Answer)) {
		asserted = append(asserted, v.fillsIn(label+" want.answer."+key, c.Want.Answer[key])...)
	}
	if c.Limit != nil {
		limit := *c.Limit
		switch limit.Of {
		case LimitPayload:
			if limit.Bytes > engine.DefaultMaxWasmStringLen {
				v.add("%s: limit.bytes %d raises the payload limit above its default %d; a case may only lower a limit", label, limit.Bytes, engine.DefaultMaxWasmStringLen)
			}
		case LimitResponse:
			if limit.Bytes > engine.DefaultMaxHostCallResponseBytes {
				v.add("%s: limit.bytes %d raises the response limit above its default %d; a case may only lower a limit", label, limit.Bytes, engine.DefaultMaxHostCallResponseBytes)
			}
		default:
			v.add("%s: limit.of %q is not one of %s, %s", label, limit.Of, LimitPayload, LimitResponse)
		}
		if limit.Bytes == 0 {
			v.add("%s: limit.bytes must be above 0", label)
		}
		// A `-json` fill is a JSON string document: the two quotes alone are 2 bytes. `at-json` is Bytes bytes, so under 2 it has none; `over-json` is
		// Bytes+1 bytes, so at Bytes 1 it is the 2-byte empty JSON string "" and is accepted (the runner expands it; Bytes 0 is refused above).
		all := append(slices.Clone(sent), asserted...)
		if limit.Bytes < 2 && slices.ContainsFunc(all, func(f string) bool { return f == FillAtJSON }) {
			v.add("%s: limit.bytes %d is too small for a %q fill, which is a JSON string of Bytes bytes and needs 2 bytes for its quotes", label, limit.Bytes, FillAtJSON)
		}
		if limit.Bytes == 0 && slices.ContainsFunc(all, func(f string) bool { return f == FillOverJSON }) {
			v.add("%s: limit.bytes %d is too small for a %q fill, which is a JSON string of Bytes+1 bytes and needs 2 bytes for its quotes", label, limit.Bytes, FillOverJSON)
		}
		// A fill that only the expectation holds sizes nothing the run sends, so the limit would be set and never reached.
		if len(sent) == 0 {
			v.add("%s: limit set but no $fill in what the case sends (step arguments, host.service, wake) reads it, so the case measures nothing the default limit would not", label)
		}
	} else if len(sent)+len(asserted) != 0 {
		v.add("%s: $fill needs a limit block to size it", label)
	}
	for _, credit := range c.Credits {
		rule, ok := limitRules[credit.Outcome]
		if !ok {
			continue
		}
		// "Arrives whole" is a claim about what the host RECEIVED, so an `at` credit that asserts nothing about the recorded event would measure only that
		// the call was accepted, which a payload truncated to any size also is.
		if credit.Outcome == "L.payload.at" && !slices.ContainsFunc(history, func(f string) bool { return slices.Contains(rule.fills, f) }) {
			v.add("%s: credit L.payload.at needs a {\"$fill\": ...} of %v in want.history, the recorded event's own field, or it asserts only that the call was accepted", label, rule.fills)
		}
		if c.Limit == nil || c.Limit.Of != rule.of {
			v.add("%s: credit %s needs limit.of %q", label, credit.Outcome, rule.of)
		}
		path := credit.Step
		if path == "x" {
			path = "0"
		}
		fills := stepFills[path]
		if rule.service {
			fills = service
		}
		if !slices.ContainsFunc(fills, func(f string) bool { return slices.Contains(rule.fills, f) }) {
			where := "in the credited step's arguments"
			if rule.service {
				where = "in host.service"
			}
			v.add("%s: credit %s needs a {\"$fill\": ...} of %v %s", label, credit.Outcome, rule.fills, where)
		}
	}
}

// fillsIn returns the `$fill` values inside one JSON value, and refuses a malformed directive: a `$fill` object has that one key, and its value is
// `at` or `over`.
func (v *violations) fillsIn(where string, raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	var out []string
	var walk func(any)
	walk = func(node any) {
		switch n := node.(type) {
		case []any:
			for _, item := range n {
				walk(item)
			}
		case map[string]any:
			if fill, ok := n["$fill"]; ok {
				name, isString := fill.(string)
				if len(n) != 1 || !isString || !ValidFill(name) {
					v.add("%s: $fill must be the object's only key, with the value %q, %q, %q or %q", where, FillAt, FillOver, FillAtJSON, FillOverJSON)
					return
				}
				out = append(out, name)
				return
			}
			for _, key := range slices.Sorted(maps.Keys(n)) {
				walk(n[key])
			}
		}
	}
	walk(value)
	return out
}
