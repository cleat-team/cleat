package guard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// ResultsSchema is the version of the result file's shape. A file with another version is not read.
const ResultsSchema = 1

// Status is a tuple's one terminal status (section 7.4, step 2).
type Status string

const (
	StatusPass        Status = "pass"
	StatusFail        Status = "fail"
	StatusKnown       Status = "known"
	StatusUnsupported Status = "unsupported"
	StatusUnmeasured  Status = "unmeasured"
	StatusSkipped     Status = "skipped"
)

var terminal = []Status{StatusPass, StatusFail, StatusKnown, StatusUnsupported, StatusUnmeasured, StatusSkipped}

// Header says which run a result file is from. It holds nothing read from a wall clock, so the same run writes the same bytes.
type Header struct {
	Invocation  string   `json:"invocation"`
	HeadSHA     string   `json:"head_sha"`
	SDK         string   `json:"sdk"`
	ABI         ABI      `json:"abi"`
	Layers      []string `json:"layers"`
	Schema      int      `json:"schema"`
	CasesDigest string   `json:"cases_digest"`
	Partial     bool     `json:"partial"`
}

// Pair is the resumable wait's forwarded deadline and attempt.
type Pair struct {
	Deadline int64 `json:"deadline"`
	Attempt  int64 `json:"attempt"`
}

// Dispatch is one entry of the engine's raw trace as the result file records it: a host-function dispatch, a host drain, or the execution's end.
type Dispatch struct {
	Seq      uint64   `json:"seq"`
	Kind     string   `json:"kind"`
	Identity string   `json:"identity,omitempty"`
	Bracket  string   `json:"bracket,omitempty"`
	Refused  *bool    `json:"refused,omitempty"`
	Stop     bool     `json:"stop,omitempty"`
	Suspends bool     `json:"suspends,omitempty"`
	ABICode  *uint32  `json:"abi_code,omitempty"`
	HandleIn []string `json:"handle_in,omitempty"`
	PairIn   *Pair    `json:"pair_in,omitempty"`
	PairOut  *Pair    `json:"pair_out,omitempty"`
	Answer   *string  `json:"answer,omitempty"`
	Status   string   `json:"status,omitempty"`
	Reason   string   `json:"reason,omitempty"`
}

// StepResult is what one script step reported: its op and outcome kind, and the failure fields it carried.
type StepResult struct {
	Path      string      `json:"path"`
	Op        string      `json:"op"`
	Outcome   OutcomeKind `json:"outcome"`
	Code      *int        `json:"code,omitempty"`
	Retryable *bool       `json:"retryable,omitempty"`
	Text      *string     `json:"text,omitempty"`
}

// CreditResult records which rule earned a credit: Layer is "host", or "sdk" with the sibling tuple's name and the step the sibling dispatched at.
type CreditResult struct {
	Outcome     string `json:"outcome"`
	Step        string `json:"step"`
	Layer       string `json:"layer"`
	Sibling     string `json:"sibling,omitempty"`
	SiblingStep string `json:"sibling_step,omitempty"`
}

// TupleResult is a tuple's terminal result with the evidence the aggregate re-derives from.
type TupleResult struct {
	Tuple   Tuple          `json:"tuple"`
	Status  Status         `json:"status"`
	Reason  string         `json:"reason,omitempty"`
	Steps   []StepResult   `json:"steps,omitempty"`
	Raw     []Dispatch     `json:"raw,omitempty"`
	Tokens  []string       `json:"tokens,omitempty"`
	Credits []CreditResult `json:"credits,omitempty"`
	Failed  []Departure    `json:"failed,omitempty"`
}

// Results is one leg's result file.
type Results struct {
	Header Header        `json:"header"`
	Tuples []TupleResult `json:"tuples"`
}

// Canonical returns the file's bytes: tuples in canonical order, struct fields in declaration order, map keys sorted, no clock. Two runs that
// observed the same thing write the same bytes, which is what lets a replay be compared to a replay byte for byte.
func (r Results) Canonical() ([]byte, error) {
	out := Results{Header: r.Header, Tuples: slices.Clone(r.Tuples)}
	slices.SortStableFunc(out.Tuples, func(a, b TupleResult) int { return a.Tuple.Compare(b.Tuple) })
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ParseResults reads a result file, rejecting an unknown field or a trailing document.
func ParseResults(data []byte) (Results, error) {
	var r Results
	if err := decode(data, &r); err != nil {
		return Results{}, fmt.Errorf("results: %w", err)
	}
	return r, nil
}

// Fresh says whether a result file is for this run and this tree, and whether it holds exactly one terminal result per expected tuple (section 7.4,
// steps 3 and 4). Every finding is returned, by name. It reads no clock: freshness is the invocation id, the head sha and the digest of the files
// the tuples came from.
func Fresh(r Results, want Header, expected []Tuple) []string {
	var v violations
	h := r.Header
	switch {
	case h.Schema != ResultsSchema:
		v.add("results schema %d, want %d", h.Schema, ResultsSchema)
	case h.Invocation != want.Invocation:
		v.add("stale results: invocation %q, this run is %q", h.Invocation, want.Invocation)
	case h.HeadSHA != want.HeadSHA:
		v.add("stale results: head_sha %q, this tree is %q", h.HeadSHA, want.HeadSHA)
	}
	if h.SDK != want.SDK {
		v.add("results are for sdk %q, want %q", h.SDK, want.SDK)
	}
	if h.CasesDigest != want.CasesDigest {
		v.add("results cases_digest %s does not match this tree's %s: the case files, call table, inventory or known-failures changed", h.CasesDigest, want.CasesDigest)
	}
	if h.Partial {
		v.add("partial results: the run was filtered with -run, so tuples are missing by construction")
	}
	wanted := make(map[Tuple]bool, len(expected))
	for _, t := range expected {
		wanted[t] = true
	}
	seen := make(map[Tuple]int)
	for _, tr := range r.Tuples {
		seen[tr.Tuple]++
		if !slices.Contains(terminal, tr.Status) {
			v.add("tuple %s has status %q, not a terminal status", tr.Tuple, tr.Status)
		}
		if !wanted[tr.Tuple] {
			v.add("tuple %s is in the artifact and not in the expected set", tr.Tuple)
		}
	}
	for _, t := range expected {
		if seen[t] == 0 {
			v.add("tuple %s missing from the artifact", t)
		}
	}
	for t, n := range seen {
		if n > 1 {
			v.add("tuple %s recorded %d times", t, n)
		}
	}
	slices.Sort(v)
	return v
}

// CasesDigest is the SHA-256 over the named files in sorted path order, each as its path, its length and its bytes, so renaming a file or moving
// bytes between two files changes it.
func CasesDigest(files map[string][]byte) string {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	sum := sha256.New()
	for _, path := range paths {
		fmt.Fprintf(sum, "%s\x00%d\x00", path, len(files[path]))
		sum.Write(files[path])
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// canonicalJSON re-encodes a JSON value with sorted object keys, so two observations of one value compare equal as bytes.
func canonicalJSON(raw json.RawMessage) (string, error) {
	var value any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&value); err != nil {
		return "", err
	}
	out, err := json.Marshal(value)
	return strings.TrimSpace(string(out)), err
}
