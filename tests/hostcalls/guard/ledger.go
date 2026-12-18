package guard

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Departure is one failed assertion of a tuple and the value it was observed with (section 7.5).
type Departure struct {
	Assertion string          `json:"assertion"`
	Observed  json.RawMessage `json:"observed"`
}

// LedgerEntry is one known-failures.json entry: a tuple, the issue that tracks it, and the exact failed set it stands for.
type LedgerEntry struct {
	SDK        string      `json:"sdk"`
	Call       string      `json:"call"`
	Case       string      `json:"case"`
	Mode       Mode        `json:"mode"`
	Issue      int         `json:"issue"`
	ABICite    string      `json:"abi_cite,omitempty"`
	Departures []Departure `json:"departures"`
}

// Ledger is known-failures.json.
type Ledger struct {
	Entries []LedgerEntry `json:"entries"`
}

// Tuple is the entry's tuple.
func (e LedgerEntry) Tuple() Tuple { return Tuple{e.SDK, e.Call, e.Case, e.Mode} }

// Verdict is MatchLedger's answer: "pass", "known", "fail" or "stale", with the message a person acts on.
type Verdict struct {
	Status  string
	Message string
}

// assertion names are a closed vocabulary (section 7.5); `precondition` is not in it, because an unmeasured tuple can never be a known failure.
// `<path>` in the design's list is a step path (`1`, `1.0`), so a name is `outcome@1.0.kind`. The design's ledger fixture writes `outcome@x.kind`: its `x`
// stands for a path and is not one, and CheckLedger refuses it as written, so a real entry names the step. MatchLedger does not read the vocabulary: it
// compares names as given, and the vocabulary is the form check's.
var assertionName = regexp.MustCompile(`^(trace|end|suspended|result|outcome@[0-9]+(\.[0-9]+)*\.[a-z_]+|abi_code@[0-9]+(\.[0-9]+)*|answer@[0-9]+(\.[0-9]+)*|handle_in@[0-9]+(\.[0-9]+)*|pair_in@[0-9]+(\.[0-9]+)*|effects\.[a-z_]+|history\.[0-9]+\.[a-z_]+)$`)

// MatchLedger compares a tuple's failed set with its ledger entry. A tuple is known if and only if the failed set equals the entry's departures
// exactly: every listed assertion failed with exactly the listed value and nothing else failed. Otherwise it is fail, and the message names the
// difference both ways. An entry whose tuple passed is stale.
func MatchLedger(entry *LedgerEntry, failed []Departure) Verdict {
	observed := make(map[string]string, len(failed))
	for _, f := range failed {
		observed[f.Assertion] = canonOrRaw(f.Observed)
	}
	if entry == nil {
		if len(failed) == 0 {
			return Verdict{"pass", ""}
		}
		return Verdict{"fail", "unlisted failure " + describe(observed)}
	}
	if len(failed) == 0 {
		return Verdict{"stale", "the listed tuple passed: delete the entry (#" + strconv.Itoa(entry.Issue) + ")"}
	}
	listed := make(map[string]string, len(entry.Departures))
	for _, d := range entry.Departures {
		listed[d.Assertion] = canonOrRaw(d.Observed)
	}
	var diffs []string
	for _, name := range sortedKeys(listed) {
		got, occurred := observed[name]
		switch {
		case !occurred:
			diffs = append(diffs, fmt.Sprintf("listed departure %s did not occur (listed %s)", name, listed[name]))
		case got != listed[name]:
			diffs = append(diffs, fmt.Sprintf("%s observed a different value than the entry: listed %s, observed %s", name, listed[name], got))
		}
	}
	for _, name := range sortedKeys(observed) {
		if _, ok := listed[name]; !ok {
			diffs = append(diffs, fmt.Sprintf("unlisted failure %s occurred, observed %s", name, observed[name]))
		}
	}
	if len(diffs) == 0 {
		return Verdict{"known", "KNOWN FAILURE #" + strconv.Itoa(entry.Issue) + ": " + describe(observed)}
	}
	return Verdict{"fail", strings.Join(diffs, "; ")}
}

func canonOrRaw(raw json.RawMessage) string {
	if s, err := canonicalJSON(raw); err == nil {
		return s
	}
	return string(raw)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func describe(observed map[string]string) string {
	parts := make([]string, 0, len(observed))
	for _, k := range sortedKeys(observed) {
		parts = append(parts, k+"="+observed[k])
	}
	return strings.Join(parts, ", ")
}

var abiCite = regexp.MustCompile(`^(ABI\.md):([1-9][0-9]*)$`)

// CheckLedger is the guard's half of section 7.5: an entry names a tuple of the tree, lists departures from the closed vocabulary (and at least
// one), and a tier-1 SDK's entry is a recorded departure, an abi_cite whose line of ABI.md carries the issue's token.
func CheckLedger(t Tree, entries []LedgerEntry) []string {
	var v violations
	tier1 := make(map[string]bool)
	for _, name := range t.Tier1 {
		tier1[name] = true
	}
	seen := make(map[Tuple]bool)
	for _, e := range entries {
		label := fmt.Sprintf("known-failures entry %s", e.Tuple())
		if seen[e.Tuple()] {
			v.add("%s: repeated", label)
		}
		seen[e.Tuple()] = true
		if _, ok := t.Inventory.SDKs[e.SDK]; !ok {
			v.add("%s: SDK is not in the inventory", label)
		}
		if e.Issue <= 0 {
			v.add("%s: issue must be a positive issue number", label)
		}
		if len(e.Departures) == 0 {
			v.add("%s: no departures; an entry names the failed assertions, not just the tuple", label)
		}
		for _, d := range e.Departures {
			if d.Assertion == "precondition" {
				v.add("%s: names precondition; an unmeasured tuple can never be a known failure", label)
			} else if !assertionName.MatchString(d.Assertion) {
				v.add("%s: assertion %q is outside the closed vocabulary", label, d.Assertion)
			}
		}
		if !tier1[e.SDK] {
			continue
		}
		m := abiCite.FindStringSubmatch(e.ABICite)
		if m == nil {
			v.add("%s: tier-1 SDK %s entry is not a recorded departure: abi_cite must name a line of ABI.md as ABI.md:<line>", label, e.SDK)
			continue
		}
		data, err := t.source(m[1])
		if err != nil {
			v.add("%s: abi_cite %s: %v", label, e.ABICite, err)
			continue
		}
		lines := strings.Split(string(data), "\n")
		line, _ := strconv.Atoi(m[2])
		token := fmt.Sprintf("#%d", e.Issue)
		if line > len(lines) || !strings.Contains(lines[line-1], token) {
			v.add("%s: tier-1 SDK %s entry is not a recorded departure: %s does not carry %s", label, e.SDK, e.ABICite, token)
		}
	}
	slices.Sort(v)
	return v
}
