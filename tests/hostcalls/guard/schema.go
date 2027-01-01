// Package guard checks the cross-SDK host-call inventory and case files.
package guard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

type CaseFile struct {
	Call     string                  `json:"call"`
	Class    string                  `json:"class"`
	Requires []string                `json:"requires"`
	NA       map[string]string       `json:"na"`
	Codes    map[string]CodeDecision `json:"codes"`
	Params   []string                `json:"params"`
	Cases    []Case                  `json:"cases"`
}

type CodeDecision struct {
	NA         string `json:"na"`
	ProducedAt string `json:"produced_at"`
}

type Case struct {
	ID       string                     `json:"id"`
	Why      string                     `json:"why"`
	Scaffold string                     `json:"scaffold"`
	Host     Host                       `json:"host"`
	Steps    []Step                     `json:"steps"`
	Credits  []Credit                   `json:"credits"`
	OnlyABI  *OnlyABI                   `json:"only_abi"`
	Limit    *Limit                     `json:"limit"`
	Want     Want                       `json:"want"`
	Replay   *Replay                    `json:"replay"`
	Wake     map[string]json.RawMessage `json:"wake"`
}

type OnlyABI struct {
	ABIs []ABI  `json:"abis"`
	Why  string `json:"why"`
	// Split names the sibling case that is the other half of one probe the two ABIs answer differently (design section 3.3). It is one of two ways
	// an only_abi may sit on a case whose every op targets every ABI of the call, which the call table cannot bear out by itself; the other is a case
	// that credits only componentOnlyOutcomes and declares exactly [component] (applicability.go).
	Split string `json:"split"`
}

// Limit is the size a case sets for its run (design section 3.7): Of names which engine limit, Bytes its value. A `{"$fill": "at"}` or
// `{"$fill": "over"}` object in the case's steps, host.service, host.plugin, host.fetch, host.schedules, wake, want.history or want.answer expands to a string of exactly Bytes or
// Bytes+1 bytes; the `-json` forms write the same size as a JSON string document for an argument the engine parses.
type Limit struct {
	Of    string `json:"of"`
	Bytes uint32 `json:"bytes"`
}

type Host struct {
	Script     json.RawMessage            `json:"script"`
	Stores     []string                   `json:"stores"`
	SeedValues map[string]json.RawMessage `json:"seed"`
	Service    json.RawMessage            `json:"service"`
	Plugin     json.RawMessage            `json:"plugin"`
	Fetch      json.RawMessage            `json:"fetch"`
	// Schedules preloads the schedule store the case selects (host.stores ["workflow-store"], implied by this block), so a cron_list answers a list the
	// case sized without a guest step having to create it.
	Schedules json.RawMessage `json:"schedules"`
	Signals   json.RawMessage `json:"signals"`
}

type Step struct {
	Op   string                     `json:"op"`
	Args map[string]json.RawMessage `json:"args"`
	Body []Step                     `json:"body"`
}

type Credit struct {
	Outcome string   `json:"outcome"`
	Step    string   `json:"step"`
	Layers  []string `json:"layers"`
}

type Effects map[string][]string

type Replay struct {
	Expect  string  `json:"expect"`
	Effects Effects `json:"effects"`
	// EffectsUnordered names effect keys of Effects whose list compares as a multiset (cleat#5187; guard/unordered.go has the rules).
	EffectsUnordered []string `json:"effects_unordered"`
	Steps            []Step   `json:"steps"`
}

type Want struct {
	Shape            string                       `json:"shape"`
	EqualAcross      []Mode                       `json:"equal_across"`
	EqualAcrossSteps []int                        `json:"equal_across_steps"`
	History          []map[string]json.RawMessage `json:"history"`
	Answer           map[string]json.RawMessage   `json:"answer"`
	Outcomes         []Outcome                    `json:"outcomes"`
	Effects          Effects                      `json:"effects"`
	EffectsUnordered []string                     `json:"effects_unordered"`
	Suspended        *Suspension                  `json:"suspended"`
	Trace            map[Mode]Trace               `json:"trace"`
}

// Suspension holds a host-side expectation. False is the explicit
// expectation that the run completes.
type Suspension struct {
	ReasonContains string `json:"reason_contains"`
}

func (s *Suspension) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("false")) {
		*s = Suspension{}
		return nil
	}
	type wire Suspension
	var value wire
	if err := decode(data, &value); err != nil {
		return err
	}
	if value.ReasonContains == "" {
		return fmt.Errorf("suspension requires reason_contains or false")
	}
	*s = Suspension(value)
	return nil
}

type OutcomeKind string

const (
	OK          OutcomeKind = "ok"
	Raised      OutcomeKind = "raised"
	Interrupted OutcomeKind = "interrupted"
	TimedOut    OutcomeKind = "timed_out"
	NotFound    OutcomeKind = "not_found"
	Rejected    OutcomeKind = "rejected"
	Unsupported OutcomeKind = "unsupported"
)

