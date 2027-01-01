package guard

import (
	"encoding/json"
	"testing"
)

func dep(assertion, observed string) Departure {
	return Departure{Assertion: assertion, Observed: json.RawMessage(observed)}
}

func entry(deps ...Departure) *LedgerEntry {
	return &LedgerEntry{SDK: "rust", Call: "durable-await-promise", Case: "await-promise/defer-scaffold", Mode: "h", Issue: 7, Departures: deps}
}

func TestLedgerMatching(t *testing.T) {
	listed := entry(dep("trace", `["open 0","end suspended"]`), dep("suspended", `false`))
	for _, tc := range []struct {
		name   string
		entry  *LedgerEntry
		failed []Departure
		status string
		want   string
	}{
		{"exact match, keys in another order", entry(dep("answer@1", `{"a":1,"b":2}`), dep("suspended", `false`)),
			[]Departure{dep("suspended", `false`), dep("answer@1", `{"b":2,"a":1}`)}, "known", "KNOWN FAILURE #7"},
		{"exact match", listed, []Departure{dep("suspended", `false`), dep("trace", `["open 0","end suspended"]`)}, "known", "KNOWN FAILURE #7"},
		{"a different failure in the same tuple", entry(dep("outcome@x.kind", `{"kind":"ok","empty":true}`)),
			[]Departure{dep("trace", `["1.1 !core:cleat_await_promise"]`)}, "fail",
			`listed departure outcome@x.kind did not occur (listed {"empty":true,"kind":"ok"}); unlisted failure trace occurred, observed ["1.1 !core:cleat_await_promise"]`},
		{"same assertion, different value", entry(dep("suspended", `false`)),
			[]Departure{dep("suspended", `{"reason":"cleat_await_promise"}`)}, "fail",
			`suspended observed a different value than the entry: listed false, observed {"reason":"cleat_await_promise"}`},
		{"one extra failure", listed, []Departure{dep("trace", `["open 0","end suspended"]`), dep("suspended", `false`), dep("effects.service", `["a"]`)}, "fail",
			`unlisted failure effects.service occurred, observed ["a"]`},
		{"stale: the listed tuple passed", listed, nil, "stale", "the listed tuple passed: delete the entry"},
		{"an unlisted failure with no entry", nil, []Departure{dep("end", `"failed"`)}, "fail", `unlisted failure end="failed"`},
		{"a pass with no entry", nil, nil, "pass", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := MatchLedger(tc.entry, tc.failed)
			if got.Status != tc.status {
				t.Errorf("status %s, want %s (%s)", got.Status, tc.status, got.Message)
			}
			assertViolations(t, []string{got.Message}, tc.want)
		})
	}
}

func TestLedgerGuardRules(t *testing.T) {
	tree := treeFor(t, GatedMilestone)
	good := LedgerEntry{SDK: "python", Call: "durable-await-child", Case: "await-child/h", Mode: "h", Issue: 5185, ABICite: "ABI.md:714",
		Departures: []Departure{dep("trace", `["x"]`)}}
	assertViolations(t, CheckLedger(tree, []LedgerEntry{good}))
	for _, tc := range []struct {
		name string
		edit func(*LedgerEntry)
		want string
	}{
		{"tier-1 entry with no abi_cite", func(e *LedgerEntry) { e.ABICite = "" }, "tier-1 SDK python entry is not a recorded departure"},
		{"abi_cite on a line without the issue", func(e *LedgerEntry) { e.ABICite = "ABI.md:1" }, "ABI.md:1 does not carry #5185"},
		{"abi_cite past the end", func(e *LedgerEntry) { e.ABICite = "ABI.md:999999" }, "does not carry #5185"},
		// The known-positive for cleat#5256: O1's tracker was the closed #4537, and the guard only checks the token on the cited line. This reads the real
		// ABI.md, whose line 714 (O1, closed by #5185) carries #5185, so an entry still naming #4537 is refused.
		{"the closed tracker against O1's line", func(e *LedgerEntry) { e.Issue = 4537 }, "ABI.md:714 does not carry #4537"},
		{"no issue", func(e *LedgerEntry) { e.Issue = 0 }, "issue must be a positive issue number"},
		{"no departures", func(e *LedgerEntry) { e.Departures = nil }, "no departures"},
		{"a precondition", func(e *LedgerEntry) { e.Departures = []Departure{dep("precondition", `"x"`)} }, "an unmeasured tuple can never be a known failure"},
		{"outside the vocabulary", func(e *LedgerEntry) { e.Departures = []Departure{dep("vibes", `1`)} }, `assertion "vibes" is outside the closed vocabulary`},
		{"the design fixture's schematic path", func(e *LedgerEntry) { e.Departures = []Departure{dep("outcome@x.kind", `1`)} }, `assertion "outcome@x.kind" is outside the closed vocabulary`},
		{"unknown SDK", func(e *LedgerEntry) { e.SDK = "cobol" }, "SDK is not in the inventory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := good
			tc.edit(&e)
			assertViolations(t, CheckLedger(tree, []LedgerEntry{e}), tc.want)
		})
	}
	for _, assertion := range []string{"trace", "end", "suspended", "result", "outcome@1.0.kind", "abi_code@1", "answer@1", "handle_in@1.1", "pair_in@1", "effects.service", "history.2.type"} {
		e := good
		e.Departures = []Departure{dep(assertion, `1`)}
		assertViolations(t, CheckLedger(tree, []LedgerEntry{e}))
	}
	// A non-tier-1 SDK needs no citation.
	other := good
	other.SDK, other.ABICite = "csharp", ""
	assertViolations(t, CheckLedger(tree, []LedgerEntry{other}))
}
