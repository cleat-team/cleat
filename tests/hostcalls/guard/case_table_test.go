package guard

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const fixtureReason = "fixture reason for this outcome"

func requiredCase(t *testing.T, tree *Tree, call string) CaseFile {
	t.Helper()
	r := editRow(t, tree, call)
	r.Cases = "required"
	f := CaseFile{Call: call, Class: r.Class, NA: make(map[string]string), Codes: make(map[string]CodeDecision)}
	for _, id := range floors[r.Class] {
		f.NA[id] = fixtureReason
	}
	for _, param := range tree.Universe[Component][r.Identities.name(Component)] {
		f.NA["V."+param] = fixtureReason
	}
	for i := range 9 {
		f.Codes[fmt.Sprint(i)] = CodeDecision{NA: fixtureReason}
	}
	f.Requires = []string{r.DSlot.ID}
	c := Case{
		ID: call + "/d0", Scaffold: "defer", Steps: []Step{{Op: r.Ops[0]}},
		Credits: []Credit{{Outcome: r.DSlot.ID, Step: "x"}},
	}
	if r.DSlot.When != nil && r.DSlot.When.Store != "" {
		c.Host.Stores = []string{r.DSlot.When.Store}
	}
	switch r.Ops[0] {
	case "await_promise":
		c.Steps[0] = referenceStep("await_promise", `{"$handle":"p1"}`)
		c.Host.SeedValues = rawMap("promise:p1", `{"state":"resolved","result":"1"}`)
		c.Want.Answer = rawMap("1", `{"status":"resolved","result":"1"}`)
	case "poll_child":
		c.Steps[0] = referenceStep("poll_child", `{"$handle":"c1"}`)
		c.Host.SeedValues = rawMap("child:c1", `{"state":"completed","result":"1"}`)
		c.Want.Answer = rawMap("1", `{"status":"completed","result":"1"}`)
	}
	f.Cases = []Case{c}
	tree.Cases[casePath(call)] = f
	return f
}

func rawMap(key, value string) map[string]json.RawMessage {
	return map[string]json.RawMessage{key: json.RawMessage(value)}
}

func referenceStep(op, value string) Step {
	return Step{Op: op, Args: rawMap("id", value)}
}

func TestCasePresenceControls(t *testing.T) {
	tree := treeFor(t, GatedMilestone)
	for _, row := range tree.Calls.Calls {
		if row.Class == "K3" {
			requiredCase(t, &tree, row.Call)
		}
	}
	check := func(t *testing.T, want ...string) { t.Helper(); assertViolations(t, CheckTree(tree), want...) }
	log := editRow(t, &tree, "durable-log")
	filename := casePath(log.Call)
	clean := tree.Cases[filename]
	check(t)
	delete(tree.Cases, filename)
	check(t, "durable-log: tests/hostcalls/cases/durable-log.json must exist iff cases is required")
	log.Cases = "pending: dropped"
	check(t, "durable-log: tests/hostcalls/cases/durable-log.json needs required or a pending reason with an issue number")
	log.Cases = "pending: fixture declines this case #1"
	check(t)
	goSDK := tree.Inventory.SDKs["go"]
	saved := goSDK.Identities["core:cleat_log"]
	goSDK.Identities["core:cleat_log"] = Listing{Status: "covered"}
	check(t, "durable-log: core:cleat_log is covered for go but its case file is not required")
	goSDK.Identities["core:cleat_log"] = saved
	log.Cases = "required"
	tree.Cases["tests/hostcalls/cases/nested/durable-log.json"] = clean
	check(t, "durable-log: tests/hostcalls/cases/durable-log.json must exist iff cases is required",
		"nested/durable-log.json: durable-log: case file requires a required row and canonical path")
	delete(tree.Cases, "tests/hostcalls/cases/nested/durable-log.json")
	tree.Cases[filename] = clean
	check(t)

	call := requiredCase(t, &tree, "durable-call")
	check(t)
	editRow(t, &tree, call.Call).Cases = "pending: fixture declines this case #1"
	check(t, "tests/hostcalls/cases/durable-call.json: durable-call: case file requires a required row")
}

func scriptCase(id, outcome string, ops ...string) Case {
	c := Case{ID: id, Credits: []Credit{{Outcome: outcome, Step: "0"}}, Replay: &Replay{Expect: "recorded"}}
	trace := Trace{}
	for i, op := range ops {
		c.Steps = append(c.Steps, Step{Op: op})
		trace.Sequence = append(trace.Sequence, fmt.Sprintf("open %d", i), fmt.Sprintf("%d %s", i, op), fmt.Sprintf("close %d", i))
	}
	trace.Sequence = append(trace.Sequence, "end completed")
	c.Want.Trace = map[Mode]Trace{"fresh": trace, "replay": {AliasFresh: true}, "wake": {AliasFresh: true}}
	return c
}

