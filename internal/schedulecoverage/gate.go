package schedulecoverage

import (
	"context"
	"sync"
	"time"
)

// The gate is the worker's request-scoped eligibility check for covered access
// (cleat#5142 D-I task 5, r2). A request is eligible only while BOTH layers agree: the
// controller still honours its admission (Redeem), and the engine database the request
// reads still holds the matching live permit and no mark (the read callback). Either layer
// alone is not enough, and neither is cached: Recheck asks both again.
//
// The read is a callback with no database argument, so this package never imports the
// engine; the worker binds it to engine.ReadScheduleCoverage on the engine's own pool.

// Admitter is the part of AdmissionClient the gate uses; tests substitute a fake.
type Admitter interface {
	Admit(ctx context.Context, alias string) (AdmissionGrant, error)
	Redeem(ctx context.Context, g AdmissionGrant) error
	Release(ctx context.Context, g AdmissionGrant) error
}

// Bounds, chosen and not measured at a real gateway.
const (
	defaultReadTimeout    = 2 * time.Second
	defaultReleaseTimeout = 3 * time.Second
)

// ReasonNotRegistryAware is the reason a worker with no gate reports.
const ReasonNotRegistryAware = "not registry-aware: no admission path"

// Gate admits covered requests. A nil *Gate is a worker that is not registry-aware: every
// Acquire is ineligible.
type Gate struct {
	adm      Admitter
	alias    string
	read     func(context.Context, Permit) error
	withheld string

	// ReadTimeout bounds one predicate read; ReleaseTimeout bounds one Release. Zero is the default.
	ReadTimeout    time.Duration
	ReleaseTimeout time.Duration
}

// NewGate builds the gate for the lineage the alias names.
func NewGate(a Admitter, alias string, read func(context.Context, Permit) error) *Gate {
	return &Gate{adm: a, alias: alias, read: read}
}

// WithheldGate is a gate that never calls the controller and is always ineligible, with
// the stated reason: a worker topology that can never hold positive coverage.
func WithheldGate(reason string) *Gate { return &Gate{withheld: reason} }

func (g *Gate) readTimeout() time.Duration {
	if g.ReadTimeout > 0 {
		return g.ReadTimeout
	}
	return defaultReadTimeout
}

func (g *Gate) releaseTimeout() time.Duration {
	if g.ReleaseTimeout > 0 {
		return g.ReleaseTimeout
	}
	return defaultReleaseTimeout
}

// Eligibility is one request's coverage standing. It starts eligible or not, and once it is
// ineligible it stays so: a later Recheck never revives it.
type Eligibility struct {
	g *Gate

	mu       sync.Mutex
	eligible bool
	released bool
	grant    AdmissionGrant
	hasGrant bool
	reason   string
}

func ineligible(reason string) *Eligibility { return &Eligibility{reason: reason} }

// Acquire obtains an admission, then reads the four ids it carries. It is eligible only if
// both pass; any failure releases the admission at once.
func (g *Gate) Acquire(ctx context.Context) *Eligibility {
	switch {
	case g == nil:
		return ineligible(ReasonNotRegistryAware)
	case g.withheld != "":
		return ineligible(g.withheld)
	}
	grant, err := g.adm.Admit(ctx, g.alias)
	if err != nil {
		return ineligible("no admission: " + err.Error())
	}
	e := &Eligibility{g: g, grant: grant, hasGrant: true}
	if err := g.readBinding(ctx, grant.Permit); err != nil {
		e.fail(ctx, "the engine database does not hold the binding: "+err.Error())
		return e
	}
	e.eligible = true
	return e
}

func (g *Gate) readBinding(ctx context.Context, p Permit) error {
	rctx, cancel := context.WithTimeout(ctx, g.readTimeout())
	defer cancel()
	return g.read(rctx, p)
}

// fail makes the eligibility permanently ineligible and releases its admission. It is
// called with no lock held.
func (e *Eligibility) fail(ctx context.Context, reason string) {
	e.mu.Lock()
	e.eligible = false
	if e.reason == "" {
		e.reason = reason
	}
	e.mu.Unlock()
	e.releaseGrant(ctx)
}

// releaseGrant releases the admission on a context that outlives the request's: a
// cancelled request, or an expired readout, still releases, bounded by ReleaseTimeout.
func (e *Eligibility) releaseGrant(ctx context.Context) {
	e.mu.Lock()
	if !e.hasGrant || e.released {
		e.mu.Unlock()
		return
	}
	e.released = true
	grant := e.grant
	e.mu.Unlock()
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.g.releaseTimeout())
	defer cancel()
	_ = e.g.adm.Release(rctx, grant)
}

// Eligible reports whether covered access may proceed right now, as of the last
// Acquire or Recheck. It does not look again.
func (e *Eligibility) Eligible() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.eligible
}

// Permit is the four-id binding, set only while eligible.
func (e *Eligibility) Permit() (Permit, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.eligible {
		return Permit{}, false
	}
	return e.grant.Permit, true
}

// Reason says why the request is not eligible; empty while it is.
func (e *Eligibility) Reason() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.reason
}

// Recheck asks both layers again: the controller must redeem the admission AND the engine
// database must still hold the matching permit and no mark. A request admitted under one
// generation is never eligible under the next. It is sticky: a false answer is final and
// releases the admission.
func (e *Eligibility) Recheck(ctx context.Context) bool {
	e.mu.Lock()
	if !e.eligible {
		e.mu.Unlock()
		return false
	}
	grant := e.grant
	e.mu.Unlock()
	if err := e.g.adm.Redeem(ctx, grant); err != nil {
		e.fail(ctx, "the controller refused to redeem the admission: "+err.Error())
		return false
	}
	if err := e.g.readBinding(ctx, grant.Permit); err != nil {
		e.fail(ctx, "the engine database no longer holds the binding: "+err.Error())
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.eligible
}

// Release ends the request's admission. It is idempotent, and after it the request is no
// longer eligible. It releases on a context detached from ctx's cancellation, bounded by ReleaseTimeout.
func (e *Eligibility) Release(ctx context.Context) {
	e.mu.Lock()
	e.eligible = false
	if e.reason == "" {
		e.reason = "released"
	}
	e.mu.Unlock()
	e.releaseGrant(ctx)
}