type Outcome struct {
	TextContains     string          `json:"text_contains"`
	Kind             OutcomeKind     `json:"kind"`
	Value            json.RawMessage `json:"value"`
	Empty            *bool           `json:"empty"`
	Retryable        *bool           `json:"retryable"`
	Code             *int            `json:"code"`
	Text             *string         `json:"text"`
	DeadlineMS       *int64          `json:"deadline_ms"`
	Attempt          *int            `json:"attempt"`
	Reason           string          `json:"reason"`
	Shape            string          `json:"shape"`
	EqualAcross      []Mode          `json:"equal_across"`
	EqualAcrossSteps []int           `json:"equal_across_steps"`
}

type Trace struct {
	Sequence   []string
	AliasFresh bool
	Omitted    []string
}

func (t *Trace) UnmarshalJSON(data []byte) error {
	var wire struct {
		Sequence json.RawMessage `json:"sequence"`
		Omitted  []string        `json:"omitted"`
	}
	if err := decode(data, &wire); err != nil {
		return err
	}
	if wire.Omitted == nil {
		return fmt.Errorf("trace requires an omitted list")
	}
	next := Trace{Omitted: wire.Omitted}
	var alias string
	if json.Unmarshal(wire.Sequence, &alias) == nil && alias == "fresh" {
		next.AliasFresh = true
	} else if err := json.Unmarshal(wire.Sequence, &next.Sequence); err != nil || next.Sequence == nil {
		return fmt.Errorf("trace sequence must be a string array or the alias fresh")
	}
	*t = next
	return nil
}

type ABI string

const (
	Core      ABI = "core"
	Component ABI = "component"
)

type Inventory struct {
	SDKs map[string]SDK `json:"sdks"`
}

type SDK struct {
	ABI                 ABI                `json:"abi"`
	Leg                 string             `json:"leg"`
	Identities          map[string]Listing `json:"identities"`
	ExpectedUnsupported map[string]string  `json:"expected_unsupported"`
	FailureSurface      []string           `json:"failure_surface"`
	FailureGaps         map[string]string  `json:"failure_gaps"`
	Ambient             Ambient            `json:"ambient"`
	MethodSurface       *MethodSurface     `json:"method_surface"`
}

type Listing struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

type Ambient struct {
	Outside map[string]string `json:"outside"`
	// Anywhere is an identity the SDK's runtime dispatches on its own account, wherever the runtime happens to be: inside a step, between
	// brackets, or after a step unwound. Its position follows the runtime's own schedule, not the script's, so it is neither a token nor a
	// step's dispatch. A reason is required, the identity must be in the SDK's expected_unsupported (no op of the script can target it) and
	// not also in Outside.
	Anywhere map[string]string            `json:"anywhere,omitempty"`
	InStep   map[string][]AmbientDispatch `json:"in_step"`
	// Pattern is an op's declared in-step pattern as written in section 5.4, e.g. "(target code=9 (@durable-poll-update)*)* target". It is
	// optional: an op with none places its own target once.
	Pattern map[string]string `json:"pattern,omitempty"`
}

type AmbientDispatch struct {
	Op     string `json:"op"`
	Reason string `json:"reason"`
}

type MethodSurface struct {
	Count  int    `json:"count"`
	Source string `json:"source"`
	Reason string `json:"reason"`
}

func decode(data []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if err := d.Decode(new(json.RawMessage)); err != io.EOF {
		return fmt.Errorf("trailing JSON after document")
	}
	return nil
}

type CallTable struct {
	Calls          []CallRow         `json:"calls"`
	UnclaimedSpecs map[string]string `json:"unclaimed_specs"`
}

type CallRow struct {
	Call        string          `json:"call"`
	Class       string          `json:"class"`
	Identities  CallIdentities  `json:"identities"`
	Ops         []string        `json:"ops"`
	Step        json.RawMessage `json:"step"`
	DSlot       *DeferSlot      `json:"d_slot"`
	ReturnsWord json.RawMessage `json:"returns_word"`
	Cases       string          `json:"cases"`
}

type CallIdentities struct {
	WIT  string `json:"wit"`
	Core string `json:"core"`
}

func (ids CallIdentities) name(abi ABI) string {
	switch {
	case abi == Core && ids.Core != "":
		return "core:" + ids.Core
	case abi == Component && ids.WIT != "":
		return "wit:" + ids.WIT
	}
	return ""
}

type DeferSlot struct {
	ID   string    `json:"id"`
	By   string    `json:"by"`
	Cite string    `json:"cite"`
	When *SlotWhen `json:"when"`
}

type SlotWhen struct {
	Store     string `json:"store"`
	StopArmed *bool  `json:"stop_armed"`
}
