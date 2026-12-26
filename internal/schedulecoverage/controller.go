package schedulecoverage

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
)

// DefaultMarkTimeout bounds ONE mark write. It is a chosen bound, below the worker's 10 s
// request timeout, so a database that does not answer delays the enrollments queued
// behind it by at most this long per target rather than indefinitely.
const DefaultMarkTimeout = 4 * time.Second

// LedgerError means the ledger could not record the enrollment; no mark was attempted.
type LedgerError struct{ Err error }

func (e *LedgerError) Error() string { return "coverage ledger unavailable: " + e.Err.Error() }
func (e *LedgerError) Unwrap() error { return e.Err }

// Controller admits enrollments: ledger first, then every mark.
type Controller struct {
	// MarkTimeout bounds one mark write; zero means DefaultMarkTimeout.
	MarkTimeout time.Duration

	reg     *Registry
	ledger  Ledger
	writers map[uuid.UUID]MarkWriter
	newID   func() uuid.UUID
	// mu serialises enrollments. One controller instance owns its ledger.
	mu sync.Mutex
}

// NewController builds a controller. writers is keyed by lineage; a lineage with no
// writer cannot be marked, so an enrollment naming it stays incomplete.
func NewController(reg *Registry, ledger Ledger, writers map[uuid.UUID]MarkWriter) *Controller {
	return &Controller{reg: reg, ledger: ledger, writers: writers, newID: uuid.New}
}

// Enroll resolves, records and marks. A rejected or incomplete result is a normal return;
// a *LedgerError is the one error, and means no mark was attempted.
func (c *Controller) Enroll(ctx context.Context, req EnrollRequest) (EnrollResponse, error) {
	if err := req.Validate(); err != nil {
		return rejected(err.Error()), nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	key := req.Key()
	var rec Record
	rec, found := c.ledger.Lookup(key)
	if found {
		// A retry replays what was recorded, never a recomputation: the registry may have
		// changed, and the routine refuses different evidence under one event id.
		if !equalRequests(*rec.Enrolled.Request, req) {
			return rejected("a different request was already enrolled under this enrollment_id and kind"), nil
		}
	} else {
		ev, err := c.plan(req)
		if err != nil {
			return rejected(err.Error()), nil
		}
		if err := c.ledger.Append(ev); err != nil {
			return EnrollResponse{}, &LedgerError{Err: err}
		}
		rec = Record{Enrolled: ev, Committed: map[string]bool{}}
	}
	return c.mark(ctx, req, rec), nil
}

// plan resolves every alias, or fails naming the first unresolved one, before anything
// is written. It builds the enrolled event, including the evidence.
func (c *Controller) plan(req EnrollRequest) (Event, error) {
	var targets []Target
	byLineage := map[uuid.UUID]int{}
	var lineages, destinations []uuid.UUID
	for _, alias := range req.EngineAliases {
		t, err := c.reg.Engine(alias)
		if err != nil {
			return Event{}, err
		}
		i, seen := byLineage[t.Lineage]
		if !seen {
			i = len(targets)
			byLineage[t.Lineage] = i
			targets = append(targets, Target{Lineage: t.Lineage.String()})
			lineages = append(lineages, t.Lineage)
			destinations = append(destinations, t.Destination)
		}
		targets[i].Aliases = append(targets[i].Aliases, alias)
	}
	var ev Evidence
	switch req.Kind {
	case KindShards:
		ev = NewEvidence(true, false, lineages, destinations, nil)
	case KindPlugin:
		p, err := c.reg.Plugin(req.PluginAlias)
		if err != nil {
			return Event{}, err
		}
		sched := p.Scheduler
		ev = NewEvidence(req.Sharded, true, lineages, append(destinations, p.Destination), &sched)
	}
	r := req
	return Event{
		Type: EventEnrolled, Key: req.Key(), EventID: c.newID().String(),
		Request: &r, Targets: targets, Evidence: &ev,
	}, nil
}

func (c *Controller) mark(ctx context.Context, req EnrollRequest, rec Record) EnrollResponse {
	timeout := c.MarkTimeout
	if timeout <= 0 {
		timeout = DefaultMarkTimeout
	}
	eventID := uuid.MustParse(rec.Enrolled.EventID)
	resp := EnrollResponse{EventID: rec.Enrolled.EventID}
	byAlias := map[string]MarkResult{}
	all := true
	for _, t := range rec.Enrolled.Targets {
		lineage := uuid.MustParse(t.Lineage)
		res := MarkResult{LineageID: t.Lineage}
		w, ok := c.writers[lineage]
		if !ok {
			res.Error = "no mark writer is configured for this lineage"
		} else {
			mctx, cancel := context.WithTimeout(ctx, timeout)
			err := w.RecordMark(mctx, lineage, eventID, *rec.Enrolled.Evidence)
			cancel()
			switch {
			case err != nil:
				res.Error = err.Error()
			case !rec.Committed[t.Lineage]:
				// Audit only: the mark is already in. Failing to record that is reported as
				// incomplete so the worker retries, and the retry re-records it.
				if aerr := c.ledger.Append(Event{Type: EventMarkCommitted, Key: rec.Enrolled.Key, EventID: rec.Enrolled.EventID, Lineage: t.Lineage}); aerr != nil {
					res.Error = "the mark is committed but the ledger could not record it"
				} else {
					res.Committed = true
				}
			default:
				res.Committed = true
			}
		}
		all = all && res.Committed
		for _, a := range t.Aliases {
			r := res
			r.Alias = a
			byAlias[a] = r
		}
	}
	for _, a := range req.EngineAliases {
		resp.Marks = append(resp.Marks, byAlias[a])
	}
	resp.Status = StatusIncomplete
	if all {
		resp.Status = StatusCommitted
	}
	return resp
}

func rejected(reason string) EnrollResponse {
	return EnrollResponse{Status: StatusRejected, Reason: reason}
}
