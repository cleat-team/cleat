package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
	"github.com/cleat-team/cleat/tests/hostcalls/legmeta"
)

// finding is one thing the aggregate will not accept. Class decides the exit: any unmeasured makes it 2, else any
// failure makes it 1. Every finding carries its own text, and the text names the thing and why -- a verdict alone
// cannot say "did not run" (design section 7.3).
type finding struct {
	Class string // classFailure or classUnmeasured
	Text  string
}

const (
	classFailure    = "failure"
	classUnmeasured = "unmeasured"
)

// legJobName is the display name of one required leg's job. It lives in one function because the jobs API, the
// edit-gate's `--require` and this command must agree on it: a mismatch makes every required leg read "no such job in
// this run attempt", which is an UNMEASURED run that looks like a cancelled one.
func legJobName(sdk string) string { return "hostcalls (" + sdk + ")" }

// aggregate is the whole of design section 7.4 step 5 over data it is handed: no environment, no clock, no network.
// run supplies all of those and prints what this returns.
//
//	root       the repository root; legmeta.Header runs `git rev-parse` and reads the digest inputs from it
//	tree       the checked-out tree (guard.LoadTree)
//	results    each leg's parsed artifact, by SDK, from -results <dir>
//	jobs       this run attempt's job display name -> conclusion, from -jobs <file>
//	stdout     receives the `checked <n> of <m>` line
//	summary    receives the summary matrix
func aggregate(root, invocation string, tree guard.Tree, results map[string]guard.Results, jobs map[string]string, stdout, summary io.Writer) ([]finding, int) {
	var findings []finding
	add := func(class, format string, args ...any) {
		findings = append(findings, finding{Class: class, Text: fmt.Sprintf(format, args...)})
	}
	fail := func(format string, args ...any) { add(classFailure, format, args...) }
	unmeasured := func(format string, args ...any) { add(classUnmeasured, format, args...) }

	// Every SDK the run has anything to say about: the required legs, plus any SDK that uploaded an artifact. A
	// non-required SDK's artifact is still parsed so the matrix can show its tuples (step 5.1).
	seen := make(map[string]bool)
	for sdk := range results {
		seen[sdk] = true
	}
	for sdk, entry := range tree.Inventory.SDKs {
		if entry.Leg == "required" {
			seen[sdk] = true
		}
	}
	sdks := make([]string, 0, len(seen))
	for sdk := range seen {
		sdks = append(sdks, sdk)
	}
	sort.Strings(sdks)

	// Step 5.1: this run attempt's job conclusions, by display name. `success` is required for every required leg;
	// `failure` is a finding; anything else, including no such job, is UNMEASURED. A leg that did not conclude
	// success contributes no credit, whatever its artifact says.
	qualifying := make(map[string]bool)
	for _, sdk := range sdks {
		if tree.Inventory.SDKs[sdk].Leg != "required" {
			continue
		}
		name := legJobName(sdk)
		conclusion, present := jobs[name]
		switch {
		case !present:
			unmeasured("leg %s is UNMEASURED (no such job in this run attempt): %s is a required leg", sdk, name)
		case conclusion == "success":
			qualifying[sdk] = true
		case conclusion == "failure":
			fail("leg %s concluded failure: %s did not pass, so its tuples earn no credit", sdk, name)
		default:
			unmeasured("leg %s is UNMEASURED (%s): %s must conclude success for its tuples to count", sdk, conclusion, name)
		}
	}

	// Step 5.2: the expected set recomputed from this checkout, and this run's header. E is the same function the
	// leg ran; a problem it reports is a finding, never filtered out of the comparison.
	expected := make(map[string][]guard.Tuple)
	want := make(map[string]guard.Header)
	// expectedClean marks a tree-side precondition for trusting an artifact: the expected set had no problem and this
	// tree's header was computed. Fresh and reconcileArtifact below add the artifact-side half.
	expectedClean := make(map[string]bool)
	for _, sdk := range sdks {
		if _, ok := tree.Inventory.SDKs[sdk]; !ok {
			fail("results for SDK %s, which is not in the inventory", sdk)
			continue
		}
		set, problems := guard.ExpectedSet(tree, sdk)
		for _, problem := range problems {
			fail("%s", problem)
		}
		expected[sdk] = set
		header, err := legmeta.Header(root, tree, sdk, invocation, false)
		if err != nil {
			unmeasured("computing this tree's header for %s: %v", sdk, err)
			continue
		}
		want[sdk] = header
		if r, ok := results[sdk]; ok && r.Header.CasesDigest != header.CasesDigest {
			fail("results cases_digest %s for %s does not match this tree's %s", r.Header.CasesDigest, sdk, header.CasesDigest)
		}
		expectedClean[sdk] = len(problems) == 0
	}

	// Step 5.3: every artifact, reconciled tuple by tuple. guard.Fresh already applies the header checks and the
	// tuple-set rules (missing, extra, duplicate, one terminal status each); what the aggregate adds is the status
	// rule and the expected_unsupported rules, re-derived from the recorded outcome kinds, for EVERY parsed artifact
	// -- including a non-qualifying leg's, which CheckResults below never sees.
	var accepted []guard.Results
	// trusted is the only set the promotion verdict may read (step 5.1 and 5.3 gates): this tree's header, a
	// complete artifact (guard.Fresh: no partial, stale invocation/head/digest, missing or extra tuple), reconciled
	// statuses and expected gaps, and -- for a required leg -- a job that concluded success. Anything else is
	// passed as absent; writePromotion is never handed the raw results map, so a partial, stale, failed-leg or
	// otherwise rejected artifact cannot print PROMOTABLE.
	trusted := make(map[string]guard.Results)
	for _, sdk := range sdks {
		r, ok := results[sdk]
		if !ok {
			if qualifying[sdk] {
				unmeasured("required SDK %s concluded success but uploaded no artifact", sdk)
			}
			continue
		}
		clean := expectedClean[sdk]
		if header, headerOK := want[sdk]; headerOK {
			if problems := guard.Fresh(r, header, expected[sdk]); len(problems) != 0 {
				clean = false
				for _, problem := range problems {
					fail("%s", problem)
				}
			}
		} else {
			clean = false
		}
		if problems := reconcileArtifact(tree, sdk, r); len(problems) != 0 {
			clean = false
			for _, problem := range problems {
				fail("%s", problem)
			}
		}
		if qualifying[sdk] {
			accepted = append(accepted, r)
		}
		entry, inInventory := tree.Inventory.SDKs[sdk]
		if inInventory && clean && (entry.Leg != "required" || qualifying[sdk]) {
			trusted[sdk] = r
		}
	}

	// Step 5.4: ONLY THEN the guard, tree first, then the results. CheckTree is wrapped as findings rather than
	// short-circuiting, so a run reports everything it knows in one pass.
	for _, problem := range guard.CheckTree(tree) {
		fail("%s", problem)
	}
	for _, problem := range guard.CheckResults(tree, accepted) {
		fail("%s", problem)
	}

	// The checked line, printed unconditionally. `m` is counted from the inventory and the call table -- never from
	// the results -- so a loop that returned early prints n < m, which is itself a finding. Both counters are scoped
	// to required legs, because CheckResults checks covered rows only for a required leg (guard/check.go).
	pairs := coveredPairs(tree)
	acceptedSDKs := make(map[string]bool, len(accepted))
	for _, r := range accepted {
		acceptedSDKs[r.Header.SDK] = true
	}
	checked := 0
	for _, pair := range pairs {
		if acceptedSDKs[pair.sdk] {
			checked++
		}
	}
	fmt.Fprintf(stdout, "checked %d of %d covered (identity, SDK) pairs against O\n", checked, len(pairs))
	for _, pair := range pairs {
		if !acceptedSDKs[pair.sdk] {
			fail("checked %d of %d: covered pair %s (%s) has no result in O", checked, len(pairs), pair.id, pair.sdk)
		}
	}

	writePromotion(stdout, tree, trusted)
	writeSummary(summary, tree, sdks, results)

	findings = compactFindings(findings)
	exit := 0
	for _, f := range findings {
		if f.Class == classUnmeasured {
			return findings, 2
		}
		if f.Class == classFailure {
			exit = 1
		}
	}
	return findings, exit
}

