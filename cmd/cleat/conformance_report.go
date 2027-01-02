package main

// `cleat conformance-report` (cleat#4946 slice 4, tier-capabilities.md §10 and §10.1).
//
// It links a run of tests/contractsuite to a capability set: for each id the form
// advertises it reports demonstrated (a passing tagged scenario), failed (a tagged
// scenario failed) or unmeasured (for one of the confReason* reasons: no scenario carries
// the tag, or none that does ran to a verdict in this run). It lives in this binary, beside capability-check, so the
// `Test Go (commands)` shards run its tests with no CI-script change.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/tests/contractsuite/capabilitytags"
)

const conformanceReportUsage = `Usage:
  cleat conformance-report --results <file|-> (--deployment-tier <file> | --served-form <file>)
                           [--require-demonstrated] [--tags <file>] [--registry <file>] [--package <import-path>]

Reports, for each capability id a form advertises, whether a run of the contract
suite (tests/contractsuite) demonstrated it.

It is given two things: a "go test -json" results file from ONE run of
tests/contractsuite, and one capability form file. It holds no served form of its
own and fetches none; to judge a running worker, save its GET /api/admin/capabilities
body and pass it with --served-form. Every form is checked with R1 (at the form's
registry_version), R3, and, for a served form, R4(i). It does not apply R4(ii), which
needs the worker's own file form, or R2, which is the tier guard's verdict. A served
form is judged on its "capabilities" list; "disabled" and "unavailable" ids are
printed as not judged.

States:
  demonstrated  a tagged scenario passed in every declared leaf of at least one dialect
                (a file-form "only:" qualifier is printed, not resolved). A declared
                leaf is the exact test name T/<dialect> or T/<dialect>/<case> from the
                tag row: a parent's pass is never evidence, and a pass counts only
                when no stream check failed.
  failed        a tagged scenario failed
  unmeasured    with one of these reasons: no scenario carries the tag; a carrier
                started and did not finish; every carrier skipped, was filtered out, or
                did not run; a carrier's results are outside the tag table's declared
                shape or were repeated; pass withheld (the results failed a stream check)

Exit status (first row that holds):
  2  usage error, or the results file cannot be read
  1  any test in the suite package failed (a tagged scenario or not). This wins
     over every check failure below, which are still printed, with one exception:
     a --registry or --tags table that does not load is printed alone beside
     FAILED:, because the tool stops there, before any other check runs
  2  UNMEASURED: the tool could not establish what it measures (the stream is cut
     short, has no start event, is malformed, repeated, a build or timeout failure,
     a form file that cannot be read or fails R1/R3/R4(i), a --registry or --tags
     table that does not load, ...)
  2  NOT DEMONSTRATED: --require-demonstrated and some judged id is unmeasured
  0  otherwise; unmeasured ids are printed as a table, not fatal. A complete run in
     which no tagged scenario passed or failed (no database set, or only untagged
     scenarios ran) also exits 0, with a NOTE: on stderr and every id unmeasured
Exit 2 has two meanings; they are told apart only by the stderr prefix
(UNMEASURED: is a failure of the check, NOT DEMONSTRATED: is a finding).

  --results <file|->       the go test -json output ("-" is stdin)
  --deployment-tier <file> a file-form advertisement
  --served-form <file>     a saved served-form JSON body
  --require-demonstrated   exit 2 when any judged id is unmeasured
  --tags <file>            override the embedded tag table (tests)
  --registry <file>        override the embedded capability registry (tests)
  --package <import-path>  the suite package to read (default ` + confSuitePackage + `)
`

type confState string

const (
	confStateDemonstrated confState = "demonstrated"
	confStateFailed       confState = "failed"
	confStateUnmeasured   confState = "unmeasured"
)

const (
	confReasonNoTag      = "no scenario carries the tag"
	confReasonUnfinished = "a carrier started and did not finish"
	confReasonNotRun     = "every carrier skipped, was filtered out, or did not run"
	confReasonInvalid    = "a carrier's results are outside the tag table's declared shape or were repeated"
	confReasonWithheld   = "pass withheld: the results failed a stream check"
)

type confIDReport struct {
	ID, Kind, Role, Only string
	State                confState
	Reason               string
	Carriers             []string
	Dialects             []string
	FailingTests         []string
}

type confNotJudged struct{ ID, State, By string }

// confJudged is one id to be classified.
type confJudged struct{ ID, Only string }

