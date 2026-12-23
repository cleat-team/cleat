package guard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

const (
	limitAt   = "call/payload-at"
	limitOver = "call/payload-over"
)

// TestLimitIsCleanOnTheRealTree is G-pos: the real durable-call file carries an at and an over case sized by `limit` and `$fill`, and the tree check
// reports nothing.
func TestLimitIsCleanOnTheRealTree(t *testing.T) {
	assertViolations(t, CheckTree(editRealCase(t, "durable-call", func(*CaseFile) {})))
}

// TestLimitOneByteAllowsOverJSON: `over-json` at Bytes 1 is the 2-byte empty JSON string "" (runner/fill.go expands it; runner/limit_test.go asserts
// it must), so the guard accepts it: only a JSON-string fill whose own size is under 2 bytes (at-json at Bytes 1) is refused.
func TestLimitOneByteAllowsOverJSON(t *testing.T) {
	tree := editRealCase(t, "durable-call", func(f *CaseFile) {
		editHalf(t, f, limitOver, func(c *Case) {
			c.Limit = &Limit{Of: "payload", Bytes: 1}
			c.Steps = []Step{{Op: "call", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`), "request": json.RawMessage(`{"$fill":"over-json"}`)}}}
		})
	})
	assertViolations(t, CheckTree(tree))
}

// TestLimitControls: one broken control per rule G1-G5, each by the rule's own text, with the clean twin above as the known-negative.
func TestLimitControls(t *testing.T) {
	setLimit := func(of string, bytes uint32) func(*testing.T, *CaseFile) {
		return func(t *testing.T, f *CaseFile) {
			editHalf(t, f, limitOver, func(c *Case) { c.Limit = &Limit{Of: of, Bytes: bytes} })
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *CaseFile)
		want []string
	}{
		{"G1 an unknown limit", setLimit("bogus", 4096), []string{`limit.of "bogus" is not one of payload, response`, "credit L.payload.over needs limit.of \"payload\""}},
		{"G1 zero bytes", setLimit("payload", 0), []string{"limit.bytes must be above 0"}},
		{"G1 a payload limit above the default", setLimit("payload", engine.DefaultMaxWasmStringLen+1), []string{"raises the payload limit above its default"}},
		{"G1 a response limit above the default", setLimit("response", engine.DefaultMaxHostCallResponseBytes+1), []string{"raises the response limit above its default", `credit L.payload.over needs limit.of "payload"`}},
		{"G2 a fill with no limit", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, limitOver, func(c *Case) { c.Limit = nil })
		}, []string{"$fill needs a limit block to size it"}},
		{"G3 a limit that nothing reads", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, limitOver, func(c *Case) {
				c.Steps = []Step{{Op: "call", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`), "request": json.RawMessage(`"{}"`)}}}
			})
		}, []string{"limit set but no $fill in what the case sends"}},
		{"G3 a limit that only the expectation reads", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, limitOver, func(c *Case) {
				c.Steps = []Step{{Op: "call", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`), "request": json.RawMessage(`"{}"`)}}}
				c.Want.History = []map[string]json.RawMessage{{"request": json.RawMessage(`{"$fill":"over"}`)}}
			})
		}, []string{"limit set but no $fill in what the case sends"}},
		{"G1 a one-byte limit for a JSON-string at fill", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, limitOver, func(c *Case) {
				c.Limit = &Limit{Of: "payload", Bytes: 1}
				c.Steps = []Step{{Op: "call", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`), "request": json.RawMessage(`{"$fill":"at-json"}`)}}}
			})
		}, []string{"limit.bytes 1 is too small for a"}},
		{"G4 a malformed fill in want.answer is read like any other", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, limitOver, func(c *Case) {
				c.Want.Answer = map[string]json.RawMessage{"echo": json.RawMessage(`{"$fill":"under"}`)}
			})
		}, []string{"want.answer.echo: $fill must be the object's only key"}},
		{"G4 a malformed fill in wake is read like any other", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, limitOver, func(c *Case) {
				c.Wake = map[string]json.RawMessage{"payload": json.RawMessage(`{"$fill":"under"}`)}
			})
		}, []string{"wake.payload: $fill must be the object's only key"}},
		{"G4 a fill that names no size", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, limitOver, func(c *Case) {
				c.Steps = []Step{{Op: "call", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`), "request": json.RawMessage(`{"$fill":"under"}`)}}}
			})
		}, []string{"$fill must be the object's only key, with the value"}},
		{"G5 an over credit whose fill is the at size", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, limitOver, func(c *Case) {
				c.Steps = []Step{{Op: "call", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": json.RawMessage(`"x"`), "request": json.RawMessage(`{"$fill":"at"}`)}}}
			})
		}, []string{"credit L.payload.over needs a {\"$fill\": ...} of [over over-json] in the credited step's arguments"}},
		{"G5 an at credit that asserts nothing about what arrived", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, limitAt, func(c *Case) { c.Want.History = nil })
		}, []string{"credit L.payload.at needs a {\"$fill\": ...} of [at at-json] in want.history"}},
		{"G5 a response credit with its fill in the step and not in host.service", func(t *testing.T, f *CaseFile) {
			f.Requires = append(f.Requires, "L.response.over")
			delete(f.NA, "L.response.over")
			editHalf(t, f, limitOver, func(c *Case) {
				c.Limit = &Limit{Of: "response", Bytes: 4096}
				c.Credits = append(c.Credits, Credit{Outcome: "L.response.over", Step: "0"})
			})
		}, []string{"credit L.response.over needs a {\"$fill\": ...} of [over over-json] in host.service"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := editRealCase(t, "durable-call", func(f *CaseFile) {
				f.NA = cloneStrings(f.NA)
				tc.edit(t, f)
			})
			assertViolations(t, CheckTree(tree), tc.want...)
		})
	}
}

func cloneStrings(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// TestLimitSchemaIsStrict: `limit` and `only_abi.split` decode, and an unknown key inside either is refused like any other (the decoder rejects
// unknown fields).
func TestLimitSchemaIsStrict(t *testing.T) {
	const good = `{"call":"version","class":"K3","cases":[{"id":"a","limit":{"of":"payload","bytes":8},"only_abi":{"abis":["core"],"why":"a sixteen char reason","split":"b"}}]}`
	var f CaseFile
	if err := decode([]byte(good), &f); err != nil {
		t.Fatal(err)
	}
	if f.Cases[0].Limit == nil || f.Cases[0].Limit.Bytes != 8 || f.Cases[0].OnlyABI.Split != "b" {
		t.Fatalf("limit or split did not decode: %+v", f.Cases[0])
	}
	for _, from := range []string{`"bytes":8`, `"split":"b"`} {
		body := strings.Replace(good, from, from+`,"extra":1`, 1)
		var broken CaseFile
		if err := decode([]byte(body), &broken); err == nil || !strings.Contains(err.Error(), `unknown field "extra"`) {
			t.Errorf("%s + an unknown key: %v", from, err)
		}
	}
}
