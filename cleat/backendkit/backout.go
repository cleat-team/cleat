package backendkit

// BackOutDrain, back-out steps 1 and 3-8 of the guarded drain (cleat#3552, design Q5, :2731-2930). It composes the
// shared rules of drain_rules.go, drain_record.go and restore_schedules.go and carries no copy of any of them. Every
// new unexported name starts with bo.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// boPollInterval is the wait between two reads of step 3's, step 4's and step 7's polling. It is a policy constant, as
// dtPollInterval and ddPollInterval are: the design names none. UNMEASURED; what would measure it is the server cost of
// drop-plan at one read every five seconds over the longest AuthorizedWait.
const boPollInterval = 5 * time.Second

// ErrBackOutSuspended is step 7's outcome when the final read says `suspended: true`: after steps 3-4 nothing this drain
// sent can suspend the tenant, so someone else did (an operator, outside the drain). BackOutDrain does not resume a
// suspension it did not make: the state stays "restoring" and the app raises an operator request naming the tenant.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
var ErrBackOutSuspended = errors.New("backendkit: tenant is suspended outside the drain; back-out does not resume it")

// BackOutDrain undoes a drain, or finds that the drain's drop already happened. It runs back-out steps 1 and 3-8 and is
// decided from the record Flip returns, never from an option: step 3 (the clock) runs only for an Unfenced record, step 4
// (the operator's resume-drained, through opt.Resume) only for a record whose SuspendAuthorized is set, and a Fenced
// record's resume must carry the fence. Steps 5 and 6 are RestoreSchedules over the record's Saved list, twice; step 7 is
// the final read, which must say `suspended: false`; step 8 is opt.Finish("restored").
//
// The outcome is "restored" (BackOutResult.Gone when an unbound record's tenant was gone), or "dropped", with the
// DropResult droppedResult gave, when the tenant this drain is bound to is gone: the drop committed, so the schedules went
// with it, and steps 5-7 are skipped. "dropped" is an outcome and not an error: the error is nil, and opt.Finish was
// called with "dropped". A Finish that fails is the call's error, and the outcome is then not recorded.
//
// Every other end leaves the record in "restoring" and calls no Finish: ErrBackOutUnsupported (Phase "wait", "resume",
// "restore" or "final") after UnresolvedReports consecutive replies that settle nothing (steps 3, 4 and 7) or at once
// for a guarded 501 on a restore (Unproven); *DrainKeyLostError after the drop-plan read that names the record's
// incarnation; ErrBackOutSuspended; ErrIncarnationConflict; *ErrDrainUnsupported or ErrDrainForbidden for a drop-plan the
// gate refused; an error naming schedules no guarded reply settled; and the context's. A later BackOutDrain continues
// from the same record. A record already "restored" or "dropped" returns that outcome with nothing sent.
//
// ctx must carry a deadline. tenantID, ks and base are as RestoreSchedules' and DrainTenant's: base is the
// provision-scoped client, which reads drop-plan; the tenant's own key, from ks, writes the schedules, after a probe proves
// it resolves to the record's incarnation. The operator's resume-drained is opt.Resume: the app holds no admin key.
//
// It never sends /resume, /enable, /disable, the plain DELETE or a cancel.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
func (p *Provisioner) BackOutDrain(ctx context.Context, tenantID string, ks KeyStore, base *Client, opt BackOutOptions) (BackOutResult, error) {
	return boBackOut(ctx, drainRealClock{}, tenantID, ks, base, opt)
}

