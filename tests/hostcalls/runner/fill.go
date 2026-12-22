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
			text := func(size int, quoted bool) json.RawMessage {
				if quoted {
					// A JSON string document of `size` bytes in all: the two quotes count, so the content is size-2 bytes.
					return mustJSON(strings.Repeat(string(rune(fillByte)), size-2))
				}
				return mustJSON(strings.Repeat(string(rune(fillByte)), size))
			}
			switch which {
			case guard.FillAt:
				return text(int(n), false), true, nil
			case guard.FillOver:
				return text(int(n)+1, false), true, nil
			case guard.FillAtJSON:
				return mustJSON(string(text(int(n), true))), true, nil
			case guard.FillOverJSON:
				return mustJSON(string(text(int(n)+1, true))), true, nil
			}
			return raw, false, fmt.Errorf("$fill %q is not one of %q, %q, %q, %q", which, guard.FillAt, guard.FillOver, guard.FillAtJSON, guard.FillOverJSON)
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

// expandCase returns the case with every `$fill` replaced by the literal it stands for, in the three places the design allows one: step arguments
// (the fresh script and the replay variant's), the raw host.service block, and want.history. Done ONCE, before anything reads the case, so every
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
	if c.Host.Service, err = expandFills(c.Host.Service, n); err != nil {
		return c, fmt.Errorf("host.service: %w", err)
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