// confClassify applies the rule in tier-capabilities §10.1 to every judged id. First match wins:
// failed, demonstrated, unfinished, carriers that did not run, no carrier.
func confClassify(reg *contract.Registry, tab *capabilitytags.Table, outs map[string]*confTest, res *confResults, ids []confJudged) []confIDReport {
	carriers := map[string][]string{}
	for _, s := range tab.Scenarios {
		for _, id := range s.Capabilities {
			carriers[id] = append(carriers[id], s.Test)
		}
	}
	var out []confIDReport
	for _, j := range ids {
		r := confIDReport{ID: j.ID, Only: j.Only}
		if c, ok := reg.Capability(j.ID); ok {
			r.Kind, r.Role = c.Kind, c.Role
		}
		r.Carriers = append(r.Carriers, carriers[j.ID]...)
		sort.Strings(r.Carriers)
		var passed, unfinished, invalid bool
		dset := map[string]bool{}
		for _, t := range r.Carriers {
			o := outs[t]
			switch o.Outcome {
			case confFailed:
				for name, f := range res.Names {
					if f.Failed && (name == t || strings.HasPrefix(name, t+"/")) && !confHasFailedChild(res, name) {
						r.FailingTests = append(r.FailingTests, name)
					}
				}
			case confPassed:
				passed = true
				for _, d := range o.PassedDialects {
					dset[d] = true
				}
			case confUnfinished:
				unfinished = true
			case confInvalid:
				invalid = true
			}
		}
		sort.Strings(r.FailingTests)
		for d := range dset {
			r.Dialects = append(r.Dialects, d)
		}
		sort.Strings(r.Dialects)
		switch {
		case len(r.FailingTests) > 0:
			r.State = confStateFailed
		case passed:
			r.State = confStateDemonstrated
		default:
			r.State = confStateUnmeasured
			switch {
			case unfinished:
				r.Reason = confReasonUnfinished
			case invalid:
				r.Reason = confReasonInvalid
			case len(r.Carriers) > 0:
				r.Reason = confReasonNotRun
			default:
				r.Reason = confReasonNoTag
			}
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].ID < out[k].ID })
	return out
}

func confHasFailedChild(res *confResults, name string) bool {
	for other, f := range res.Names {
		if f.Failed && strings.HasPrefix(other, name+"/") {
			return true
		}
	}
	return false
}

func confOnlyString(o *contract.Only) string {
	if o == nil {
		return ""
	}
	var parts []string
	if o.Dialect != nil {
		parts = append(parts, "dialect=["+strings.Join(o.Dialect, ",")+"]")
	}
	if o.Sharded != nil {
		parts = append(parts, fmt.Sprintf("sharded=%v", *o.Sharded))
	}
	return strings.Join(parts, " ")
}

// confForm is a loaded and validated form.
type confForm struct {
	Kind, Path, Tier string
	RegistryVersion  int
	Judged           []confJudged
	NotJudged        []confNotJudged
	Rules            string
}

func confLoadForm(reg *contract.Registry, kind, path string) (*confForm, []string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	f := &confForm{Kind: kind, Path: path}
	var ad contract.Advertisement
	if kind == "served" {
		s, perr := contract.ParseServed(b)
		if perr != nil {
			return nil, []string{perr.Error()}, nil
		}
		ad = s
		f.Tier, f.RegistryVersion = s.DeploymentTier, s.RegistryVersion
		f.Rules = "R1, R3, R4(i) applied; R2, R4(ii) not applied"
		for _, id := range s.Capabilities {
			f.Judged = append(f.Judged, confJudged{ID: id})
		}
		for _, e := range s.Disabled {
			f.NotJudged = append(f.NotJudged, confNotJudged{e.ID, "disabled", e.By.Kind + " " + e.By.Name})
		}
		for _, e := range s.Unavailable {
			f.NotJudged = append(f.NotJudged, confNotJudged{e.ID, "unavailable", e.By.Kind + " " + e.By.Name})
		}
	} else {
		a, perr := contract.ParseAdvertisement(b)
		if perr != nil {
			return nil, []string{perr.Error()}, nil
		}
		ad = a
		f.Tier, f.RegistryVersion = a.DeploymentTier, a.RegistryVersion
		f.Rules = "R1, R3 applied; R2, R4 not applied"
		for _, c := range a.Capabilities {
			f.Judged = append(f.Judged, confJudged{ID: c.ID, Only: confOnlyString(c.Only)})
		}
	}
	findings, err := contract.Validate(reg, ad)
	if err != nil {
		return nil, []string{err.Error()}, nil
	}
	if len(findings) > 0 {
		var msgs []string
		for _, fd := range findings {
			msgs = append(msgs, fd.String())
		}
		return nil, msgs, nil
	}
	return f, nil, nil
}