// reconcileArtifact applies the rules that need only the artifact and the tree: every status is pass, known or
// unsupported; an `unsupported` is accepted only for an identity in the SDK's expected_unsupported and only at a step
// a credit names; an expected_unsupported entry whose tuple did not report unsupported is stale. Match-against-the-
// ledger is guard.CheckResults' (it is the only code that knows the departure vocabulary), so it is not repeated here.
func reconcileArtifact(tree guard.Tree, sdk string, r guard.Results) []string {
	entry, ok := tree.Inventory.SDKs[sdk]
	if !ok {
		return nil // reported by the caller
	}
	var problems []string
	for _, tr := range r.Tuples {
		switch tr.Status {
		case guard.StatusPass, guard.StatusKnown, guard.StatusUnsupported:
		default:
			problems = append(problems, fmt.Sprintf("tuple %s recorded status %s, want pass, known or unsupported: the leg's own check does not accept it, so neither does the aggregate", tr.Tuple, tr.Status))
		}
		for _, step := range tr.Steps {
			if step.Outcome != guard.Unsupported {
				continue
			}
			id := tree.OpIdentity(step.Op, entry.ABI)
			if _, declared := entry.ExpectedUnsupported[id]; !declared {
				problems = append(problems, fmt.Sprintf("unexpected unsupported: %s has no binding for %s (op %s, step %s, case %s)", sdk, id, step.Op, step.Path, tr.Tuple.Case))
			}
			if file, ok := tree.CaseFile(tr.Tuple.Call); ok && !guard.CreditedStep(file, tr.Tuple, step.Path) {
				problems = append(problems, fmt.Sprintf("unsupported at step %s of %s, which no credit names (op %s): a helper or marker gap fails the tuple instead of reading as unsupported", step.Path, tr.Tuple, step.Op))
			}
		}
	}
	slices.SortFunc(problems, func(a, b string) int { return strings.Compare(a, b) })
	problems = slices.Compact(problems)

	// Stale: an expected gap whose identity's call reported a status other than unsupported. Identities are matched
	// through the call table because the entry names an identity and the tuple names a call.
	for id := range entry.ExpectedUnsupported {
		row, ok := rowForIdentity(tree, entry.ABI, id)
		if !ok {
			continue
		}
		for _, tr := range r.Tuples {
			if tr.Tuple.Call == row.Call && tr.Status != guard.StatusUnsupported {
				problems = append(problems, fmt.Sprintf("stale: %s binds %s: tuple %s is %s; delete the expected_unsupported entry", sdk, id, tr.Tuple, tr.Status))
				break
			}
		}
	}
	return problems
}

