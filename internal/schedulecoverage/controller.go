package schedulecoverage

import (
	"context"
	"errors"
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
	// MarkTimeout bounds one mark write, one permit publish or withdraw and one evidence
	// read; zero means DefaultMarkTimeout.
	MarkTimeout time.Duration
	// FenceTimeout bounds one fence call; zero means DefaultFenceTimeout.
	FenceTimeout time.Duration
	// RecoverTimeout bounds one PrepareRecovery or Recover; zero means DefaultRecoverTimeout.
	RecoverTimeout time.Duration
	// LockWait bounds how long FinishRevoke waits for the operation lock after its drain;
	// zero means DefaultLockWait. The HTTP server passes its own deadline instead.
	LockWait time.Duration

	reg     *Registry
	ledger  Ledger
	writers map[uuid.UUID]MarkWriter
	newID   func() uuid.UUID
	// op serialises every operation that changes the ledger or a database: Enroll,
	// Activate, BeginRevoke, the retirement half of a revocation, PrepareRecovery and
	// Recover. It is a one-slot channel so a waiter can give up when its context ends.
	// One controller instance owns its ledger.
	op chan struct{}
	lc *lifecycle
}

// ErrBusy means the operation lock was not free before the caller's context ended. Nothing
// changed; the call can be retried.
var ErrBusy = errors.New("another operation holds the controller; nothing changed, retry")

// acquire takes the operation lock, or returns ErrBusy when ctx ends first. A free lock is
// taken even when ctx is already done.
func (c *Controller) acquire(ctx context.Context) error {
	select {
	case c.op <- struct{}{}:
		return nil
	default:
	}
	select {
	case c.op <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ErrBusy
	}
}

func (c *Controller) releaseOp() { <-c.op }

// NewController builds a controller. writers is keyed by lineage; a lineage with no
// writer cannot be marked, so an enrollment naming it stays incomplete.
func NewController(reg *Registry, ledger Ledger, writers map[uuid.UUID]MarkWriter) *Controller {
	return &Controller{reg: reg, ledger: ledger, writers: writers, newID: uuid.New, op: make(chan struct{}, 1)}
}

// Enroll resolves, records and marks. A rejected or incomplete result is a normal return;
// a *LedgerError is the one error, and means no mark was attempted.
func (c *Controller) Enroll(ctx context.Context, req EnrollRequest) (EnrollResponse, error) {
	if err := req.Validate(); err != nil {
		return rejected(err.Error()), nil
	}
	if err := c.acquire(ctx); err != nil {
		return EnrollResponse{}, err
	}
	defer c.releaseOp()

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

func (c *Controller) markTimeout() time.Duration {
	if c.MarkTimeout > 0 {
		return c.MarkTimeout
	}
	return DefaultMarkTimeout
}

func (c *Controller) mark(ctx context.Context, req EnrollRequest, rec Record) EnrollResponse {
	timeout := c.markTimeout()
	eventID := uuid.MustParse(rec.Enrolled.EventID)
	resp := EnrollResponse{EventID: rec.Enrolled.EventID}
	byAlias := map[string]MarkResult{}
	all := true
	for _, t := range rec.Enrolled.Targets {
		lineage := uuid.MustParse(t.Lineage)
		res := MarkResult{LineageID: t.Lineage}
		w, ok := c.writers[lineage]
		if berr := c.enrollBarrier(ctx, lineage); berr != nil {
			// A permit row must never stand beside a mark: the mark is not attempted until
			// the generation is revoked. The retry re-runs the (idempotent) barrier.
			res.Error = "the lineage's open generation could not be revoked before its mark"
		} else if !ok {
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