// boValidate is the refusal made before Flip: nothing is sent, and the record is not touched.
func boValidate(ctx context.Context, ks KeyStore, base *Client, opt BackOutOptions) error {
	switch {
	case opt.DrainID == "":
		return fmt.Errorf("%w: DrainID is empty", ErrInvalidDrainOptions)
	case opt.Flip == nil || opt.AttemptsDone == nil || opt.Resume == nil || opt.Finish == nil:
		return fmt.Errorf("%w: Flip, AttemptsDone, Resume and Finish must all be set", ErrInvalidDrainOptions)
	case ks == nil || base == nil:
		return fmt.Errorf("%w: BackOutDrain needs a key store and a provision-scoped client", ErrInvalidDrainOptions)
	}
	if _, ok := ctx.Deadline(); !ok {
		return fmt.Errorf("%w: BackOutDrain needs a context deadline", ErrInvalidDrainOptions)
	}
	return nil
}

// boRun is one BackOutDrain call's state.
type boRun struct {
	ctx  context.Context
	clk  drainClock
	id   string
	ks   KeyStore
	base *Client
	opt  BackOutOptions
	rec  DrainRecord
}

// boTrack counts consecutive unresolved replies of one step and keeps their reports. A resolving reply resets it.
type boTrack struct {
	n       int
	reports []ResumeReport
}

func (t *boTrack) reset() { t.n, t.reports = 0, nil }

// unresolved records one report and says whether the bound is reached.
func (t *boTrack) unresolved(r ResumeReport, bound int) bool {
	t.n++
	t.reports = append(t.reports, r)
	return t.n >= bound
}

func (t *boTrack) unsupported(phase string) error {
	return &ErrBackOutUnsupported{Phase: phase, Reports: append([]ResumeReport(nil), t.reports...)}
}

// boOutcome is where a step ended the call: a dropped outcome carries droppedResult's DropResult.
type boOutcome struct {
	dropped bool
	drop    DropResult
}

// boIsDropped reports whether the result of droppedResult or resolveIncarnationMoved is the "dropped" outcome. A nil
// error IS that outcome: droppedResult resent a recorded LastDrop and got a guarded reply, and a restore must not read
// it as success (rsMoved converts it to ErrTenantNotFound for exactly that reason). ErrTenantNotFound and
// ErrTenantReplaced are the same outcome with no reply to report.
func boIsDropped(err error) bool {
	return err == nil || errors.Is(err, ErrTenantNotFound) || errors.Is(err, ErrTenantReplaced)
}

// boBackOut is BackOutDrain with the clock a test drives.
func boBackOut(ctx context.Context, clk drainClock, id string, ks KeyStore, base *Client, opt BackOutOptions) (BackOutResult, error) {
	if err := boValidate(ctx, ks, base, opt); err != nil {
		return BackOutResult{}, err
	}
	opt = opt.withDefaults()
	// Step 1: from this commit on every Checkpoint for the DrainID answers ErrDrainAbandoned.
	rec, err := opt.Flip(ctx, opt.DrainID)
	if err != nil {
		return BackOutResult{}, err
	}
	switch rec.State {
	case "restoring":
	case "restored", "dropped":
		return BackOutResult{Outcome: rec.State}, nil
	default:
		return BackOutResult{}, fmt.Errorf("%w: Flip returned state %q, want \"restoring\"", ErrInvalidDrainOptions, rec.State)
	}
	if rec.Incarnation < 0 {
		return BackOutResult{}, fmt.Errorf("%w: the record names incarnation %d", ErrInvalidDrainOptions, rec.Incarnation)
	}
	// An unbound record has had no Checkpoint with an incarnation, so it cannot have authorized, fenced, saved or dropped
	// anything. A Flip that says otherwise is broken: step 3 would read a 404 with no clock and step 4 would settle nothing.
	if rec.Incarnation == 0 && (rec.SuspendAuthorized || rec.Unfenced || rec.Fenced || rec.AuthorizedWait != 0 ||
		rec.LastDrop != nil || len(rec.Saved) > 0 || len(rec.Gens) > 0) {
		return BackOutResult{}, fmt.Errorf("%w: the record authorized, fenced or saved something but names no incarnation", ErrInvalidDrainOptions)
	}
	b := &boRun{ctx: ctx, clk: clk, id: id, ks: ks, base: base, opt: opt, rec: rec}
	// Step 2.
	if err := opt.AttemptsDone(ctx); err != nil {
		return BackOutResult{}, err
	}
	// Step 3: the clock settles every unfenced authorization. A record that is only Fenced skips it.
	if rec.Unfenced {
		out, err := b.wait()
		if err != nil || out.dropped {
			return b.end(out, err)
		}
	}
	// Step 4: the commit point. Always, once a suspend or a drop was authorized, even when drop-plan reads live.
	if rec.SuspendAuthorized {
		out, err := b.resume()
		if err != nil || out.dropped {
			return b.end(out, err)
		}
	}
	// Steps 5 and 6.
	for pass := 0; pass < 2; pass++ {
		res, dr, rerr := rsRestoreAt(ctx, clk, id, rec.Incarnation, ks, base, rec.Saved, rec.LastDrop)
		out, err := b.restoreOutcome(res, dr, rerr)
		if err != nil || out.dropped {
			return b.end(out, err)
		}
	}
	// Step 7.
	f, err := b.final()
	if err != nil {
		return BackOutResult{}, err
	}
	if f.out.dropped {
		return b.end(f.out, nil)
	}
	// Step 8.
	if err := opt.Finish(ctx, opt.DrainID, "restored"); err != nil {
		return BackOutResult{}, err
	}
	return BackOutResult{Outcome: "restored", Gone: f.gone}, nil
}