// rowForIdentity returns the call-table row whose identity on abi is id.
func rowForIdentity(tree guard.Tree, abi guard.ABI, id string) (guard.CallRow, bool) {
	for _, row := range tree.Calls.Calls {
		if row.RowIdentity(abi) == id {
			return row, true
		}
	}
	return guard.CallRow{}, false
}

type coveredPair struct{ sdk, id string }

// coveredPairs is `m`: every (identity, SDK) pair the inventory marks `covered` on a required leg, counted in its own
// loop from the inventory and the call table, independently of the loop that checks them. A pair is counted only
// when the call table has a row for it on that SDK's ABI, because CheckResults looks rows up by ABI and a pair it
// cannot look up would make the line read n < m forever on a correct tree.
func coveredPairs(tree guard.Tree) []coveredPair {
	var out []coveredPair
	for sdk, entry := range tree.Inventory.SDKs {
		if entry.Leg != "required" {
			continue
		}
		for id, listing := range entry.Identities {
			if listing.Status != "covered" {
				continue
			}
			if _, ok := rowForIdentity(tree, entry.ABI, id); ok {
				out = append(out, coveredPair{sdk: sdk, id: id})
			}
		}
	}
	slices.SortFunc(out, func(a, b coveredPair) int {
		if a.sdk != b.sdk {
			return strings.Compare(a.sdk, b.sdk)
		}
		return strings.Compare(a.id, b.id)
	})
	return out
}

