package guard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const root = "../../.."

func treeFor(t *testing.T, m Milestone) Tree {
	t.Helper()
	tree, err := LoadTree(root)
	if err != nil {
		t.Fatal(err)
	}
	tree.Milestone = m
	// The guard's fixtures build their own case files over a tree that has none. The real tree's K3 rows are required with files since S1b-2b, so a
	// fixture starts from the same rows with every case file removed and its row pending again; the real tree is read by the tests that say so.
	tree.Calls.Calls = slices.Clone(tree.Calls.Calls)
	for i := range tree.Calls.Calls {
		if tree.Calls.Calls[i].Cases == "required" {
			// `#1` is a placeholder, not a claim about an issue: guard.check calls a pending row's reason invalid without an issue-shaped token
			// (calls.go's "needs required or a pending reason with an issue number"), and this is a fixture row, not the real case table.
			tree.Calls.Calls[i].Cases = "pending: the fixture writes its own case file #1"
		}
	}
	tree.Cases = make(map[string]CaseFile)
	// The real inventory carries `covered` rows since S3b. A fixture that builds its own case files over a tree with none would otherwise report every
	// one of them as "covered ... but its case file is not required"; the fixture starts from the same rows `listed`, with the permanent records kept
	// (their reason says why they are never measured, not that they are waiting).
	for name, sdk := range tree.Inventory.SDKs {
		ids := make(map[string]Listing, len(sdk.Identities))
		for id, listing := range sdk.Identities {
			if listing.Status == "covered" {
				// `#1` is the same placeholder as above: guard.check requires an issue-shaped token on a pending reason, and this row is the fixture's.
				listing = Listing{Status: "listed", Reason: "pending: the fixture writes its own case file and results #1"}
			}
			ids[id] = listing
		}
		sdk.Identities = ids
		tree.Inventory.SDKs[name] = sdk
	}
	for _, name := range tree.Tier1 {
		sdk := tree.Inventory.SDKs[name]
		sdk.Leg = "required"
		tree.Inventory.SDKs[name] = sdk
	}
	return tree
}

func assertViolations(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(want) == 0 && len(got) != 0 {
		t.Fatalf("clean control: %v", got)
	}
	if len(want) == 0 {
		t.Log("clean control: no violations")
	}
	for _, fragment := range want {
		index := slices.IndexFunc(got, func(msg string) bool { return strings.Contains(msg, fragment) })
		if index < 0 {
			t.Errorf("missing violation %q in %v", fragment, got)
		} else {
			t.Logf("broken control: %s", got[index])
		}
	}
}

func TestInventoryControls(t *testing.T) {
	for _, milestone := range []Milestone{InventoryMilestone, GatedMilestone} {
		t.Run(string(milestone), func(t *testing.T) {
			for _, tc := range []struct {
				name string
				edit func(*Tree)
				want []string
			}{
				{"covered with no O", func(tree *Tree) {
					tree.Inventory.SDKs["go"].Identities["core:cleat_version"] = Listing{Status: "covered"}
				}, map[Milestone][]string{InventoryMilestone: {"core:cleat_version (go): covered before the gated milestone"}}[milestone]},
				{"tier-1 leg pending", func(tree *Tree) {
					sdk := tree.Inventory.SDKs["python"]
					sdk.Leg = "pending: the Python guest is scheduled for S2 #4193"
					tree.Inventory.SDKs["python"] = sdk
				}, map[Milestone][]string{GatedMilestone: {"tier-1 SDK python leg not required"}}[milestone]},
				{"expected gap mismatch", func(tree *Tree) {
					sdk := tree.Inventory.SDKs["go"]
					sdk.Identities["core:cleat_version"] = Listing{"listed", "pending: the conformance case is scheduled #2"}
					sdk.ExpectedUnsupported["core:cleat_version"] = "pending: example binding gap for version #1"
				}, []string{"expected gap does not match the inventory: core:cleat_version (go), issues #1 and #2"}},
				{"expected gap on covered", func(tree *Tree) {
					sdk := tree.Inventory.SDKs["go"]
					sdk.Identities["core:cleat_version"] = Listing{Status: "covered"}
					sdk.ExpectedUnsupported["core:cleat_version"] = "pending: example binding gap for version #1"
				}, []string{"core:cleat_version (go): expected gap for a covered identity"}},
				{"listed without reason", func(tree *Tree) {
					tree.Inventory.SDKs["go"].Identities["core:cleat_version"] = Listing{Status: "listed"}
				}, []string{"core:cleat_version (go): listed without reason"}},
				{"inventory-only identity", func(tree *Tree) {
					tree.Inventory.SDKs["go"].Identities["core:cleat_retired"] = Listing{"listed", "pending: a retired identity in the inventory #4193"}
				}, []string{"core:cleat_retired (go): identity not in the universe"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					tree := treeFor(t, milestone)
					assertViolations(t, CheckTree(tree))
					if tc.name == "covered with no O" {
						requiredCase(t, &tree, "durable-version")
					}
					tc.edit(&tree)
					assertViolations(t, CheckTree(tree), tc.want...)
				})
			}
			t.Run("matching expected gap", func(t *testing.T) {
				tree := treeFor(t, milestone)
				sdk := tree.Inventory.SDKs["go"]
				sdk.Identities["core:cleat_version"] = Listing{"listed", "pending: the conformance case is scheduled #2"}
				sdk.ExpectedUnsupported["core:cleat_version"] = "pending: example binding gap for version #2"
				assertViolations(t, CheckTree(tree))
			})

			t.Run("export missing from inventory", func(t *testing.T) {
				tree := treeFor(t, milestone)
				assertViolations(t, CheckTree(tree))
				imports, err := os.ReadFile(filepath.Join(root, "engine/imports.go"))
				if err != nil {
					t.Fatal(err)
				}
				wit, err := os.ReadFile(filepath.Join(root, "python-sdk/wit/cleat.wit"))
				if err != nil {
					t.Fatal(err)
				}
				imports = []byte(strings.Replace(string(imports), `}).Export("cleat_call")`, `}).Export("cleat_call").Export("cleat_s0_control")`, 1))
				tree.Universe, err = ExtractUniverse(imports, wit)
				if err != nil {
					t.Fatal(err)
				}
				assertViolations(t, CheckTree(tree),
					"core:cleat_s0_control (go): identity missing",
					"core:cleat_s0_control (rust): identity missing",
					"core:cleat_s0_control (java): identity missing",
					"core:cleat_s0_control (typescript): identity missing")
			})
		})
	}
}