func TestHelperLosesTarget(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	tree.sources = map[string][]byte{"engine/fixture.go": []byte("package engine\nfunc (s *execSession) helper() {}\n")}
	tree.tracked["engine/fixture.go"] = true
	tree.Universe[Component]["wit:x-helper"] = nil
	tree.Universe[Core]["core:x_helper"] = nil
	for name, sdk := range tree.Inventory.SDKs {
		id := "core:x_helper"
		if sdk.ABI == Component {
			id = "wit:x-helper"
		}
		sdk.Identities[id] = Listing{Status: "listed", Reason: "pending: fixture helper issue #1"}
		tree.Inventory.SDKs[name] = sdk
	}
	tree.Calls.Calls = append(tree.Calls.Calls, CallRow{
		Call: "x-helper", Class: "K3", Identities: CallIdentities{WIT: "x-helper", Core: "x_helper"},
		Ops: []string{"x"}, Step: []byte("null"), Cases: "pending: fixture helper issue #1",
		DSlot: &DeferSlot{ID: "D3.answers", By: "no-refusal", Cite: "engine/fixture.go:2"},
	})
	f := requiredCase(t, &tree, "durable-version")
	f.Requires = append(f.Requires, "S.value", "R.recorded")
	delete(f.NA, "S.value")
	delete(f.NA, "R.recorded")
	f.Cases = append(f.Cases, scriptCase("version/value", "S.value", "version", "service"),
		scriptCase("version/replay-helper", "R.recorded", "version", "x"))
	tree.Cases[casePath(f.Call)] = f
	assertViolations(t, CheckTree(tree))
	c := &f.Cases[2]
	c.OnlyABI = &OnlyABI{ABIs: []ABI{Core}, Why: fixtureReason}
	assertViolations(t, CheckTree(tree), "only_abi not borne out by the call table: every op of the case has a component target")
	c.OnlyABI = nil
	helper := editRow(t, &tree, "x-helper")
	helper.Identities.Core = ""
	delete(tree.Universe[Core], "core:x_helper")
	for _, sdk := range tree.Inventory.SDKs {
		delete(sdk.Identities, "core:x_helper")
	}
	assertViolations(t, CheckTree(tree), "version/replay-helper step 1 op x has no target on core, and the case declares no only_abi")
	c.Replay.Steps = []Step{{Op: "version"}, {Op: "x"}}
	c.Steps[1].Op = "service"
	assertViolations(t, CheckTree(tree), "version/replay-helper step replay 1 op x has no target on core")
	c.Replay.Steps = nil
	c.Steps[1].Op = "x"
	c.OnlyABI = &OnlyABI{ABIs: []ABI{Component}, Why: fixtureReason}
	assertViolations(t, CheckTree(tree), "durable-version: required outcome R.recorded has no credit in a case that applies on core")
	helper.Identities.Core = "x_helper"
	assertViolations(t, CheckTree(tree), "call-table identity core:x_helper is not in the universe")
}