// writePromotion evaluates #4185's bar for every SDK in the inventory (design section 8, row S8), prints a line for each
// SDK whose leg is `required`, and names every SDK outside tier 1 that meets the bar. It is stdout and NOT a finding, on
// purpose: both required legs are blocked today by their own pending coverage, so a finding would make this command
// permanently red on a wholly correct tree. #4185 owns the decision to gate on it.
//
// The last line carries the denominator and the promotable names, because "promotable: none" and "evaluated nothing"
// print identically without it.
//
// trusted is the artifact set that passed aggregate's gates (leg qualified, guard.Fresh, reconcileArtifact), keyed by
// SDK; an SDK with no entry is handed to guard.PromotionBar as nil and reads Unmeasured, never clean. It is never the
// raw results map: a partial, stale or failed-leg artifact must not contribute to a promotion verdict.
func writePromotion(w io.Writer, tree guard.Tree, trusted map[string]guard.Results) {
	sdks := make([]string, 0, len(tree.Inventory.SDKs))
	for sdk := range tree.Inventory.SDKs {
		sdks = append(sdks, sdk)
	}
	sort.Strings(sdks)
	required, outsideTier1 := 0, 0
	var promotable []string
	for _, sdk := range sdks {
		var artifact *guard.Results
		if r, ok := trusted[sdk]; ok {
			artifact = &r
		}
		bar := guard.PromotionBar(tree, sdk, artifact)
		requiredLeg := tree.Inventory.SDKs[sdk].Leg == "required"
		if requiredLeg {
			required++
			fmt.Fprintf(w, "promotion: %s: %s", sdk, promotionVerdict(bar))
		}
		if bar.Tier2 {
			outsideTier1++
			if bar.Promotable {
				promotable = append(promotable, sdk)
			}
		}
	}
	named := "none"
	if len(promotable) != 0 {
		named = strings.Join(promotable, ", ")
	}
	fmt.Fprintf(w, "promotion: %d required leg(s) and %d SDK(s) not in tier 1 evaluated; promotable: %s\n",
		required, outsideTier1, named)
}

// promotionVerdict renders one SDK's Bar with this repository's three outcomes: PROMOTABLE, BLOCKED when a clause is
// unmet, and UNMEASURED when nothing is unmet but the predicate could not establish part of its evidence -- a bar that
// could not look must not print as one that looked and found nothing. The unmeasured reasons print beside a BLOCKED
// verdict too, since they name what the verdict does not cover.
func promotionVerdict(bar guard.Bar) string {
	var parts []string
	for _, unmet := range bar.Unmet {
		// The count goes after the clause rather than in front of it: the clause names are written in the plural the design's
		// own bar uses ("no pending: entries"), so a prefix count reads as "1 known failures" at a count of one.
		part := fmt.Sprintf("%s (%d", unmet.Clause, unmet.Count)
		if len(unmet.Examples) != 0 {
			part += ", e.g. " + strings.Join(unmet.Examples, ", ")
		}
		parts = append(parts, part+")")
	}
	var unmeasured []string
	for _, reason := range bar.Unmeasured {
		unmeasured = append(unmeasured, "UNMEASURED: "+reason)
	}
	switch {
	case len(parts) == 0 && len(unmeasured) == 0:
		return "PROMOTABLE\n"
	case len(parts) == 0:
		return strings.Join(unmeasured, "; ") + "\n"
	}
	return "BLOCKED — " + strings.Join(append(parts, unmeasured...), "; ") + "\n"
}

// writeSummary writes the matrix section 7.3 asks for: rows are identities, columns are the SDKs this run knows
// about, and every cell carries a count beside its verdict, because a verdict alone cannot say "did not run".
func writeSummary(w io.Writer, tree guard.Tree, sdks []string, results map[string]guard.Results) {
	if len(sdks) == 0 {
		return
	}
	fmt.Fprintln(w, "| identity | "+strings.Join(sdks, " | ")+" |")
	fmt.Fprintln(w, "|---|"+strings.Repeat("---|", len(sdks)))
	for _, id := range allIdentities(tree) {
		cells := make([]string, 0, len(sdks))
		for _, sdk := range sdks {
			cells = append(cells, matrixCell(tree, sdk, id, results))
		}
		fmt.Fprintln(w, "| "+id+" | "+strings.Join(cells, " | ")+" |")
	}
}