func cleanCase() CaseFile {
	f := CaseFile{
		Call: "durable-await-signals", Class: "K2", NA: make(map[string]string), Codes: make(map[string]CodeDecision),
		Requires: []string{"D0.refused"},
		Cases: []Case{{ID: "await-signals/control"}, {
			ID: "await-signals/d0", Scaffold: "defer", Steps: []Step{{Op: "await_signals"}},
			Credits: []Credit{{Outcome: "D0.refused", Step: "x"}},
		}},
	}
	for _, id := range strings.Fields("S.value U.wait D1.stop D1.wake D2.continue R.recorded R.wake L.timeout.neg L.timeout.zero L.timeout.max L.timeout.wrap N.no-store V.names V.timeout-ms") {
		f.NA[id] = "fixture reason for this outcome"
	}
	for _, key := range strings.Fields("0 1 2 3 4 5 6 7 8") {
		f.Codes[key] = CodeDecision{NA: "fixture reason for this failure code"}
	}
	return f
}

func withCredit(f *CaseFile, id string) *Case {
	c := &f.Cases[0]
	f.Requires = append(f.Requires, id)
	delete(f.NA, id)
	c.Steps = []Step{{Op: "service"}}
	c.Credits = []Credit{{Outcome: id, Step: "0"}}
	c.Replay = &Replay{Expect: "recorded"}
	c.Want.Trace = map[Mode]Trace{
		"fresh":  {Sequence: strings.Split("open 0|0 service|close 0|end completed", "|"), Omitted: []string{}},
		"replay": {AliasFresh: true, Omitted: []string{}},
	}
	return c
}

