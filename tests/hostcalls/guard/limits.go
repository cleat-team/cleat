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

// Fill values: `{"$fill": "at"}` expands to a string of exactly Limit.Bytes bytes, `{"$fill": "over"}` to one byte more.
const (
	FillAt   = "at"
	FillOver = "over"
)

// limitRule says what a credited L.* id needs of the case: which limit, which fill, and where the fill sits.
var limitRules = map[string]struct {
	of, fill string
	service  bool // the fill sits in host.service (the host's ANSWER) rather than in the credited step's arguments
}{
	"L.payload.at":    {of: LimitPayload, fill: FillAt},
	"L.payload.over":  {of: LimitPayload, fill: FillOver},
	"L.response.over": {of: LimitResponse, fill: FillOver, service: true},
}

// checkLimit is rules G1-G5. A limit that no `$fill` reads, or a `$fill` with no limit, would run a case that measured nothing, so each is refused by name.
func (v *violations) checkLimit(label string, c Case) {
	stepFills := make(map[string][]string) // by step path
	var all []string
	collect := func(prefix string, steps []Step) {
		walkSteps(steps, prefix, func(path string, step Step) {
			for _, key := range slices.Sorted(maps.Keys(step.Args)) {
				fills := v.fillsIn(label+" step "+path+" arg "+key, step.Args[key])
				stepFills[path] = append(stepFills[path], fills...)
				all = append(all, fills...)
			}
		})
	}
	collect("", c.Steps)
	if c.Replay != nil {
		collect("replay ", c.Replay.Steps)
	}
	service := v.fillsIn(label+" host.service", c.Host.Service)
	all = append(all, service...)
	for i, row := range c.Want.History {
		for _, field := range slices.Sorted(maps.Keys(row)) {
			all = append(all, v.fillsIn(fmt.Sprintf("%s want.history.%d.%s", label, i, field), row[field])...)
		}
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
		if len(all) == 0 {
			v.add("%s: limit set but no $fill reads it, so the case measures nothing the default limit would not", label)
		}
	} else if len(all) != 0 {
		v.add("%s: $fill needs a limit block to size it", label)
	}
	for _, credit := range c.Credits {
		rule, ok := limitRules[credit.Outcome]
		if !ok {
			continue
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
		if !slices.Contains(fills, rule.fill) {
			where := "in the credited step's arguments"
			if rule.service {
				where = "in host.service"
			}
			v.add("%s: credit %s needs a {\"$fill\": %q} %s", label, credit.Outcome, rule.fill, where)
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
				if len(n) != 1 || !isString || (name != FillAt && name != FillOver) {
					v.add("%s: $fill must be the object's only key, with the value %q or %q", where, FillAt, FillOver)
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
