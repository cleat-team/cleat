// Package capabilitytags holds the capability tags of tests/contractsuite
// (cleat#4946 slice 4, tier-capabilities.md §10) and the strict parser for them.
//
// It is a non-test package under tests/ and the shipped `cleat` binary imports it,
// because the table must sit beside the suite it describes and `//go:embed` cannot
// reach up a directory, and a tool cannot import `_test.go` symbols. It has no
// _test.go file on purpose: CI does not run ./tests/contractsuite/... subpackages,
// so a test here would read as covered and run nowhere. Its tests live in the suite
// package (tests/contractsuite/capability_tags_test.go) and in cmd/cleat.
package capabilitytags

import (
	"bytes"
	_ "embed"
	"fmt"
	"regexp"
	"strings"

	"github.com/cleat-team/cleat/contract"
	"gopkg.in/yaml.v3"
)

//go:embed tags.yaml
var embedded []byte

// Bytes returns a copy of the embedded table.
func Bytes() []byte { return append([]byte(nil), embedded...) }

const schemaVersion = 1

// Table is the tag table.
type Table struct {
	SchemaVersion int           `yaml:"schema_version"`
	Scenarios     []Scenario    `yaml:"scenarios"`
	NotScenarios  []NotScenario `yaml:"not_scenarios"`
}

// Scenario is one top-level suite test that drives a worker.
type Scenario struct {
	Test           string   `yaml:"test"`
	Guests         []string `yaml:"guests"`
	Cases          []string `yaml:"cases"` // empty: leaves are T/<d>; else T/<d>/<c> for every c
	Capabilities   []string `yaml:"capabilities"`
	UntaggedReason string   `yaml:"untagged_reason"`
}

// NotScenario is a top-level test that drives no worker.
type NotScenario struct {
	Test   string `yaml:"test"`
	Reason string `yaml:"reason"`
}

// Leaves returns the declared assertion-bearing leaf names of s for dialect d:
// Test/d when Cases is empty, else Test/d/c for each case c.
func (s Scenario) Leaves(d string) []string {
	if len(s.Cases) == 0 {
		return []string{s.Test + "/" + d}
	}
	out := make([]string, 0, len(s.Cases))
	for _, c := range s.Cases {
		out = append(out, s.Test+"/"+d+"/"+c)
	}
	return out
}

var testName = regexp.MustCompile(`^Test[A-Za-z0-9_]*$`)

// Parse decodes strictly and refuses: a schema_version other than 1; a test name
// that is not ^Test[A-Za-z0-9_]*$; a test named twice (across both lists); a
// scenario with no guests; empty capabilities without untagged_reason, or an
// untagged_reason beside capabilities; a duplicate id in a row; a not_scenario with
// no reason; a case name that is empty, duplicated or contains "/"; an id not live
// in reg at reg.RegistryVersion. Every error names the row's test (and the id).
func Parse(b []byte, reg *contract.Registry) (*Table, error) {
	var t Table
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return nil, fmt.Errorf("capabilitytags: %w", err)
	}
	if t.SchemaVersion != schemaVersion {
		return nil, fmt.Errorf("capabilitytags: schema_version %d is not supported (this reader reads %d)", t.SchemaVersion, schemaVersion)
	}
	seen := map[string]bool{}
	name := func(n string) error {
		if !testName.MatchString(n) {
			return fmt.Errorf("capabilitytags: %q is not a top-level test name", n)
		}
		if seen[n] {
			return fmt.Errorf("capabilitytags: %s is named twice", n)
		}
		seen[n] = true
		return nil
	}
	for _, s := range t.Scenarios {
		if err := name(s.Test); err != nil {
			return nil, err
		}
		if len(s.Guests) == 0 {
			return nil, fmt.Errorf("capabilitytags: %s lists no guests", s.Test)
		}
		switch {
		case len(s.Capabilities) == 0 && strings.TrimSpace(s.UntaggedReason) == "":
			return nil, fmt.Errorf("capabilitytags: %s has no capabilities and no untagged_reason", s.Test)
		case len(s.Capabilities) > 0 && s.UntaggedReason != "":
			return nil, fmt.Errorf("capabilitytags: %s has capabilities and an untagged_reason", s.Test)
		}
		ids := map[string]bool{}
		for _, id := range s.Capabilities {
			if ids[id] {
				return nil, fmt.Errorf("capabilitytags: %s lists %s twice", s.Test, id)
			}
			ids[id] = true
			c, ok := reg.Capability(id)
			if !ok || c.SinceRegistry > reg.RegistryVersion || (c.RemovedRegistry != nil && *c.RemovedRegistry <= reg.RegistryVersion) {
				return nil, fmt.Errorf("capabilitytags: %s tags %s, which is not live in the registry at registry_version %d", s.Test, id, reg.RegistryVersion)
			}
		}
		cases := map[string]bool{}
		for _, c := range s.Cases {
			if c == "" || strings.Contains(c, "/") || cases[c] {
				return nil, fmt.Errorf("capabilitytags: %s has the case name %q, which is empty, repeated or contains \"/\"", s.Test, c)
			}
			cases[c] = true
		}
	}
	for _, n := range t.NotScenarios {
		if err := name(n.Test); err != nil {
			return nil, err
		}
		if strings.TrimSpace(n.Reason) == "" {
			return nil, fmt.Errorf("capabilitytags: not_scenario %s has no reason", n.Test)
		}
	}
	return &t, nil
}