func TestCaseControls(t *testing.T) {
	for _, milestone := range []Milestone{InventoryMilestone, GatedMilestone} {
		t.Run(string(milestone), func(t *testing.T) {
			tree := treeFor(t, milestone)
			tree.sources = map[string][]byte{"engine/s0_control.go": []byte("package engine\nvar xOutputTruncatedSuffix = 7\n")}
			tree.tracked["engine/s0_control.go"] = true
			check := func(t *testing.T, f CaseFile, want ...string) {
				t.Helper()
				for i := range tree.Calls.Calls {
					if tree.Calls.Calls[i].Call == f.Call {
						tree.Calls.Calls[i].Cases = "required"
					}
				}
				tree.Cases[casePath(f.Call)] = f
				assertViolations(t, CheckTree(tree), want...)
			}
			for _, tc := range []struct {
				name  string
				setup func(*CaseFile)
				edit  func(*CaseFile)
				want  string
			}{
				{"missing floor", nil, func(f *CaseFile) { delete(f.NA, "L.timeout.zero") }, "floor ID not declared: L.timeout.zero"},
				{"empty NA", nil, func(f *CaseFile) { f.NA["L.timeout.zero"] = "" }, "L.timeout.zero na without a reason"},
				{"missing code", nil, func(f *CaseFile) { delete(f.Codes, "4") }, "code 4 not declared"},
				{"missing parameter", nil, func(f *CaseFile) { delete(f.NA, "V.timeout-ms") }, "parameter not declared: V.timeout-ms"},
				{"missing replay", func(f *CaseFile) { withCredit(f, "S.value") }, func(f *CaseFile) { f.Cases[0].Replay = nil }, "credit S.value needs mode replay, which needs a replay block"},
				{"missing wake", func(f *CaseFile) {
					c := withCredit(f, "D1.wake")
					c.Scaffold = "defer"
					c.Credits[0].Step = "x"
					c.Want.Trace = nil
					c.Wake = map[string]json.RawMessage{}
				}, func(f *CaseFile) { f.Cases[0].Wake = nil }, "credit D1.wake needs mode g2, which needs a wake block"},
				{"missing omitted step", func(f *CaseFile) {
					c := withCredit(f, "S.value")
					c.Steps = append(c.Steps, Step{Op: "service"}, Step{Op: "service"})
					fresh := Trace{Sequence: strings.Split("open 0|0 service|close 0|open 1|1 service|close 1|end completed", "|"), Omitted: []string{"2"}}
					c.Want.Trace["fresh"] = fresh
					c.Want.Trace["replay"] = fresh
				}, func(f *CaseFile) {
					trace := f.Cases[0].Want.Trace["fresh"]
					trace.Omitted = []string{}
					f.Cases[0].Want.Trace["fresh"] = trace
				}, "fresh: step 2 in neither sequence nor omitted"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					f := cleanCase()
					if tc.setup != nil {
						tc.setup(&f)
					}
					check(t, f)
					tc.edit(&f)
					check(t, f, tc.want)
				})
			}
			t.Run("zero cases", func(t *testing.T) {
				f := cleanCase()
				check(t, f)
				f.Cases = nil
				check(t, f, "case file has zero cases")
			})

			f := cleanCase()
			withCredit(&f, "F.code7")
			for _, tc := range []struct{ cite, want string }{
				{"engine/memory.go:354", ""},
				{"engine/callerrors.go:277", ""},
				{"engine/memory.go:327", "engine/memory.go:327 is the declaration of errCodeOutputTruncated"},
				{"engine/memory.go:1", "engine/memory.go:1 carries none of callErrorOutputTruncated, errCodeOutputTruncated: // Package host provides"},
				{"engine/s0_control.go:2", "engine/s0_control.go:2 carries none of callErrorOutputTruncated, errCodeOutputTruncated: var xOutputTruncatedSuffix"},
				{"engine/absent.go:1", "engine/absent.go:1 is untracked"},
				{"engine/memory.go:999999", "engine/memory.go:999999 line does not exist"},
			} {
				t.Run(tc.cite, func(t *testing.T) {
					f.Codes["7"] = CodeDecision{ProducedAt: "engine/memory.go:354"}
					check(t, f)
					f.Codes["7"] = CodeDecision{ProducedAt: tc.cite}
					if tc.want == "" {
						check(t, f)
					} else {
						check(t, f, tc.want)
					}
				})
			}
			t.Run("undeclared production token", func(t *testing.T) {
				f := cleanCase()
				f.Codes["1"] = CodeDecision{}
				check(t, f)
				tree.sources["engine/s0_control.go"] = []byte("package engine\nconst errCodeTimeout byte = 1\n")
				defer delete(tree.sources, "engine/s0_control.go")
				check(t, f, "code 1 needs produced_at or na")
			})
		})
	}
}