// end finishes a step that ended the call: an error is returned as it is, with no Finish; a dropped outcome is recorded
// with Finish("dropped") and returned with a nil error.
func (b *boRun) end(out boOutcome, err error) (BackOutResult, error) {
	if err != nil {
		return BackOutResult{}, err
	}
	if err := b.opt.Finish(b.ctx, b.opt.DrainID, "dropped"); err != nil {
		return BackOutResult{}, err
	}
	return BackOutResult{Outcome: "dropped", Drop: out.drop}, nil
}

// boPlanRead is one resolved drop-plan read: Status 404 only on an unbound record, a current reply otherwise.
type boPlanRead struct {
	plan drainPlan
	out  boOutcome
}

// poll reads drop-plan with the provision-scoped client until a reply resolves, and returns it.
//
//   - a transport error, a non-2xx status other than 404/403/501, an undecodable 200, or a 200 that is not a current plan
//     (legacy) is unresolved: it is recorded in tr and, after UnresolvedReports in a row, is ErrBackOutUnsupported{Phase}.
//     Never droppedResult, since it says nothing about the tenant.
//   - 501 and 403 are drainPlanRefusal's errors, returned as they are.
//   - a bound record: 404, or a current reply naming another incarnation, is the dropped outcome (droppedResult).
//   - a current reply naming the record's incarnation, or on an unbound record any current reply or a 404, is returned to
//     the step.
func (b *boRun) poll(phase string, tr *boTrack) (boPlanRead, error) {
	bound := b.rec.Incarnation != 0
	for {
		if err := b.ctx.Err(); err != nil {
			return boPlanRead{}, err
		}
		pl, err := readDrainPlan(b.ctx, b.base, b.id)
		var rep *ResumeReport
		switch {
		case err != nil:
			if cerr := b.ctx.Err(); cerr != nil {
				return boPlanRead{}, cerr
			}
			rep = &ResumeReport{Status: upstreamStatus(err), Err: err.Error()}
		case pl.Status == http.StatusNotImplemented || pl.Status == http.StatusForbidden:
			err := drainPlanRefusal(pl, b.rec.Incarnation)
			var u *ErrDrainUnsupported
			if errors.As(err, &u) {
				u.Phase = phase
			}
			return boPlanRead{}, err
		case pl.Status == http.StatusNotFound:
			if !bound {
				tr.reset()
				return boPlanRead{plan: pl}, nil
			}
			dr, derr := droppedResult(b.ctx, b.clk, b.base, b.id, b.rec, seenGone)
			return b.dropped(tr, dr, derr)
		case !pl.Current:
			rep = &ResumeReport{Status: pl.Status, Detail: "legacy"}
		case bound && pl.Inc != b.rec.Incarnation:
			dr, derr := droppedResult(b.ctx, b.clk, b.base, b.id, b.rec, seenReplaced)
			return b.dropped(tr, dr, derr)
		default:
			tr.reset()
			return boPlanRead{plan: pl}, nil
		}
		if tr.unresolved(*rep, b.opt.UnresolvedReports) {
			return boPlanRead{}, tr.unsupported(phase)
		}
		if err := b.clk.Sleep(b.ctx, boPollInterval); err != nil {
			return boPlanRead{}, err
		}
	}
}

