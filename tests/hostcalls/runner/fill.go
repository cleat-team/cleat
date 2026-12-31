//go:build cgo

package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// A case that names a size sets one engine ceiling for its run and writes the payload it probes with a `{"$fill": "at"|"over"}` directive
// instead of a literal (design section 3.7). Everything here is HARNESS-side: no engine behaviour changes, and the two ceilings are the engine's own
// package variables.

// fillByte is the byte a $fill string is made of. It is a letter so a filled value is valid wherever a string argument is, and a plain ASCII byte so
// its length in bytes is its length in characters.
const fillByte = 'a'

// expandFills replaces every `{"$fill": "at"}` in raw with a JSON string of n bytes, and every `{"$fill": "over"}` with one of n+1. A branch with
// no directive is returned byte for byte (the same rule substituteNode keeps, because arguments carry guest numbers a re-marshal would round).
func expandFills(raw json.RawMessage, n uint32) (json.RawMessage, error) {
	out, _, err := expandFillNode(raw, n)
	return out, err
}

func expandFillNode(raw json.RawMessage, n uint32) (json.RawMessage, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return raw, false, nil
	}
	switch trimmed[0] {
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return raw, false, nil
		}
		changed := false
		for i := range items {
			next, c, err := expandFillNode(items[i], n)
			if err != nil {
				return raw, false, err
			}
			if c {
				items[i], changed = next, true
			}
		}
		if !changed {
			return raw, false, nil
		}
		out, err := json.Marshal(items)
		return out, true, err
	case '{':
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &fields); err != nil {
			return raw, false, nil
		}
		if directive, ok := fields["$fill"]; ok {
			var which string
			if len(fields) != 1 || json.Unmarshal(directive, &which) != nil {
				return raw, false, fmt.Errorf("$fill must be the object's only key and name %q or %q", guard.FillAt, guard.FillOver)
			}
			text := func(size int, quoted bool) (json.RawMessage, error) {
				if quoted {
					// A JSON string document of `size` bytes in all: the two quotes count, so the content is size-2 bytes. A size under 2 has no such
					// document, and strings.Repeat would panic on the negative count.
					if size < 2 {
						return nil, fmt.Errorf("$fill %q cannot make a JSON string of %d bytes: the quotes alone are 2", which, size)
					}
					return mustJSON(strings.Repeat(string(rune(fillByte)), size-2)), nil
				}
				return mustJSON(strings.Repeat(string(rune(fillByte)), size)), nil
			}
			var size int
			var quoted bool
			switch which {
			case guard.FillAt:
				size = int(n)
			case guard.FillOver:
				size = int(n) + 1
			case guard.FillAtJSON:
				size, quoted = int(n), true
			case guard.FillOverJSON:
				size, quoted = int(n)+1, true
			default:
				return raw, false, fmt.Errorf("$fill %q is not one of %q, %q, %q, %q", which, guard.FillAt, guard.FillOver, guard.FillAtJSON, guard.FillOverJSON)
			}
			doc, err := text(size, quoted)
			if err != nil {
				return raw, false, err
			}
			if quoted {
				// The -json forms are a JSON document carried inside a string argument, so the document is itself encoded once more.
				doc = mustJSON(string(doc))
			}
			return doc, true, nil
		}
		changed := false
		for _, k := range slices.Sorted(maps.Keys(fields)) {
			next, c, err := expandFillNode(fields[k], n)
			if err != nil {
				return raw, false, err
			}
			if c {
				fields[k], changed = next, true
			}
		}
		if !changed {
			return raw, false, nil
		}
		out, err := json.Marshal(fields)
		return out, true, err
	}
	return raw, false, nil
}