// confCheckFailures lists every reason the tool could not establish what it measures.
// Each is printed as its own UNMEASURED: line.
func confCheckFailures(res *confResults, outs map[string]*confTest, tab *capabilitytags.Table) []string {
	var out []string
	if res.Final == "" {
		out = append(out, fmt.Sprintf("the results stream has no final result for %s; it was cut short or is not a complete `go test -json` stream", res.Package))
	}
	if res.MalformedLines > 0 {
		out = append(out, fmt.Sprintf("%d line(s) begin like a JSON event and do not decode (first: %s)", res.MalformedLines, res.FirstMalformed))
	}
	if res.Events == 0 {
		out = append(out, fmt.Sprintf("no event for the package %s (wrong file, wrong --package, or nothing ran)", res.Package))
	}
	if res.BuildFailed {
		out = append(out, "the suite package did not build")
	}
	if res.TimedOut {
		out = append(out, "the run was cut short by the test timeout")
	}
	if res.Final == "fail" && res.FailedLeaves == 0 {
		out = append(out, "the package failed and no test did (a build failure, a timeout, or a TestMain failure)")
	}
	if res.Starts == 0 && res.Events > 0 {
		out = append(out, fmt.Sprintf("the results have no start event for %s; the capture is missing its beginning, so an earlier failure may be lost and no pass is counted", res.Package))
	}
	if res.Starts > 1 || res.Terminals > 1 || res.AfterTerminal > 0 {
		out = append(out, fmt.Sprintf("the results hold more than one invocation of %s (%d start, %d final, %d event(s) after the first final); pass one `go test -json` run", res.Package, res.Starts, res.Terminals, res.AfterTerminal))
	}
	for _, s := range tab.Scenarios {
		o := outs[s.Test]
		if len(o.Unexpected) > 0 {
			out = append(out, fmt.Sprintf("%s has subtests outside the tag table's declared shape: %s. The table is out of date with the suite, or the results are from a different suite; its passes are not counted", s.Test, strings.Join(o.Unexpected, ", ")))
		}
		if len(o.Repeated) > 0 {
			out = append(out, fmt.Sprintf("%s was executed more than once in one invocation (%s), as `-count=N` does; its passes are not counted. Pass a run with -count=1", s.Test, strings.Join(o.Repeated, ", ")))
		}
	}
	return out
}

type confArgs struct {
	results, tier, served, tagsPath, registryPath, pkg string
	requireDemonstrated                                bool
}

func runConformanceReport(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("conformance-report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var a confArgs
	fs.StringVar(&a.results, "results", "", "")
	fs.StringVar(&a.tier, "deployment-tier", "", "")
	fs.StringVar(&a.served, "served-form", "", "")
	fs.StringVar(&a.tagsPath, "tags", "", "")
	fs.StringVar(&a.registryPath, "registry", "", "")
	fs.StringVar(&a.pkg, "package", confSuitePackage, "")
	fs.BoolVar(&a.requireDemonstrated, "require-demonstrated", false, "")
	fs.Usage = func() { fmt.Fprint(stderr, conformanceReportUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, conformanceReportUsage)
			return 0
		}
		return 2
	}
	usage := func(msg string) int {
		fmt.Fprintf(stderr, "Error: %s\n%s", msg, conformanceReportUsage)
		return 2
	}
	switch {
	case fs.NArg() > 0:
		return usage("unexpected argument " + fs.Arg(0))
	case a.results == "":
		return usage("--results is required")
	case (a.tier == "") == (a.served == ""):
		return usage("exactly one of --deployment-tier and --served-form is required")
	}
	var in io.Reader = stdin
	if a.results != "-" {
		f, err := os.Open(a.results)
		if err != nil {
			fmt.Fprintf(stderr, "UNMEASURED: cannot read results: %v\n", err)
			return 2
		}
		defer f.Close()
		in = f
	}
	res, err := confParseResults(in, a.pkg)
	if err != nil {
		fmt.Fprintf(stderr, "UNMEASURED: cannot read results: %v\n", err)
		return 2
	}
	return confReport(a, res, stdout, stderr)
}