func allIdentities(tree guard.Tree) []string {
	seen := make(map[string]bool)
	for _, entry := range tree.Inventory.SDKs {
		for id := range entry.Identities {
			seen[id] = true
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func matrixCell(tree guard.Tree, sdk, id string, results map[string]guard.Results) string {
	entry, ok := tree.Inventory.SDKs[sdk]
	if !ok {
		return "n/a"
	}
	row, ok := rowForIdentity(tree, entry.ABI, id)
	if !ok {
		return "n/a"
	}
	r, ok := results[sdk]
	if !ok {
		return "UNMEASURED"
	}
	var pass, fail, known, unsupported, other int
	sdkLayer := false
	for _, tr := range r.Tuples {
		if tr.Tuple.Call != row.Call {
			continue
		}
		switch tr.Status {
		case guard.StatusPass:
			pass++
		case guard.StatusFail:
			fail++
		case guard.StatusKnown:
			known++
		case guard.StatusUnsupported:
			unsupported++
		default:
			other++
		}
		for _, credit := range tr.Credits {
			if credit.Layer == "sdk" {
				sdkLayer = true
			}
		}
	}
	total := pass + fail + known + unsupported + other
	if total == 0 {
		return "UNMEASURED"
	}
	cell := ""
	switch {
	case fail > 0:
		cell = fmt.Sprintf("FAIL %d/%d", pass, total)
	case other > 0:
		cell = "UNMEASURED"
	case unsupported > 0:
		cell = fmt.Sprintf("unsupported %d/%d", unsupported, total)
	case known > 0:
		cell = fmt.Sprintf("known %d/%d", known, total)
	default:
		cell = fmt.Sprintf("pass %d/%d", pass, total)
	}
	if row.DSlot != nil && row.DSlot.ID == "D3.answers" {
		cell += " D3 (not-refused only)"
	}
	if sdkLayer {
		cell += " sdk-layer"
	}
	return cell
}

// compactFindings drops byte-identical duplicates (CheckResults and the aggregate's own re-derivation can name the
// same unsupported step twice) and sorts by text so two runs report the same order.
func compactFindings(findings []finding) []finding {
	seen := make(map[string]bool, len(findings))
	out := findings[:0]
	for _, f := range findings {
		if seen[f.Text] {
			continue
		}
		seen[f.Text] = true
		out = append(out, f)
	}
	slices.SortStableFunc(out, func(a, b finding) int { return strings.Compare(a.Text, b.Text) })
	return out
}

// readJobs parses the slurped pages of
//
//	gh api --paginate --slurp repos/<o>/<r>/actions/runs/<run>/attempts/<attempt>/jobs
//
// into job display name -> conclusion. The file is written by the workflow under `|| true`, so an absent, unreadable
// or unparseable file is SOFT (an empty map): every required leg then reads "no such job in this run attempt", which
// is the honest UNMEASURED, rather than a crash.
func readJobs(path string) map[string]string {
	jobs := make(map[string]string)
	data, err := os.ReadFile(path)
	if err != nil {
		return jobs
	}
	type page struct {
		Jobs []struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		} `json:"jobs"`
	}
	var pages []page
	if err := json.Unmarshal(data, &pages); err != nil {
		// `--slurp` wraps the pages in one array; a plain `--paginate` emits a stream of documents. Accept both.
		dec := json.NewDecoder(bytes.NewReader(data))
		pages = nil
		for {
			var one page
			if err := dec.Decode(&one); err != nil {
				if err == io.EOF {
					break
				}
				return make(map[string]string)
			}
			pages = append(pages, one)
		}
	}
	for _, p := range pages {
		for _, job := range p.Jobs {
			if job.Name != "" {
				jobs[job.Name] = job.Conclusion
			}
		}
	}
	return jobs
}

// runGit runs git with its output captured; it exists so main.go's root resolution reads as one call.
func runGit(args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}
