package backendkit

// DropTenantDrained, step 5 of the guarded drain (cleat#3552, design Q5). It composes the shared rules of
// drain_rules.go, drain_routes.go and drain_record.go; it carries no copy of any of them. Every new unexported name
// starts with dd.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// ddPollInterval is the wait between two rounds of the drop's polling. It is a policy constant: the design names none.
// UNMEASURED; what would measure it is the latency and server cost of drop-plan at one read every five seconds over one
// StallAfter, which sets the per-drain read rate (12 a minute) and how long a settle waits to be seen.
const ddPollInterval = 5 * time.Second

// DropTenantDrained is step 5 of the guarded drain: the fenced drop of a tenant the drain suspended.
//
// It reads the app's record first (Checkpoint(DrainID, 0, nil, nil, nil)): a record bound to no incarnation is
// ErrDrainUnbound, with nothing sent. It then reads drop-plan with base and polls until the tenant is suspended with no
// unsettled run; a tenant that never gets there ends the call with *ErrDrainBlocked{Phase: "suspended"} after
// DrainOptions.StallAfter, or *ErrDrainUnsupported when the stall rule reads a cause (a fleet that cannot do this drain).
// With the tenant suspended and settled it records an authorization (Checkpoint with the plan's incarnation) and sends
// drop-drained with the plan's fence, which is sent whenever the plan reports one; with no fence it sends nothing unless
// DrainOptions.ClockOnly says to. A reply lost in transit is answered by resending the identical recorded request,
// never a new authorization.
//
// A tenant that is already gone is read from one drop-plan read (or, after a guarded drop-drained 404 or 409
// incarnation_moved, from one more) and answered by what the record holds, as droppedResult does:
//   - gone, and the record holds a drop: the recorded request is resent, identical, until a guarded reply arrives or the
//     call ends. The result is the reply's heads when it carried them, otherwise DropResult{}, and the error is nil.
//   - gone, and the record holds no drop (this drain never authorized one): ErrTenantNotFound, with nothing sent.
//   - another incarnation behind the id: NOTHING is sent, so the replacement sees no request. The error is always
//     ErrTenantReplaced; the result is DropResult{Replaced: true} when the record holds a drop (the incarnation this
//     drain was bound to is gone) and DropResult{} when it holds none.
//
// Because a resend is judged as a first send, a fenced resend that meets a tenant recreated and suspended since returns
// ErrFenceMoved: that error is not proof that nothing was dropped.
//
// Every request goes through base, the provision-scoped client, and carries X-Confirm and X-Audit-Loss: accepted. The
// signature carries no audit disposition, so the helper records the caller's acceptance of the audit loss between the
// operator's export and the drop (D-E); an expectation option is not offered. tenantID must be the canonical lowercase
// UUID the server compares X-Confirm with, and is otherwise ErrInvalidDrainOptions with nothing sent. A permanent 400
// the helper cannot name loops to the stall rule like any reply that settles nothing.
//
// It never sends the plain DELETE, a cancel, a schedule write or a suspend. The ErrDrainBlocked it returns carries the
// phase, the lowest unsettled count, the internal count and the incarnation; Visible, NewRuns and Runs are empty, since
// this call lists nothing. AttemptTimeout bounds the call, on the real clock and on the virtual one alike.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
func (p *Provisioner) DropTenantDrained(ctx context.Context, tenantID string, base *Client, opt DrainOptions) (DropResult, error) {
	opt = opt.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, opt.AttemptTimeout)
	defer cancel()
	return ddDrop(ctx, drainRealClock{}, tenantID, base, opt)
}

// ddDrop is DropTenantDrained with the clock a test drives.
func ddDrop(ctx context.Context, clk drainClock, id string, base *Client, opt DrainOptions) (DropResult, error) {
	if base == nil {
		return DropResult{}, fmt.Errorf("%w: base client is nil", ErrInvalidDrainOptions)
	}
	if !ddCanonicalID(id) {
		return DropResult{}, fmt.Errorf("%w: tenant id %q is not a canonical lowercase UUID", ErrInvalidDrainOptions, id)
	}
	if err := opt.validate(); err != nil {
		return DropResult{}, err
	}
	opt = opt.withDefaults()
	rec, err := opt.Checkpoint(ctx, opt.DrainID, 0, nil, nil, nil)
	if err != nil {
		return DropResult{}, err
	}
	if rec.Incarnation == 0 {
		return DropResult{}, ErrDrainUnbound
	}
	d := &ddRun{ctx: ctx, clk: clk, base: base, id: id, opt: opt, rec: rec, inc: rec.Incarnation,
		st: newDrainStall(clk, opt.StallAfter, opt.ClockOnly), start: clk.Now()}
	return d.loop()
}