// dropped turns droppedResult's answer into the poll's: the dropped outcome, or its error when that is neither of the
// outcome's two forms.
func (b *boRun) dropped(tr *boTrack, dr DropResult, err error) (boPlanRead, error) {
	if !boIsDropped(err) {
		return boPlanRead{}, err
	}
	tr.reset()
	return boPlanRead{out: boOutcome{dropped: true, drop: dr}}, nil
}

// wait is step 3: the first current reply's `now` is T0, and the wait ends at the first reply whose `now` is strictly
// after T0 + AuthorizedWait. Ordinary polls (current, the clock not yet past) are not counted; the context bounds the
// loop. A dropped outcome skips step 4.
func (b *boRun) wait() (boOutcome, error) {
	tr, noClock := &boTrack{}, &boTrack{}
	var t0 time.Time
	have := false
	for {
		r, err := b.poll("wait", tr)
		if err != nil || r.out.dropped {
			return r.out, err
		}
		// A reply with no clock (an unbound record's 404) says nothing about the wait: unresolved, never a dereference.
		if r.plan.Plan.Now == nil {
			// poll reset tr for this reply, so the no-clock replies are counted in their own tracker.
			if noClock.unresolved(ResumeReport{Status: r.plan.Status, Detail: "no clock"}, b.opt.UnresolvedReports) {
				return boOutcome{}, noClock.unsupported("wait")
			}
			if err := b.clk.Sleep(b.ctx, boPollInterval); err != nil {
				return boOutcome{}, err
			}
			continue
		}
		noClock.reset()
		now := *r.plan.Plan.Now
		switch {
		case !have:
			t0, have = now, true
		case now.After(t0.Add(b.rec.AuthorizedWait)):
			return boOutcome{}, nil
		}
		if err := b.clk.Sleep(b.ctx, boPollInterval); err != nil {
			return boOutcome{}, err
		}
	}
}

// resume is step 4: the operator's resume-drained, carrying the record's incarnation, repeated while its reports settle
// nothing.
//
//   - a guarded 200 settles; on a Fenced record it must carry `fence`, and one without it settles nothing.
//   - a guarded 404, or a guarded 409 incarnation_moved, says only that the bound incarnation is gone: one drop-plan read
//     decides (resolveIncarnationMoved), and the outcome is dropped, or ErrIncarnationConflict when the read still names
//     the record's incarnation.
//   - a report without `guarded` (an older worker's tail miss, nothing written), a transport error, a 5xx, and any other
//     guarded reply is unresolved: never droppedResult. After UnresolvedReports of them in a row,
//     ErrBackOutUnsupported{Phase: "resume", Reports}; no further Resume is sent after that, or after a resolving reply.
func (b *boRun) resume() (boOutcome, error) {
	tr := &boTrack{}
	for {
		rep, err := b.opt.Resume(b.ctx, b.id, b.rec.Incarnation)
		if err != nil {
			if cerr := b.ctx.Err(); cerr != nil {
				return boOutcome{}, cerr
			}
			// Keep what the app reported beside the error: a 5xx's status tells the causes apart in Reports.
			rep.Err = err.Error()
		}
		switch {
		case err != nil || !rep.Guarded:
		case rep.Status == http.StatusOK:
			if !b.rec.Fenced || rep.Fence != nil {
				return boOutcome{}, nil
			}
		case rep.Status == http.StatusNotFound, rep.Status == http.StatusConflict && rep.Detail == "incarnation_moved":
			dr, derr := resolveIncarnationMoved(b.ctx, b.clk, b.base, b.id, b.rec)
			if !boIsDropped(derr) {
				// The one read is not poll's: a transport error is returned as it is, and a refusal names this step.
				var u *ErrDrainUnsupported
				if errors.As(derr, &u) && u.Phase == "" {
					u.Phase = "resume"
				}
				return boOutcome{}, derr
			}
			return boOutcome{dropped: true, drop: dr}, nil
		}
		if tr.unresolved(rep, b.opt.UnresolvedReports) {
			return boOutcome{}, tr.unsupported("resume")
		}
		if err := b.clk.Sleep(b.ctx, boPollInterval); err != nil {
			return boOutcome{}, err
		}
	}
}