func TestTraceControls(t *testing.T) {
	const h = "open 0|0 defer|close 0|open 1|1 defer|close 1|open 2|2 service refused stop|drain host|open 1.0|1.0 service|close 1.0|open 1.1|1.1 X suspends|open 0.0|0.0 service|close 0.0|end suspended <reason>"
	for _, milestone := range []Milestone{InventoryMilestone, GatedMilestone} {
		t.Run(string(milestone), func(t *testing.T) {
			// The literal h fixture exercises the same validator as case-file traces.
			paths := map[string]bool{"0": true, "1": true, "2": true, "0.0": true, "1.0": true, "1.1": true, "1.2": true}
			for _, tc := range []struct{ drop, want string }{
				{"", ""},
				{"close 0.0", "step 0.0 has open and no close, and its dispatch carries no stop token"},
				{"close 1.0", `body "1" has 2 unclosed steps: 1.0, 1.1`},
			} {
				t.Run(tc.drop, func(t *testing.T) {
					trace := Trace{Sequence: strings.Split(h, "|"), Omitted: []string{"1.2"}}
					var clean violations
					clean.checkTrace("h", paths, trace)
					assertViolations(t, clean)
					trace.Sequence = slices.DeleteFunc(trace.Sequence, func(token string) bool { return token == tc.drop })
					var got violations
					got.checkTrace("h", paths, trace)
					if tc.want == "" {
						assertViolations(t, got)
					} else {
						assertViolations(t, got, tc.want)
					}
				})
			}
		})
	}
}

func TestModeTable(t *testing.T) {
	for _, milestone := range []Milestone{InventoryMilestone, GatedMilestone} {
		t.Run(string(milestone), func(t *testing.T) {
			literalReplay := []ModeRule{{"fresh", "want.trace.fresh", ""}, {"replay", "want.trace.replay", "replay"}}
			literalWake := []ModeRule{{"fresh", "want.trace.fresh", ""}, {"wake", "want.trace.wake", "wake"}}
			d0 := []ModeRule{{"d0", "d0 template", ""}}
			waits := []ModeRule{{"g1", "g1 template", ""}, {"g2", "g2 template", "wake"}}
			for outcome, want := range map[string][]ModeRule{
				"S.value": literalReplay, "F.code7": literalReplay, "L.timeout.zero": literalReplay,
				"V.timeout-ms": literalReplay, "N.no-store": literalReplay,
				"R.recorded": literalReplay, "R.reenter": literalReplay, "R.diverge": literalReplay,
				"U.wait": literalWake, "R.wake": literalWake,
				// An interruption exists only in the wake replay, so an I.* credit derives that one tuple and no fresh or replay one (cleat#5183).
				"I.attempt": {{"wake", "want.trace.wake", "wake"}}, "I.update-inside-slice": {{"wake", "want.trace.wake", "wake"}},
				"D0.refused": d0, "D0.suspends": d0, "D3.answers": d0,
				"D0.registration": {{"d0reg", "d0reg template", ""}},
				"D1.stop":         waits, "D1.wake": waits,
				"D2.continue":  {{"h", "h template", ""}},
				"R.wake-extra": nil, "D1.other": nil,
			} {
				if got := ModesForOutcome(outcome); !reflect.DeepEqual(got, want) {
					t.Errorf("%s: got %+v, want %+v", outcome, got, want)
				}
			}
		})
	}
}