func TestHandleAndSlotControls(t *testing.T) {
	for _, tc := range []struct {
		name, call, want string
		edit             func(*Case)
	}{
		{"scaffold from", "durable-poll-child", "$from 0 in a case whose credits derive scaffold mode d0", func(c *Case) {
			c.Steps[0] = referenceStep("poll_child", `{"$from":"0"}`)
		}},
		{"non terminal", "durable-poll-child", "D3.answers on handle c1 seeded non-terminal", func(c *Case) {
			c.Host.SeedValues["child:c1"] = json.RawMessage(`{"state":"running"}`)
		}},
		{"runner owns completion instant", "durable-poll-child", "seed child:c1: completed_at belongs to the runner", func(c *Case) {
			c.Host.SeedValues["child:c1"] = json.RawMessage(`{"state":"completed","completed_at":null}`)
		}},
		{"poll during wake", "durable-poll-child", "poll_child on c1, which a wake block settles", func(c *Case) {
			c.Wake = rawMap("complete_child", `{"name":"c1"}`)
		}},
		{"missing update store", "durable-poll-update", "slot D0.refused needs when: {store: update}", func(c *Case) {
			c.Host.Stores = nil
		}},
		{"wrong promise settles", "durable-await-promise", "D1.stop on handle p1, which the wake block does not settle", func(c *Case) {
			c.Wake = rawMap("resolve_promise", `{"name":"p2"}`)
		}},
		{"unknown wait", "durable-await-promise", "$unknown x in a case crediting U.wait", func(c *Case) {
			c.Steps[0] = referenceStep("await_promise", `{"$unknown":"x"}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := treeFor(t, InventoryMilestone)
			f := requiredCase(t, &tree, tc.call)
			if tc.call == "durable-await-promise" {
				outcome := "D1.stop"
				c := Case{ID: "promise/wait", Scaffold: "defer"}
				if tc.name == "unknown wait" {
					outcome = "U.wait"
					c = scriptCase("promise/wait", outcome, "await_promise")
					c.Replay = nil
					delete(c.Want.Trace, "replay")
				}
				c.Steps = []Step{referenceStep("await_promise", `{"$handle":"p1"}`)}
				c.Host.SeedValues = rawMap("promise:p1", `{"state":"pending"}`)
				c.Host.SeedValues["promise:p2"] = json.RawMessage(`{"state":"pending"}`)
				c.Credits = []Credit{{Outcome: outcome, Step: "0"}}
				c.Wake = rawMap("resolve_promise", `{"name":"p1"}`)
				delete(f.NA, outcome)
				f.Requires = append(f.Requires, outcome)
				f.Cases = append(f.Cases, c)
				tree.Cases[casePath(f.Call)] = f
			}
			assertViolations(t, CheckTree(tree))
			tc.edit(&f.Cases[len(f.Cases)-1])
			assertViolations(t, CheckTree(tree), tc.want)
		})
	}
}

func TestRegistrationCoreException(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	f := requiredCase(t, &tree, "durable-defer")
	f.Requires = append(f.Requires, "D0.registration")
	f.Cases = append(f.Cases, Case{
		ID: "defer/registration", Scaffold: "defer", Steps: []Step{{Op: "defer"}},
		Credits: []Credit{{Outcome: "D0.registration", Step: "x"}},
	})
	tree.Cases[casePath(f.Call)] = f
	assertViolations(t, CheckTree(tree))
	f.Cases = slices.Delete(f.Cases, 0, 1)
	tree.Cases[casePath(f.Call)] = f
	assertViolations(t, CheckTree(tree), "durable-defer: required outcome D3.answers has no credit in a case that applies on core")
}

func TestNestedHandleReferences(t *testing.T) {
	c := Case{Steps: []Step{{Op: "defer", Body: []Step{
		{Op: "create_promise"}, referenceStep("await_promise", `{"nested":[{"$from":"0.0"}]}`),
	}}}}
	check := func(want ...string) {
		var v violations
		v.checkHandles("nested", c)
		assertViolations(t, v, want...)
	}
	check()
	c.Steps[0].Body[1] = referenceStep("await_promise", `{"nested":[{"$from":"0"},{"$handle":"no-seed"}]}`)
	check("step 0.1: $from 0 must name an earlier step in the same body", "step 0.1: $handle no-seed has no matching seed")
}

func TestOrderedWakeCompanions(t *testing.T) {
	for _, op := range []string{"await_all_children", "await_any_child"} {
		t.Run(op, func(t *testing.T) {
			c := Case{
				Steps:   []Step{referenceStep(op, `[{"$handle":"a"},{"$handle":"b"}]`), referenceStep(op, `[{"$handle":"a"},{"$handle":"b"}]`)},
				Credits: []Credit{{Outcome: "D1.stop", Step: "0"}, {Outcome: "D2.continue", Step: "1"}},
			}
			c.Host.SeedValues = rawMap("child:a", `{"state":"running"}`)
			c.Host.SeedValues["child:b"] = json.RawMessage(`{"state":"running"}`)
			c.Wake = rawMap("complete_child", `[{"name":"a"},{"name":"b"}]`)
			check := func(want ...string) {
				var v violations
				v.checkHandles(op, c)
				assertViolations(t, v, want...)
			}
			check()
			c.Steps[1] = referenceStep(op, `[{"$handle":"b"},{"$handle":"a"}]`)
			check("needs a U.wait or D1.stop companion with the same ordered seeded handles")
			c.Steps[1] = c.Steps[0]
			c.Wake = rawMap("complete_child", `{"name":"a"}`)
			if strings.Contains(op, "all") {
				check("on handle b, which the wake block does not settle")
			} else {
				check()
				c.Wake = rawMap("complete_child", `{"name":"other"}`)
				check("wake block does not settle any of [a b]")
			}
		})
	}
}