// ddCanonicalID reports whether id is a UUID in the form the server writes: 36 bytes, dashes at 8, 13, 18 and 23, and
// lowercase hex elsewhere. The handler answers 400 to an X-Confirm other than that form of the tenant's id.
func ddCanonicalID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case !('0' <= c && c <= '9' || 'a' <= c && c <= 'f'):
			return false
		}
	}
	return true
}

// ddRun is one call's state.
type ddRun struct {
	ctx   context.Context
	clk   drainClock
	base  *Client
	id    string
	opt   DrainOptions
	rec   DrainRecord // the latest the app returned: droppedResult and the refusal resolver read its LastDrop
	inc   int64       // the bound incarnation
	st    *drainStall
	start time.Time
}

// ddOutcome is what one round decided. done ends the call with res and err; otherwise the round ends and, when observe
// is set, feeds the stall rule unsettled (and carries internal into the verdict).
type ddOutcome struct {
	done      bool
	res       DropResult
	err       error
	observe   bool
	unsettled int64
	internal  int64
}

func ddEnd(res DropResult, err error) ddOutcome { return ddOutcome{done: true, res: res, err: err} }

func (d *ddRun) loop() (DropResult, error) {
	for {
		d.st.beginRound()
		o := d.round()
		if o.done {
			return o.res, o.err
		}
		if o.observe && d.st.observe("suspended", o.unsettled) {
			return DropResult{}, d.st.verdict(ErrDrainBlocked{Phase: "suspended", Unsettled: int(d.st.min), Internal: int(o.internal), Incarnation: d.inc})
		}
		if err := d.wait(ddPollInterval); err != nil {
			return DropResult{}, fmt.Errorf("drop tenant drained: %w", err)
		}
	}
}

// wait sleeps on the clock and then reports the context's end, or AttemptTimeout measured on the clock (a virtual clock
// does not move the context's deadline).
func (d *ddRun) wait(dur time.Duration) error {
	if err := d.clk.Sleep(d.ctx, dur); err != nil {
		return err
	}
	if err := d.ctx.Err(); err != nil {
		return err
	}
	if d.clk.Now().Sub(d.start) >= d.opt.AttemptTimeout {
		return context.DeadlineExceeded
	}
	return nil
}

// ddRetryable reports a drop-plan read that failed without an answer: a transport error or a 5xx. Such a read says
// nothing about the tenant, so the round observes nothing.
func ddRetryable(err error) bool {
	var ue *UpstreamStatusError
	if errors.As(err, &ue) {
		return ue.Status >= 500
	}
	var te *url.Error
	return errors.As(err, &te)
}

// ddSuspendedPhase names the phase on an ErrDrainUnsupported built by a resolver that leaves it empty.
func ddSuspendedPhase(err error) error {
	var u *ErrDrainUnsupported
	if errors.As(err, &u) {
		u.Phase = "suspended"
	}
	return err
}

func (d *ddRun) round() ddOutcome {
	pl, err := readDrainPlan(d.ctx, d.base, d.id)
	if err != nil {
		if cerr := d.ctx.Err(); cerr != nil {
			return ddEnd(DropResult{}, fmt.Errorf("drop tenant drained: %w", cerr))
		}
		if !ddRetryable(err) {
			return ddEnd(DropResult{}, err)
		}
		return ddOutcome{}
	}
	if err := drainPlanRefusal(pl, d.inc); err != nil {
		return ddEnd(DropResult{}, ddSuspendedPhase(err))
	}
	switch {
	case pl.Status == http.StatusNotFound:
		return ddEnd(droppedResult(d.ctx, d.clk, d.base, d.id, d.rec, seenGone))
	case !pl.Current:
		return ddEnd(DropResult{}, &ErrDrainUnsupported{ErrDrainBlocked: ErrDrainBlocked{Phase: "suspended", Incarnation: d.inc}, LegacyPlans: 1})
	case pl.Inc != d.inc:
		return ddEnd(droppedResult(d.ctx, d.clk, d.base, d.id, d.rec, seenReplaced))
	}
	d.st.plan(pl.Plan.Fence != nil)
	o := ddOutcome{observe: true, unsettled: pl.Plan.UnsettledRuns, internal: -1}
	if pl.Plan.UnsettledInternalRuns != nil {
		o.internal = *pl.Plan.UnsettledInternalRuns
	}
	if !pl.Plan.Suspended || pl.Plan.UnsettledRuns > 0 {
		return o
	}
	auth, ok := drainAuthorize(pl, drainRouteDrop, d.opt)
	if !ok {
		return o // cause 2, counted above: no fence and no ClockOnly
	}
	rec, err := d.opt.Checkpoint(d.ctx, d.opt.DrainID, pl.Inc, nil, nil, &auth)
	if err != nil {
		return ddEnd(DropResult{}, err)
	}
	if !ddRecorded(rec.LastDrop, auth) {
		return ddEnd(DropResult{}, fmt.Errorf("%w: Checkpoint did not record the drop authorization it was given", ErrInvalidDrainOptions))
	}
	d.rec = rec
	r, err := d.send(*rec.LastDrop)
	if err != nil {
		return ddEnd(DropResult{}, err)
	}
	return d.reply(r, o)
}

