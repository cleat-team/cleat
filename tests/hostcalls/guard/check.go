package guard

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var sdkABIs = map[string]ABI{
	"go": Core, "rust": Core, "java": Core, "typescript": Core,
	"python": Component, "csharp": Component,
}

var permanent = map[string]bool{
	"wit:durable-register-query-handler": true,
	"core:cleat_poll_work":               true,
	"core:cleat_complete":                true,
	"core:cleat_register_query_handler":  true,
}

var pending = regexp.MustCompile(`^pending:\s+(.+?)\s+#([1-9][0-9]*)$`)

func pendingIssue(reason string) string {
	parts := pending.FindStringSubmatch(strings.TrimSpace(reason))
	if len(parts) != 0 && substantive(parts[1]) {
		return parts[2]
	}
	return ""
}

func substantive(reason string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(reason)) >= 16
}

type violations []string

func (v *violations) add(format string, args ...any) {
	*v = append(*v, fmt.Sprintf(format, args...))
}

// CheckTree checks tree inputs at either milestone. Result-based coverage is
// checked separately by the aggregate once results exist.
func CheckTree(t Tree) []string {
	var v violations
	for name, abi := range sdkABIs {
		sdk, exists := t.Inventory.SDKs[name]
		if !exists {
			v.add("SDK %s missing from inventory", name)
			continue
		}
		if sdk.ABI != abi {
			v.add("SDK %s ABI %q, want %q", name, sdk.ABI, abi)
		}
		v.checkSDK(t.Milestone, t.Universe[abi], name, sdk)
	}
	for name := range t.Inventory.SDKs {
		if _, ok := sdkABIs[name]; !ok {
			v.add("SDK %s not in the universe", name)
		}
	}
	if t.Milestone == GatedMilestone {
		for _, name := range t.Tier1 {
			if t.Inventory.SDKs[name].Leg != "required" {
				v.add("tier-1 SDK %s leg not required", name)
			}
		}
	}
	index := v.checkCallTable(t)
	if len(t.Cases) != 0 {
		codes, err := loadCodes(t)
		if err != nil {
			v.add("code declarations: %v", err)
		}
		for path, file := range t.Cases {
			var found violations
			row, ok := index.names[file.Call]
			switch {
			case !ok:
				found.add("%s: case file has no call-table row", file.Call)
			case row.Class != file.Class:
				found.add("%s: case class %s disagrees with call-table class %s", file.Call, file.Class, row.Class)
			}
			if path != casePath(file.Call) || row.Cases != "required" {
				found.add("%s: case file requires a required row and canonical path %s", file.Call, casePath(file.Call))
			}
			found.checkCaseFile(t, file, codes, row, index)
			for _, msg := range found {
				v.add("%s: %s", path, msg)
			}
		}
	}
	slices.Sort(v)
	return v
}

func (v *violations) checkSDK(m Milestone, universe map[string][]string, name string, sdk SDK) {
	if sdk.Leg != "required" && pendingIssue(sdk.Leg) == "" {
		v.add("SDK %s leg needs required or a pending reason and issue", name)
	}
	for id := range universe {
		if _, ok := sdk.Identities[id]; !ok {
			v.add("%s (%s): identity missing from the inventory", id, name)
		}
	}
	for id, row := range sdk.Identities {
		label := fmt.Sprintf("%s (%s)", id, name)
		if _, ok := universe[id]; !ok {
			v.add("%s: identity not in the universe", label)
		}
		switch row.Status {
		case "covered":
			if m == InventoryMilestone {
				v.add("%s: covered before the gated milestone", label)
			}
		case "listed":
			rest, isPermanent := strings.CutPrefix(row.Reason, "permanent:")
			switch {
			case strings.TrimSpace(row.Reason) == "":
				v.add("%s: listed without reason", label)
			case isPermanent:
				if !permanent[id] || !substantive(rest) {
					v.add("%s: permanent requires a K5 identity and a substantive reason", label)
				}
			case pendingIssue(row.Reason) == "":
				v.add("%s: listed reason needs a pending or permanent prefix, a substantive reason and an issue for pending", label)
			}
		default:
			v.add("%s: invalid status %q", label, row.Status)
		}
	}
	for id, reason := range sdk.ExpectedUnsupported {
		issue := pendingIssue(reason)
		row := sdk.Identities[id]
		rowIssue := pendingIssue(row.Reason)
		if _, ok := universe[id]; !ok {
			v.add("%s (%s): expected gap not in the universe", id, name)
		}
		switch {
		case row.Status == "covered":
			v.add("%s (%s): expected gap for a covered identity", id, name)
		case issue == "" || row.Status != "listed" || issue != rowIssue:
			v.add("expected gap does not match the inventory: %s (%s), issues #%s and #%s", id, name, issue, rowIssue)
		}
	}
	for field, gap := range sdk.FailureGaps {
		if pendingIssue(gap) == "" {
			v.add("SDK %s failure gap %s needs a pending reason and issue", name, field)
		}
		if slices.Contains(sdk.FailureSurface, field) {
			v.add("SDK %s field %s in both failure_surface and failure_gaps", name, field)
		}
	}
	for op, reason := range sdk.Ambient.Outside {
		if !substantive(reason) {
			v.add("SDK %s ambient outside %s without reason", name, op)
		}
	}
	for op, pattern := range sdk.Ambient.InStep {
		for _, dispatch := range pattern {
			if !substantive(dispatch.Reason) {
				v.add("SDK %s ambient in-step %s dispatch %s without reason", name, op, dispatch.Op)
			}
		}
	}
}