func expandStepFills(steps []guard.Step, n uint32) ([]guard.Step, error) {
	if steps == nil {
		return nil, nil
	}
	out := make([]guard.Step, len(steps))
	for i, s := range steps {
		out[i] = guard.Step{Op: s.Op}
		if s.Args != nil {
			out[i].Args = make(map[string]json.RawMessage, len(s.Args))
			for k, v := range s.Args {
				next, err := expandFills(v, n)
				if err != nil {
					return nil, fmt.Errorf("step %d argument %s: %w", i, k, err)
				}
				out[i].Args[k] = next
			}
		}
		body, err := expandStepFills(s.Body, n)
		if err != nil {
			return nil, err
		}
		out[i].Body = body
	}
	return out, nil
}

// expandCase returns the case with every `$fill` replaced by the literal it stands for, in the places the design allows one: step arguments
// (the fresh script and the replay variant's), the raw host.service, host.plugin, host.fetch and host.schedules blocks, wake, want.answer and want.history. Done ONCE, before anything reads the case, so every
// later reader (parseHost's strict decoder, the scaffold builders, checkHistory) sees only literals and none of them learns the directive.
// A case with no limit is returned as it came.
func expandCase(c guard.Case) (guard.Case, error) {
	if c.Limit == nil {
		return c, nil
	}
	n := c.Limit.Bytes
	var err error
	if c.Steps, err = expandStepFills(c.Steps, n); err != nil {
		return c, err
	}
	if c.Replay != nil {
		replay := *c.Replay
		if replay.Steps, err = expandStepFills(replay.Steps, n); err != nil {
			return c, err
		}
		c.Replay = &replay
	}
	for _, field := range []struct {
		name string
		raw  *json.RawMessage
	}{{"host.service", &c.Host.Service}, {"host.plugin", &c.Host.Plugin}, {"host.fetch", &c.Host.Fetch}, {"host.schedules", &c.Host.Schedules}} {
		if *field.raw, err = expandFills(*field.raw, n); err != nil {
			return c, fmt.Errorf("%s: %w", field.name, err)
		}
	}
	if c.Want.History != nil {
		history := make([]map[string]json.RawMessage, len(c.Want.History))
		for i, row := range c.Want.History {
			history[i] = make(map[string]json.RawMessage, len(row))
			for k, v := range row {
				if history[i][k], err = expandFills(v, n); err != nil {
					return c, fmt.Errorf("want.history.%d.%s: %w", i, k, err)
				}
			}
		}
		c.Want.History = history
	}
	for _, field := range []struct {
		name string
		m    *map[string]json.RawMessage
	}{{"wake", &c.Wake}, {"want.answer", &c.Want.Answer}} {
		if *field.m == nil {
			continue
		}
		expanded := make(map[string]json.RawMessage, len(*field.m))
		for k, v := range *field.m {
			if expanded[k], err = expandFills(v, n); err != nil {
				return c, fmt.Errorf("%s.%s: %w", field.name, k, err)
			}
		}
		*field.m = expanded
	}
	return c, nil
}

// setLimit sets the engine ceiling a case names and returns the function that puts it back. The caller defers it IMMEDIATELY, so a failing, erroring
// or panicking run restores the ceiling: a leaked low limit would refuse every later case in the process, and that failure reads as an unrelated
// flake. Both ceilings are package variables the engine reads at CALL time (readPayloadArg, hostCallResponseLimit), so setting one per run reaches
// the guest even though the variable's own comment says it is set "before any Runtime is created". A nil limit changes nothing.
func setLimit(l *guard.Limit) (restore func(), err error) {
	if l == nil {
		return func() {}, nil
	}
	switch l.Of {
	case guard.LimitPayload:
		prev := engine.MaxWasmStringLen
		engine.MaxWasmStringLen = l.Bytes
		return func() { engine.MaxWasmStringLen = prev }, nil
	case guard.LimitResponse:
		prev := engine.MaxHostCallResponseBytes
		engine.MaxHostCallResponseBytes = l.Bytes
		return func() { engine.MaxHostCallResponseBytes = prev }, nil
	}
	return func() {}, fmt.Errorf("limit.of %q is neither %q nor %q", l.Of, guard.LimitPayload, guard.LimitResponse)
}
