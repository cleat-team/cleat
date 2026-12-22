//go:build cgo

package runner

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// d0End is the terminal token of a d0 run. The design left the reason a frontier refusal leaves in SuspendResult unmeasured and said this slice's
// known-positive would observe it; TestD0TemplateAgainstTheRealEngine did, on 2026-12-17, and it is `workflow suspended`. The D3.answers row ends the
// same way by the same path (the host drain after a refused marker) but is not measured by any test in this slice.
const d0End = "end suspended workflow suspended"

// D0Template is the `d0` scaffold's expected token sequence for the call under test X (section 3.6), written before the run and fixed. The runner
// fills in only X's op and X's flags, which come from the call's declared d_slot and never from the run:
//
//	D0.refused:  open 0, 0 defer, close 0, open 1, 1 X [refused] stop, drain host, open 0.0, 0.0 service, close 0.0, end suspended <reason>    (omitted 2)
//	D0.suspends: the same with X's flag `suspends`
//	D3.answers:  open 0, 0 defer, close 0, open 1, 1 X, close 1, open 2, 2 service refused stop, drain host, open 0.0, 0.0 service, close 0.0, end suspended
//
// `refused stop` is X's flag set when the slot is by spec-refuse or spec-default, and `stop` alone when it is inline (no dispatcher decision, so
// `refused` is absent).
func D0Template(slot guard.DeferSlot, op string) (tokens, omitted []string, err error) {
	return D0TemplateFor(slot, op, "")
}

// D0TemplateFor is D0Template with the terminal reason of a `D0.suspends` slot. A call that suspends ends the run with ITS OWN reason (a sleep:
// `cleat_sleep(<n>ms)`, engine/durablecalls.go:1005-1017), not with the frontier refusal's `workflow suspended` (d0End), which only a refused or
// answered X leaves. An empty reason keeps d0End, which is what the slots that do not suspend always use and what D0Template's callers get.
func D0TemplateFor(slot guard.DeferSlot, op, reason string) (tokens, omitted []string, err error) {
	flags := ""
	end := d0End
	switch slot.ID {
	case "D0.refused":
		flags = " refused stop"
		if slot.By == "inline" {
			flags = " stop"
		}
	case "D0.suspends":
		flags = " suspends"
		if reason != "" {
			end = "end suspended " + reason
		}
	case "D3.answers":
		return []string{"open 0", "0 defer", "close 0", "open 1", "1 " + op, "close 1", "open 2", "2 service refused stop", "drain host",
			"open 0.0", "0.0 service", "close 0.0", d0End}, nil, nil
	default:
		return nil, nil, fmt.Errorf("slot %q has no d0 template", slot.ID)
	}
	return []string{"open 0", "0 defer", "close 0", "open 1", "1 " + op + flags, "drain host", "open 0.0", "0.0 service", "close 0.0", end}, []string{"2"}, nil
}

// D0Verdict is the comparison's answer: Pass, Fail with the first difference, or Unmeasured with one line per reason. Notes records what a
// comparison tolerated without changing the verdict (CompareScaffold's update poll); CompareD0 never sets it.
type D0Verdict struct {
	Status     string // "pass", "fail" or "unmeasured"
	Difference string
	Reasons    []string
	Notes      []string
}

// CompareD0 compares observed tokens with the d0 template. stepIdentity maps a step path to the identity its declared op's dispatch stands for, and
// sources says which flags each identity can produce (core identities can produce all of them; a component's come from the classifier).
//
//   - Precondition: `open 1` must be followed by a dispatch inside step 1, or X never entered the host and the tuple is UNMEASURED.
//   - A flag with no source on its identity is dropped from the template token and the observed token alike. If every token then agrees the tuple is
//     UNMEASURED, one line per dropped flag; if another token differs it FAILS there, because that difference does not depend on the missing flag.
//     So a guest that ran on past a refusal shows `close 1` where the template has `drain host`, whatever the flag says.
func CompareD0(template, observed []string, stepIdentity map[string]string, sources map[string]engine.HostCallFlagSources) D0Verdict {
	if i := slices.Index(observed, "open 1"); i >= 0 && (i+1 >= len(observed) || !strings.HasPrefix(observed[i+1], "1 ")) {
		return D0Verdict{Status: "unmeasured", Reasons: []string{"X did not enter the host: `open 1` is followed by nothing inside step 1"}}
	}
	var reasons []string
	want, got := slices.Clone(template), slices.Clone(observed)
	for i, tok := range want {
		fields := strings.Fields(tok)
		if len(fields) < 3 {
			continue
		}
		path, identity := fields[0], stepIdentity[fields[0]]
		for _, flag := range fields[2:] {
			if hasSource(identity, flag, sources) {
				continue
			}
			reasons = append(reasons, fmt.Sprintf("`%s` has no source on %s at step %s", flag, identity, path))
			want[i] = dropFlag(want[i], flag)
			for j := range got {
				if strings.HasPrefix(got[j], path+" ") {
					got[j] = dropFlag(got[j], flag)
				}
			}
		}
	}
	if d := guard.FirstDifference("template", want, got); d != "" {
		return D0Verdict{Status: "fail", Difference: d}
	}
	if len(reasons) != 0 {
		return D0Verdict{Status: "unmeasured", Reasons: reasons}
	}
	return D0Verdict{Status: "pass"}
}

func dropFlag(token, flag string) string {
	fields := strings.Fields(token)
	return strings.Join(slices.DeleteFunc(fields, func(f string) bool { return f == flag }), " ")
}

func hasSource(identity, flag string, sources map[string]engine.HostCallFlagSources) bool {
	if strings.HasPrefix(identity, "core:") || identity == "" {
		return true
	}
	s := sources[identity]
	switch flag {
	case "refused":
		return s.Refused
	case "stop":
		return s.Stop
	case "suspends":
		return s.Suspends
	}
	return true
}

// CheckStopSources compares each observed stop with the identity's source description (section 3.6): a component dispatch that handed the guest a
// stop where the classifier says the callback has no stop source means the classifier and the engine disagree, and the tuple's flags cannot be
// trusted. Core identities always have a source, through the wrapper.
func CheckStopSources(raw []guard.Dispatch, sources map[string]engine.HostCallFlagSources) []string {
	var out []string
	for _, d := range raw {
		if d.Kind != "dispatch" || !d.Stop || strings.HasPrefix(d.Identity, "core:") {
			continue
		}
		if !sources[d.Identity].Stop {
			out = append(out, fmt.Sprintf("flag_sources says no `stop` source for %s, and the hook recorded one at seq %d", d.Identity, d.Seq))
		}
	}
	return out
}
