//go:build cgo

package runner

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// LogAccesses reads the `log` boundary from the raw trace: a durable-log dispatch with no bracket marker. The log has no store to hook, and a
// bracket carrier is the runner's own, so it is not an access.
func LogAccesses(raw []guard.Dispatch) []Access {
	var out []Access
	for _, d := range raw {
		if d.Kind == "dispatch" && d.Bracket == "" && (d.Identity == "core:cleat_log" || d.Identity == "wit:durable-log") {
			out = append(out, Access{"log", "write", fmt.Sprint(d.Seq)})
		}
	}
	return out
}

// Unnamed checks the boundaries a case did not name. A boundary named in the case's effects (the prefix of each key, before its first dot) may be
// touched; any other must have no accesses at all, so a call that writes somewhere unexpected is a named difference.
func Unnamed(accesses []Access, named guard.Effects) []string {
	allowed := make(map[string]bool)
	for key := range named {
		boundary, _, _ := strings.Cut(key, ".")
		allowed[boundary] = true
	}
	counts := make(map[string]int)
	for _, a := range accesses {
		if !allowed[a.Boundary] {
			counts[a.Boundary]++
		}
	}
	var out []string
	for _, b := range Boundaries {
		if n := counts[b]; n != 0 {
			noun := "accesses"
			if n == 1 {
				noun = "access"
			}
			out = append(out, fmt.Sprintf("boundary %s has %d %s the case did not name", b, n, noun))
		}
	}
	slices.Sort(out)
	return out
}

// Unrecorded names the boundaries a case's effects mention that the runner records no accesses to: a name outside Boundaries, or one without a
// recorder (see Recording). An effect asserted on such a boundary would be compared against nothing, so the tuple is UNMEASURED, not passed.
func Unrecorded(named guard.Effects) []string {
	var out []string
	seen := make(map[string]bool)
	for key := range named {
		boundary, _, _ := strings.Cut(key, ".")
		if seen[boundary] || slices.Contains(Recording, boundary) {
			continue
		}
		seen[boundary] = true
		out = append(out, fmt.Sprintf("boundary %s is named in want.effects and the runner records no accesses to it: UNMEASURED", boundary))
	}
	slices.Sort(out)
	return out
}