// restoreOutcome maps one RestoreSchedules pass (steps 5 and 6) to the call's next move: a zero boOutcome and a nil error
// means the pass is clean. The first matching row wins.
//
//  1. Unproven non-empty → ErrBackOutUnsupported{Phase: "restore", Unproven}, before anything else the pass met: no
//     pass 6, no Finish.
//  2. *TenantKeyLostError → one drop-plan read: gone or another incarnation → dropped; the record's incarnation →
//     *DrainKeyLostError{Incarnation, KeyIDs}; a legacy reply or a transport error stays unresolved, bounded.
//  3. ErrTenantNotFound or ErrTenantReplaced → dropped, with the DropResult rsRestoreAt's one read produced.
//  4. any other error → returned as it is: ErrIncarnationConflict, *ErrDrainUnsupported, ErrRecoveryInProgress, schedules
//     no guarded reply settled, the context's. Restore errors carry no UnresolvedReports bound.
func (b *boRun) restoreOutcome(res RestoreResult, dr DropResult, err error) (boOutcome, error) {
	if len(res.Unproven) > 0 {
		return boOutcome{}, &ErrBackOutUnsupported{Phase: "restore", Unproven: append([]ScheduleRef(nil), res.Unproven...)}
	}
	var lost *TenantKeyLostError
	switch {
	case err == nil:
		return boOutcome{}, nil
	case errors.As(err, &lost):
		r, perr := b.poll("final", &boTrack{})
		if perr != nil || r.out.dropped {
			return r.out, perr
		}
		return boOutcome{}, &DrainKeyLostError{Incarnation: b.rec.Incarnation, KeyIDs: lost.KeyIDs}
	case errors.Is(err, ErrTenantNotFound), errors.Is(err, ErrTenantReplaced):
		return boOutcome{dropped: true, drop: dr}, nil
	}
	return boOutcome{}, err
}

// boFinalRead is step 7's read: gone is an unbound record's 404.
type boFinalRead struct {
	gone bool
	out  boOutcome
}

// final is step 7: one current drop-plan read, which must say `suspended: false`. A bound record compares the incarnation
// (a 404 or another one is the dropped outcome); an unbound one compares nothing, takes any current reply, and reads a
// 404 as Gone, and never reaches droppedResult.
func (b *boRun) final() (boFinalRead, error) {
	r, err := b.poll("final", &boTrack{})
	if err != nil {
		return boFinalRead{}, err
	}
	if r.out.dropped {
		return boFinalRead{out: r.out}, nil
	}
	if r.plan.Status == http.StatusNotFound {
		return boFinalRead{gone: true}, nil
	}
	if r.plan.Plan.Suspended {
		return boFinalRead{}, ErrBackOutSuspended
	}
	return boFinalRead{}, nil
}