// ddRecorded reports whether the app recorded the authorization it was handed: the same route, incarnation and fence,
// and a not_after no later than the one authorized (a store of lower precision moves it earlier, which is the safe way).
func ddRecorded(got *Authorization, want Authorization) bool {
	if got == nil || got.Route != want.Route || got.Incarnation != want.Incarnation || got.NotAfter.After(want.NotAfter) {
		return false
	}
	if (got.Fence == nil) != (want.Fence == nil) {
		return false
	}
	return got.Fence == nil || *got.Fence == *want.Fence
}

// ddAmbiguous reports a reply that does not say whether the drop happened: a transport error (no reply) or a 5xx other
// than 501, guarded or not. 501 is the provisioner gate's definite answer.
func ddAmbiguous(r dropDrainedReply, err error) bool {
	return err != nil || r.Status >= 500 && r.Status != http.StatusNotImplemented
}

// send sends the recorded authorization, and resends the IDENTICAL body and headers after every ambiguous reply until
// one arrives or the call ends. It never calls Checkpoint and never rebuilds not_after: a resend does only what its
// recorded authorization allowed.
func (d *ddRun) send(a Authorization) (dropDrainedReply, error) {
	for {
		r, err := sendDropDrained(d.ctx, d.base, d.id, a)
		if !ddAmbiguous(r, err) {
			return r, nil
		}
		if werr := d.wait(drainResendInterval); werr != nil {
			return dropDrainedReply{}, fmt.Errorf("drop-drained reply lost: %w", werr)
		}
	}
}

// reply is the reply table of drop-drained, first match wins. o is the round's outcome so far (its unsettled read).
func (d *ddRun) reply(r dropDrainedReply, o ddOutcome) ddOutcome {
	g := r.GuardedReply
	moved := func() ddOutcome {
		return ddEnd(resolveIncarnationMoved(d.ctx, d.clk, d.base, d.id, d.rec))
	}
	switch {
	case g.Guarded && g.Status == http.StatusOK:
		if r.Heads == nil {
			return ddEnd(DropResult{}, nil)
		}
		return ddEnd(DropResult{AlreadyDropped: r.Reply.AlreadyDropped, Heads: r.Heads}, nil)
	case drainedGate501(g):
		d.st.count(causeGate)
		return o
	case guardedRefusal(g) == refusalMoved:
		return moved()
	case g.Guarded && g.Status == http.StatusNotFound:
		// A route-level "gone", resolved by one read, as a restart in that state is.
		return moved()
	case guardedRefusal(g) != refusalNone:
		return ddEnd(DropResult{}, refusalStop(guardedRefusal(g), d.inc))
	case g.Status == http.StatusForbidden:
		gate, err := drained403(g, true)
		if err != nil {
			return ddEnd(DropResult{}, err)
		}
		if gate {
			d.st.count(causeGate)
		}
		return o
	case g.Guarded && g.Status == http.StatusConflict && g.Detail == "unsettled_runs":
		d.st.reply(true)
		if g.Unsettled != nil {
			o.unsettled = *g.Unsettled
		}
		return o
	case g.Guarded && g.Status == http.StatusConflict && (g.Detail == "not_suspended" || g.Detail == "fence_moved"):
		return ddEnd(DropResult{}, g.DetailErr())
	}
	// request_expired, fence_required, any 400, an older worker's answer, and any reply this table does not name: nothing
	// was written, so the next round reads again and may authorize afresh.
	d.st.reply(g.Guarded)
	return o
}