func TestMilestoneFromIndex(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := treeIndex(dir); err == nil || !strings.Contains(err.Error(), "git rev-parse") {
		t.Fatalf("expected Git failure, got %v", err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	expect := func(want Milestone) {
		t.Helper()
		_, got, err := treeIndex(dir)
		if err != nil || got != want {
			t.Fatalf("milestone %q, want %q: %v", got, want, err)
		}
	}
	git("init", "-q")
	expect(InventoryMilestone)
	path := filepath.Join(dir, workflow)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("name: control\n"), 0600); err != nil {
		t.Fatal(err)
	}
	expect(InventoryMilestone)
	git("add", "--", workflow)
	expect(GatedMilestone)
}

func TestStrictSchema(t *testing.T) {
	const good = `{"call":"version","class":"K3","cases":[{"id":"version/scaffold","host":{"seed":{"child:c1":{"state":"running"}}},"steps":[{"op":"defer","body":[{"op":"service","args":{"n":18446744073709551615}}]}],"credits":[{"outcome":"V.arg","step":"0.0","layers":["sdk","host"]}],"only_abi":{"abis":["core"],"why":"fixture ABI restriction"},"want":{"suspended":{"reason_contains":"waiting"},"trace":{"fresh":{"sequence":["end suspended waiting"],"omitted":["0","0.0"]},"wake":{"sequence":"fresh","omitted":[]}}},"wake":{"deliver_signal":{"name":"approve"}}}]}`
	var f CaseFile
	if err := decode([]byte(good), &f); err != nil {
		t.Fatal(err)
	}
	if got := string(f.Cases[0].Steps[0].Body[0].Args["n"]); got != "18446744073709551615" {
		t.Fatalf("argument precision lost: %s", got)
	}
	for _, tc := range []struct{ from, to, want string }{
		{`"id":`, `"targets":{},"id":`, `unknown field "targets"`},
		{`"id":`, `"modes":[],"id":`, `unknown field "modes"`},
		{`"class":`, `"d_slot":{},"class":`, `unknown field "d_slot"`},
		{`"class":`, `"step":"version","class":`, `unknown field "step"`},
		{`,"omitted":[]`, "", "trace requires an omitted list"},
		{`"sequence":"fresh"`, `"sequence":"replay"`, "trace sequence must be"},
		{`"deliver_signal":{"name":"approve"}}}]}`, `"deliver_signal":{"name":"approve"}}}]} {}`, "trailing JSON"},
	} {
		body := strings.Replace(good, tc.from, tc.to, 1)
		var broken CaseFile
		if err := decode([]byte(body), &broken); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
}

func TestTracePartitionAndStop(t *testing.T) {
	paths := map[string]bool{"0": true, "1": true}
	for _, tc := range []struct {
		name, sequence string
		omitted        []string
		want           string
	}{
		{"overlap", "open 0|0 service|close 0|open 1|1 service|close 1|end completed", []string{"0"}, "step 0 in both sequence and omitted"},
		{"early end", "open 0|0 service|close 0|end completed|open 1|1 service|close 1|end completed", nil, "end token is not terminal"},
		{"same body after stop", "open 0|0 service refused stop code=7|open 1|1 service|close 1|end suspended control", nil, "step 1 opened after stop in the same body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var clean, got violations
			clean.checkTrace("fresh", paths, Trace{Sequence: strings.Split("open 0|0 service|close 0|open 1|1 service|close 1|end completed", "|"), Omitted: []string{}})
			assertViolations(t, clean)
			got.checkTrace("fresh", paths, Trace{Sequence: strings.Split(tc.sequence, "|"), Omitted: tc.omitted})
			assertViolations(t, got, tc.want)
		})
	}
}

// A step that SUSPENDS the run behind an ordinary answer (continue-as-new, a contended set-scope) does not unwind the guest, so the guest opens its next
// step and that step's call is refused with the stop word. The rule that a body opens nothing after a stop is for a stop the guest was told about; the
// known-positive is a later call that is NOT refused, which would be a fresh call made after a suspension. TestTracePartitionAndStop keeps the rule for a
// stop the guest was told about.
func TestTraceSuspendThenRefusedCall(t *testing.T) {
	paths := map[string]bool{"0": true, "1": true}
	var ok, bad violations
	ok.checkTrace("fresh", paths, Trace{Sequence: strings.Split("open 0|0 continue_as_new suspends|close 0|open 1|1 service stop|end suspended continue_as_new", "|"), Omitted: []string{}})
	assertViolations(t, ok)
	bad.checkTrace("fresh", paths, Trace{Sequence: strings.Split("open 0|0 continue_as_new suspends|close 0|open 1|1 service|close 1|end suspended continue_as_new", "|"), Omitted: []string{}})
	assertViolations(t, bad, "step 1 dispatched after an earlier step of its body suspended, and the dispatch is not refused with stop")
	// A later step that opens and closes without dispatching anything would say nothing about whether its call was refused.
	var silent violations
	silent.checkTrace("fresh", paths, Trace{Sequence: strings.Split("open 0|0 continue_as_new suspends|close 0|open 1|close 1|end suspended continue_as_new", "|"), Omitted: []string{}})
	assertViolations(t, silent, "step 1 closed with no dispatch after an earlier step of its body suspended")
	// A wait unwinds the guest: a step opened after `sleep suspends` is refused whatever its dispatch carries.
	var wait violations
	wait.checkTrace("fresh", paths, Trace{Sequence: strings.Split("open 0|0 sleep suspends|close 0|open 1|1 service stop|end suspended sleep", "|"), Omitted: []string{}})
	assertViolations(t, wait, "step 1 opened after stop in the same body")
}

func TestExtractUniverse(t *testing.T) {
	imports := []byte(`package engine
 func register() {
  // builder.Export("comment")
  _ = ` + "`" + `builder.Export("string_literal")` + "`" + `
  builder.Export("cleat_control")
 }`)
	wit := []byte(`
 interface host {
  control: func(
   payload: option<tuple<string, u64>>,
   // ignored: func();
   timeout-ms: u64
  ) -> string;
 }
 world guest {
  export run: func();
 }`)
	got, err := ExtractUniverse(imports, wit)
	if err != nil {
		t.Fatal(err)
	}
	want := Universe{Core: {"core:cleat_control": nil}, Component: {"wit:control": {"payload", "timeout-ms"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("universe = %#v, want %#v", got, want)
	}
}
