package main

// Reading a `go test -json` stream of tests/contractsuite (cleat#4946 slice 4,
// tier-capabilities.md §10.1).
//
// The stream is parsed into per-name facts first; outcomes are computed afterwards
// against the tag table's DECLARED shape, because the stream alone cannot show an
// absent child: `-run 'T/nosuch'` leaves a passing parent with no children.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"

	"github.com/cleat-team/cleat/tests/contractsuite/capabilitytags"
)

const confSuitePackage = "github.com/cleat-team/cleat/tests/contractsuite"

type confOutcome int

const (
	confNotRun     confOutcome = iota // no event under this top-level test
	confSkipped                       // events, no fail, no dialect with every declared leaf passed (skipped, or filtered out)
	confUnfinished                    // a name under T started and never finished
	confPassed                        // at least one dialect whose declared leaves ALL passed, and no fail under T
	confFailed                        // any fail event under T
	confInvalid                       // names outside the declared shape, or a repeated execution: passes are not trusted
)

type confName struct {
	Runs                    int
	Passed, Failed, Skipped bool
}

type confTest struct {
	Name           string
	Outcome        confOutcome
	PassedDialects []string
	Unexpected     []string // names under T outside the declared shape
	Repeated       []string // names under T executed more than once
}

type confResults struct {
	Package        string
	Events         int
	NonJSONLines   int
	MalformedLines int
	FirstMalformed string
	Starts         int
	Terminals      int
	AfterTerminal  int
	Final          string
	FailedLeaves   int
	BuildFailed    bool
	TimedOut       bool
	Names          map[string]*confName
}

type confEvent struct {
	Action      string
	Package     string
	Test        string
	Output      string
	ImportPath  string
	FailedBuild string
}

// confParseResults reads with bufio.Reader.ReadBytes, not bufio.Scanner: -v output
// lines can exceed 64 KiB. A final line with no newline is parsed like any other, so
// a half-written JSON object counts as malformed. It returns an error only for a read
// error.
func confParseResults(r io.Reader, pkg string) (*confResults, error) {
	res := &confResults{Package: pkg, Names: map[string]*confName{}}
	br := bufio.NewReaderSize(r, 1<<16)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			confApplyLine(res, line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}
	res.FailedLeaves = confFailedLeaves(res.Names)
	return res, nil
}

func confApplyLine(res *confResults, line []byte) {
	trim := bytes.TrimSpace(line)
	if len(trim) == 0 {
		return
	}
	if trim[0] != '{' {
		res.NonJSONLines++
		return
	}
	var ev confEvent
	if err := json.Unmarshal(trim, &ev); err != nil || ev.Action == "" {
		res.MalformedLines++
		if res.FirstMalformed == "" {
			s := string(trim)
			if len(s) > 120 {
				s = s[:120]
			}
			res.FirstMalformed = s
		}
		return
	}
	if ev.Action == "build-fail" && ev.Package == "" {
		if ev.ImportPath == res.Package || strings.HasPrefix(ev.ImportPath, res.Package+" [") {
			res.BuildFailed = true
		}
		return
	}
	if ev.Package != res.Package {
		return
	}
	res.Events++
	if res.Terminals > 0 {
		res.AfterTerminal++
	}
	if ev.Test == "" {
		switch ev.Action {
		case "start":
			res.Starts++
		case "pass", "fail", "skip":
			res.Terminals++
			if res.Final == "" {
				res.Final = ev.Action
			}
			if ev.FailedBuild != "" {
				res.BuildFailed = true
			}
		case "output":
			confNoteOutput(res, ev.Output)
		}
		return
	}
	n := res.Names[ev.Test]
	if n == nil {
		n = &confName{}
		res.Names[ev.Test] = n
	}
	switch ev.Action {
	case "run":
		n.Runs++
	case "pass":
		n.Passed = true
	case "fail":
		n.Failed = true
	case "skip":
		n.Skipped = true
	case "output":
		confNoteOutput(res, ev.Output)
	}
}

func confNoteOutput(res *confResults, out string) {
	if strings.HasPrefix(out, "panic: test timed out after") {
		res.TimedOut = true
	}
	if strings.Contains(out, "[build failed]") || strings.Contains(out, "[setup failed]") {
		res.BuildFailed = true
	}
}

// confFailedLeaves counts names with a fail event and no failing descendant, so a
// failing T/postgres and its failing parent T count once.
func confFailedLeaves(names map[string]*confName) int {
	n := 0
	for name, f := range names {
		if !f.Failed {
			continue
		}
		leaf := true
		for other, o := range names {
			if o.Failed && strings.HasPrefix(other, name+"/") {
				leaf = false
				break
			}
		}
		if leaf {
			n++
		}
	}
	return n
}

// confTopLevel returns the top-level test name of a full name.
func confTopLevel(name string) string {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[:i]
	}
	return name
}

// confOutcomes applies the declared shape to the parsed names, one entry per
// scenarios row.
func confOutcomes(res *confResults, tab *capabilitytags.Table, dialects []string) map[string]*confTest {
	out := map[string]*confTest{}
	for _, s := range tab.Scenarios {
		ct := &confTest{Name: s.Test}
		out[s.Test] = ct
		declared := map[string]bool{s.Test: true}
		for _, d := range dialects {
			declared[s.Test+"/"+d] = true
			for _, l := range s.Leaves(d) {
				declared[l] = true
			}
		}
		var under []string
		for name := range res.Names {
			if name == s.Test || strings.HasPrefix(name, s.Test+"/") {
				under = append(under, name)
			}
		}
		sort.Strings(under)
		failed, unfinished := false, false
		for _, name := range under {
			f := res.Names[name]
			if !declared[name] {
				ct.Unexpected = append(ct.Unexpected, name)
			}
			if f.Runs > 1 {
				ct.Repeated = append(ct.Repeated, name)
			}
			failed = failed || f.Failed
			if f.Runs > 0 && !f.Passed && !f.Failed && !f.Skipped {
				unfinished = true
			}
		}
		switch {
		case failed:
			ct.Outcome = confFailed
		case len(ct.Unexpected) > 0 || len(ct.Repeated) > 0:
			ct.Outcome = confInvalid
		default:
			for _, d := range dialects {
				all := true
				for _, l := range s.Leaves(d) {
					if f := res.Names[l]; f == nil || !f.Passed {
						all = false
						break
					}
				}
				if all {
					ct.PassedDialects = append(ct.PassedDialects, d)
				}
			}
			switch {
			case len(ct.PassedDialects) > 0:
				ct.Outcome = confPassed
			case unfinished:
				ct.Outcome = confUnfinished
			case len(under) > 0:
				ct.Outcome = confSkipped
			default:
				ct.Outcome = confNotRun
			}
		}
	}
	return out
}
