package wasmtest

import "github.com/cleat-team/cleat/engine"

// EventType names a kind of workflow event, such as "call" or "await_signals".
// The set of names can grow as new kinds of events are added.
type EventType string

// Event is one entry in the workflow history returned by Execute.
// The exported fields describe the event's identity and order. The event also
// retains the recorded data Replay needs, including any call response.
//
// Pass events from Execute to Replay. You can copy or slice that history and
// edit its exported fields to test replay behavior. An Event built from a
// struct literal lacks the recorded data needed for replay.
type Event struct {
	Step      int       // Workflow step number.
	EventType EventType // Kind of event.
	Service   string    // Service name for a call.
	Op        string    // Operation name for a call.
	ScopeKey  string    // Scope key for a scope event.

	rec engine.EventRecord
}

func eventFromEngine(r engine.EventRecord) Event {
	return Event{
		Step:      r.Step,
		EventType: EventType(r.EventType),
		Service:   r.Service,
		Op:        r.Op,
		ScopeKey:  r.ScopeKey,
		rec:       r,
	}
}

func (e Event) toEngine() engine.EventRecord {
	// Preserve the recorded data while honoring edits to the SDK fields.
	r := e.rec
	r.Step = e.Step
	r.EventType = engine.EventType(e.EventType)
	r.Service = e.Service
	r.Op = e.Op
	r.ScopeKey = e.ScopeKey
	return r
}

func eventsFromEngine(history []engine.EventRecord) []Event {
	if history == nil {
		return nil
	}
	events := make([]Event, len(history))
	for i, record := range history {
		events[i] = eventFromEngine(record)
	}
	return events
}

func eventsToEngine(history []Event) []engine.EventRecord {
	if history == nil {
		return nil
	}
	records := make([]engine.EventRecord, len(history))
	for i, event := range history {
		records[i] = event.toEngine()
	}
	return records
}