func confReport(a confArgs, res *confResults, stdout, stderr io.Writer) int {
	var failures []string
	var reg *contract.Registry
	var tab *capabilitytags.Table
	var err error
	// overrideFailed reports a --registry or --tags table that did not load. The per-id
	// report and every other check need that table, so none runs: the tool stops here.
	// A failing test the results parser already observed still outranks it (exit 1,
	// as it does over every other check failure below); with none, it is exit 2.
	overrideFailed := func(msg string) int {
		if res.FailedLeaves > 0 {
			fmt.Fprintf(stderr, "FAILED: %d failing leaf test(s); the per-id report was not computed\n", res.FailedLeaves)
			fmt.Fprintf(stderr, "UNMEASURED: %s\n", msg)
			return 1
		}
		fmt.Fprintf(stderr, "UNMEASURED: %s\n", msg)
		return 2
	}
	if a.registryPath != "" {
		var b []byte
		if b, err = os.ReadFile(a.registryPath); err == nil {
			reg, err = contract.ParseRegistry(b)
		}
	} else {
		reg, err = contract.Load()
	}
	if err != nil {
		return overrideFailed(fmt.Sprintf("the registry did not load: %v", err))
	}
	tagBytes, tagSrc := capabilitytags.Bytes(), "embedded tests/contractsuite/capabilitytags/tags.yaml"
	if a.tagsPath != "" {
		if tagBytes, err = os.ReadFile(a.tagsPath); err != nil {
			return overrideFailed(fmt.Sprintf("the tag table did not load: %v", err))
		}
		tagSrc = a.tagsPath
	}
	if tab, err = capabilitytags.Parse(tagBytes, reg); err != nil {
		return overrideFailed(fmt.Sprintf("the tag table did not load: %v", err))
	}

	outs := confOutcomes(res, tab, contract.Dialects)
	failures = append(failures, confCheckFailures(res, outs, tab)...)
	streamBad := len(failures) > 0

	kind, path := "file", a.tier
	if a.served != "" {
		kind, path = "served", a.served
	}
	form, formProblems, ferr := confLoadForm(reg, kind, path)
	if ferr != nil {
		// A check failure like a refused form, so an observed test failure still exits 1.
		failures = append(failures, fmt.Sprintf("cannot read the form: %v", ferr))
		formProblems = []string{"unreadable"}
		form = nil
	}
	if form == nil {
		form = &confForm{Kind: kind, Path: path}
		if ferr == nil {
			for _, p := range formProblems {
				failures = append(failures, "the form is refused: "+p)
			}
		}
	}

	var reports []confIDReport
	if len(formProblems) == 0 {
		reports = confClassify(reg, tab, outs, res, form.Judged)
		if streamBad {
			// Stream integrity is unknown: observed failures stand, passes are withheld.
			for i := range reports {
				if reports[i].State == confStateDemonstrated {
					reports[i].State = confStateUnmeasured
					reports[i].Reason = confReasonWithheld
				}
			}
		}
	}

	// Header: preconditions beside the verdict.
	final := res.Final
	if final == "" {
		final = "MISSING"
	}
	fmt.Fprintf(stdout, "results:  %s  package %s  events %d  starts %d  finals %d  after-final %d  final %s  non-JSON lines %d  malformed lines %d  failing leaves %d\n",
		a.results, res.Package, res.Events, res.Starts, res.Terminals, res.AfterTerminal, final, res.NonJSONLines, res.MalformedLines, res.FailedLeaves)
	fmt.Fprintf(stdout, "form:     %s %s  deployment_tier %s  registry_version %d  (%s)\n", form.Kind, form.Path, form.Tier, form.RegistryVersion, form.Rules)
	var cnt [6]int
	tagged := 0
	for _, s := range tab.Scenarios {
		if len(s.Capabilities) > 0 {
			tagged++
			cnt[outs[s.Test].Outcome]++
		}
	}
	fmt.Fprintf(stdout, "tags:     %s  tagged scenarios %d: passed %d, failed %d, unfinished %d, skipped or filtered %d, not run %d, invalid %d\n",
		tagSrc, tagged, cnt[confPassed], cnt[confFailed], cnt[confUnfinished], cnt[confSkipped], cnt[confNotRun], cnt[confInvalid])
	var nd, nf, nu int
	byState := map[confState][]confIDReport{}
	for _, r := range reports {
		byState[r.State] = append(byState[r.State], r)
	}
	nd, nf, nu = len(byState[confStateDemonstrated]), len(byState[confStateFailed]), len(byState[confStateUnmeasured])
	if len(formProblems) == 0 {
		fmt.Fprintf(stdout, "verdict:  %d demonstrated, %d failed, %d unmeasured of %d judged; %d not judged\n", nd, nf, nu, len(reports), len(form.NotJudged))
	} else {
		fmt.Fprintf(stdout, "verdict:  per-id report not computed: the form was refused\n")
	}

	section := func(title string, rows func(w *tabwriter.Writer) int) {
		fmt.Fprintf(stdout, "\n%s\n", title)
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		n := rows(w)
		w.Flush()
		if n == 0 {
			fmt.Fprintln(stdout, "  (none)")
		}
	}
	section("failed", func(w *tabwriter.Writer) int {
		for _, r := range byState[confStateFailed] {
			fmt.Fprintf(w, "  %s\t%s\t%s\n", r.ID, r.Role, strings.Join(r.FailingTests, ", "))
		}
		return nf
	})
	section("demonstrated", func(w *tabwriter.Writer) int {
		for _, r := range byState[confStateDemonstrated] {
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", r.ID, r.Role, strings.Join(r.Dialects, ","), r.Only)
		}
		return nd
	})
	section("unmeasured", func(w *tabwriter.Writer) int {
		if nu > 0 {
			fmt.Fprintf(w, "  ID\tROLE\tREASON\n")
		}
		for _, r := range byState[confStateUnmeasured] {
			fmt.Fprintf(w, "  %s\t%s\t%s\n", r.ID, r.Role, r.Reason)
		}
		return nu
	})
	if form.Kind == "served" {
		section("not judged", func(w *tabwriter.Writer) int {
			for _, n := range form.NotJudged {
				fmt.Fprintf(w, "  %s\t%s\tby %s\n", n.ID, n.State, n.By)
			}
			return len(form.NotJudged)
		})
	}
	// Failing leaves that carry no judged id.
	inReport := map[string]bool{}
	for _, r := range reports {
		for _, t := range r.FailingTests {
			inReport[t] = true
		}
	}
	var other []string
	for name, f := range res.Names {
		if f.Failed && !confHasFailedChild(res, name) && !inReport[name] {
			other = append(other, name)
		}
	}
	sort.Strings(other)
	section("other failures", func(w *tabwriter.Writer) int {
		for _, n := range other {
			fmt.Fprintf(w, "  %s\n", n)
		}
		return len(other)
	})
	known := map[string]bool{}
	for _, s := range tab.Scenarios {
		known[s.Test] = true
	}
	for _, s := range tab.NotScenarios {
		known[s.Test] = true
	}
	var untabled []string
	for name := range res.Names {
		if top := confTopLevel(name); name == top && !known[top] {
			untabled = append(untabled, name)
		}
	}
	sort.Strings(untabled)
	section("untabled tests", func(w *tabwriter.Writer) int {
		for _, n := range untabled {
			fmt.Fprintf(w, "  %s\n", n)
		}
		return len(untabled)
	})

	if tagged > 0 && cnt[confPassed]+cnt[confFailed] == 0 {
		fmt.Fprintf(stderr, "NOTE: no tagged scenario passed or failed (%d skipped or filtered, %d unfinished, %d did not run, %d invalid); every judged id is unmeasured. A run with no database set looks like this.\n",
			cnt[confSkipped], cnt[confUnfinished], cnt[confNotRun], cnt[confInvalid])
	}

	if res.FailedLeaves > 0 {
		fmt.Fprintf(stderr, "FAILED: %d failing leaf test(s); %d advertised id(s) failed\n", res.FailedLeaves, nf)
		for _, f := range failures {
			fmt.Fprintf(stderr, "UNMEASURED: %s\n", f)
		}
		return 1
	}
	if len(failures) > 0 {
		for _, f := range failures {
			fmt.Fprintf(stderr, "UNMEASURED: %s\n", f)
		}
		fmt.Fprintln(stderr, "  This is a failure of the check, not a finding about the suite or the tier.")
		return 2
	}
	if a.requireDemonstrated && nu > 0 {
		fmt.Fprintf(stderr, "NOT DEMONSTRATED: %d advertised id(s) are unmeasured (--require-demonstrated)\n", nu)
		return 2
	}
	return 0
}
