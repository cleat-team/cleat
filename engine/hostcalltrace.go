package engine

import (
	"strings"
)

// HostCallTraceOptions configures the test-only Wasmtime dispatch observer.
// ReturnsWord contains component identities whose result reserves the stop bit.
// FlagSources holds independently classified capabilities for component
// identities. Keep both maps immutable for the lifetime of the option.
// The callback runs synchronously and may retain the event it receives.
type HostCallTraceOptions struct {
	Nonce       string
	Callback    func(HostCallTraceEvent)
	ReturnsWord map[string]bool
	FlagSources map[string]HostCallFlagSources
}

// AsEngineOption installs the per-execution dispatch observer for conformance tests.
func (options HostCallTraceOptions) AsEngineOption() EngineOption {
	return func(e *Engine) { e.hostCallTrace = options }
}

// HostCallTracePair is the resumable wait's forwarded deadline and attempt.
type HostCallTracePair struct {
	Deadline int64 `json:"deadline"`
	Attempt  int64 `json:"attempt"`
}

// HostCallTraceEvent is a finalized dispatch, a host drain, or an execution's
// terminal result. Nil optional fields indicate that the dispatch had no
// observation at that boundary.
type HostCallTraceEvent struct {
	Seq         uint64              `json:"seq"`
	Kind        string              `json:"kind"`
	Identity    string              `json:"identity,omitempty"`
	Bracket     string              `json:"bracket,omitempty"`
	Refused     *bool               `json:"refused"`
	Stop        bool                `json:"stop"`
	Suspends    bool                `json:"suspends"`
	FlagSources HostCallFlagSources `json:"flag_sources"`
	StopSource  string              `json:"stop_source,omitempty"`
	Answer      *string             `json:"answer"`
	ABICode     *uint32             `json:"abi_code"`
	HandleIn    []string            `json:"handle_in"`
	PairIn      *HostCallTracePair  `json:"pair_in"`
	PairOut     *HostCallTracePair  `json:"pair_out"`
	Status      string              `json:"status,omitempty"`
	Reason      string              `json:"reason,omitempty"`
}

type hostCallTrace struct {
	options HostCallTraceOptions
	next    uint64
	current *hostCallDispatch
	pending []*hostCallDispatch
}

type hostCallDispatch struct {
	HostCallTraceEvent
	parent          *hostCallDispatch
	before          *SuspendError
	depth           int
	layout          resultLayout
	done            bool
	returnsWord     bool
	answerTruncated bool
}

func (tr *hostCallTrace) enqueue(event HostCallTraceEvent) *hostCallDispatch {
	tr.next++
	event.Seq = tr.next
	d := &hostCallDispatch{HostCallTraceEvent: event}
	tr.pending = append(tr.pending, d)
	return d
}

func (tr *hostCallTrace) publish(d *hostCallDispatch) {
	d.done = true
	for len(tr.pending) > 0 && tr.pending[0].done {
		first := tr.pending[0]
		tr.pending[0] = nil
		tr.pending = tr.pending[1:]
		tr.options.Callback(first.HostCallTraceEvent)
	}
}

func (s *execSession) beginHostCall(identity string) *hostCallDispatch {
	tr := s.hostCallTrace
	d := tr.enqueue(HostCallTraceEvent{Kind: "dispatch", Identity: identity})
	d.parent, d.before = tr.current, s.suspendErr
	d.returnsWord = tr.options.ReturnsWord[identity]
	d.FlagSources = tr.options.FlagSources[identity]
	d.FlagSources.Suspends = true
	if strings.HasPrefix(identity, "core:") || d.returnsWord {
		d.FlagSources.Stop = true
	}
	tr.current = d
	return d
}

func (s *execSession) finishHostCall(d *hostCallDispatch) {
	d.Suspends = s.suspendErr != nil && s.suspendErr != d.before
	tr := s.hostCallTrace
	tr.current = d.parent
	tr.publish(d)
}

func (tr *hostCallTrace) markLog(message string) {
	if tr.current == nil || tr.options.Nonce == "" {
		return
	}
	marker, ok := strings.CutPrefix(message, "cleat-hostcalls/"+tr.options.Nonce+"/")
	if !ok {
		return
	}
	if marker == "return" {
		tr.current.Bracket = marker
		return
	}
	verb, path, ok := strings.Cut(marker, "/")
	if !ok || (verb != "open" && verb != "close") {
		return
	}
	for _, part := range strings.Split(path, ".") {
		if part == "" || strings.Trim(part, "0123456789") != "" {
			return
		}
	}
	tr.current.Bracket = verb + " " + path
}

func (d *hostCallDispatch) setAnswer(answer string) {
	d.Answer = &answer
}
