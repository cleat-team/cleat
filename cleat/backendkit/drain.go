package backendkit

// DrainTenant: steps −1 to 3 of the S5 guarded drain (cleat#3552, design Q5). It returns nil at step 4, when the audit
// export is next; the drop itself is DropTenantDrained's.
//
// One loop, one round per pass. A round does the state's sends (step 1's schedule rounds, phase A's listing and
// cancels, step 3's listing), then reads drop-plan, then, in phase A on a poll that reads 0, makes the fenced suspend.
// Every send is made only while the LATEST drop-plan read was current and named the bound incarnation. The rules the
// other S5 helpers share are not here: the stall tracker, the Authorization builder and the guarded-write refusal
// resolver are drain_rules.go's, the wire calls and classifiers drain_routes.go's, the key check and droppedResult
// drain_record.go's.

import (
	"context"
	"errors"
	"net/http"
	"time"
)

const (
	// dtPollInterval is the wait between two rounds. A policy choice, UNMEASURED: what would size it is the worker's
	// per-round cost (a drop-plan read and four run listings).
	dtPollInterval = 5 * time.Second
	// dtRunsReported is how many run ids ErrDrainBlocked.Runs keeps (design :2395-2396).
	dtRunsReported = 100
)

// dtUnsettledStatuses are the run statuses a listing asks for: every status that is not settled (engine/status_vocabulary.go,
// engine/defer_phase.go). Completeness is UNMEASURED (no CHECK constraint pins the vocabulary); a status missed here is
// invisible to the listing but still counted by drop-plan, so the stall rule fires: fail-closed.
var dtUnsettledStatuses = []string{"ready", "running", "suspended", "terminating"}

type dtState int

const (
	dtLegacyWait dtState = iota // no current drop-plan read yet: nothing bound, nothing sent
	dtSchedules                 // step 1
	dtLive                      // phase A (phase B runs inside the round whose poll reads 0)
	dtSuspended                 // step 3's polling
)

// errDtSkip ends a round's sends without ending the call (a 401 reloaded the key, or a batch stopped on tenant_suspended).
var errDtSkip = errors.New("backendkit: drain round's sends stop here")

// DrainTenant is steps −1 to 3 of the guarded drain: it checks the tenant key, previews and binds the incarnation,
// disables the tenant's schedules (recording each in opt.Checkpoint first), cancels every unsettled run with the
// incarnation-guarded cancel, and suspends the tenant with the fenced suspend once nothing is unsettled. It returns nil
// when the tenant is suspended with no unsettled run: the audit export is next (step 4), then DropTenantDrained.
//
// ks and base are the app's key store and the provision-scoped client; the tenant client is derived from base and the
// stored key. A call is bounded by opt.AttemptTimeout. It never sends the plain /suspend, /cancel or schedule routes, and
// never starts a drop or a delete. One narrow exception: a re-run on a DrainID whose record already holds a LastDrop (a
// DropTenantDrained attempt that never finished) can, on a 404 or a replaced incarnation, resend that recorded
// drop-drained once through droppedResult; the resend carries the recorded authorization, and writes nothing to a tenant
// that has no row. Its errors: ErrDrainBlocked and ErrDrainUnsupported (the stall rule), DrainKeyLostError,
// ErrTenantReplaced, ErrTenantNotFound, ErrIncarnationConflict, ErrDrainForbidden, ErrDrainAbandoned, ErrNotSuspended
// and the context's.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
func (p *Provisioner) DrainTenant(ctx context.Context, tenantID string, ks KeyStore, base *Client, opt DrainOptions) error {
	if err := opt.validate(); err != nil {
		return err
	}
	opt = opt.withDefaults()
	if base == nil && p != nil {
		base = p.c
	}
	if base == nil {
		return errors.New("backendkit: DrainTenant needs a provision-scoped client (base, or a Provisioner that has one)")
	}
	ctx, cancel := context.WithTimeout(ctx, opt.AttemptTimeout)
	defer cancel()
	return dtDrain(ctx, drainRealClock{}, tenantID, ks, base, opt)
}

// dtRun is one DrainTenant attempt's state.
type dtRun struct {
	clk    drainClock
	opt    DrainOptions
	id     string
	ks     KeyStore
	base   *Client
	client *Client
	ik     int64 // step −1's incarnation
	inc    int64 // I, once bound (0 before)
	lastI  int64 // the last current drop-plan read's incarnation
	rec    DrainRecord
	stall  *drainStall
	state  dtState

	latestCurrent bool // the latest drop-plan read was current and named the bound incarnation
	admit         bool // this round's step 1 met rule 2
	fired         bool // the stall rule fired this round; the verdict is built at the round's end

	prevIDs  map[string]bool
	visible  int
	newRuns  int
	internal int
	runs     []RunRef
	haveRuns bool
	listed   []RunRef // this round's listing, every page
}

func dtDrain(ctx context.Context, clk drainClock, id string, ks KeyStore, base *Client, opt DrainOptions) error {
	if err := opt.validate(); err != nil {
		return err
	}
	opt = opt.withDefaults()
	r := &dtRun{clk: clk, opt: opt, id: id, ks: ks, base: base, state: dtLegacyWait, internal: -1,
		stall: newDrainStall(clk, opt.StallAfter, opt.ClockOnly)}
	// The read form: the record in any state, authorizing nothing. A record that is not "draining" ends the call here,
	// whatever the app's Checkpoint does for the read form.
	rec, err := opt.Checkpoint(ctx, opt.DrainID, 0, nil, nil, nil)
	if err != nil {
		return err
	}
	if rec.State != "draining" {
		return ErrDrainAbandoned
	}
	r.rec = rec
	// Step −1.
	kc, err := drainKeyCheck(ctx, clk, id, ks, base, rec)
	if err != nil {
		return err
	}
	if kc.legacy {
		return &ErrDrainUnsupported{ErrDrainBlocked: ErrDrainBlocked{Incarnation: rec.Incarnation}, LegacyPlans: 1}
	}
	if kc.dropped {
		return ErrTenantNotFound
	}
	r.client, r.ik = kc.client, kc.ik
	return r.loop(ctx)
}

func (r *dtRun) loop(ctx context.Context) error {
	for {
		r.stall.beginRound()
		r.fired, r.admit = false, false
		if err := r.work(ctx); err != nil && !errors.Is(err, errDtSkip) {
			return err
		}
		done, err := r.pollRound(ctx)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if r.state == dtSchedules && r.admit {
			// Rule 2 is a fact about the round's listings, whatever the poll that closed the round read.
			r.state = dtLive
		}
		if r.fired {
			return r.stall.verdict(r.blockedBase())
		}
		if err := r.clk.Sleep(ctx, dtPollInterval); err != nil {
			return err
		}
	}
}

// curInc is the incarnation an error reports: the bound one, else the last current read's.
func (r *dtRun) curInc() int64 {
	if r.inc > 0 {
		return r.inc
	}
	if r.rec.Incarnation > 0 {
		return r.rec.Incarnation
	}
	return r.lastI
}

func (r *dtRun) blockedBase() ErrDrainBlocked {
	b := ErrDrainBlocked{Phase: r.stall.phase, Unsettled: int(r.stall.min), Visible: r.visible, Internal: r.internal,
		NewRuns: r.newRuns, Runs: r.runs, Incarnation: r.curInc()}
	return b
}

// keepClock advances the stall timer through a round that read no count (a 501, a 5xx, a transport error): the minimum
// stays where it was, so a drop-plan that never answers still ends the wait instead of looping to the call's deadline.
// It is only called once a count has been read: before that there is no minimum to keep, and poll returns the error
// instead, so ErrDrainBlocked never reports an Unsettled nobody read.
func (r *dtRun) keepClock() {
	if r.stall.started {
		r.fired = r.stall.observe(r.stall.phase, r.stall.min) || r.fired
	}
}

// droppedErr is droppedResult's answer as DrainTenant returns it: the helper's own error, and a nil (LastDrop resent)
// is still "the tenant is gone", never "ready for export".
func (r *dtRun) droppedErr(ctx context.Context, seen drainSeen) error {
	_, err := droppedResult(ctx, r.clk, r.base, r.id, r.rec, seen)
	if err == nil {
		return ErrTenantNotFound
	}
	return err
}

// movedErr is the guarded-write refusal rule for a refusal naming another incarnation: one drop-plan read.
func (r *dtRun) movedErr(ctx context.Context) error {
	rec := r.rec
	rec.Incarnation = r.inc
	_, err := resolveIncarnationMoved(ctx, r.clk, r.base, r.id, rec)
	if err == nil {
		return ErrTenantNotFound
	}
	return err
}

// refusal applies the guarded-write refusal rule to one reply. stop is true when the call must end; err is what it ends
// with.
func (r *dtRun) refusal(ctx context.Context, reply GuardedReply) (bool, error) {
	switch k := guardedRefusal(reply); k {
	case refusalMoved:
		return true, r.movedErr(ctx)
	case refusalUnauthenticated, refusalLockUnavailable:
		return true, refusalStop(k, r.curInc())
	}
	return false, nil
}

// rekey is the mid-drain 401: step −1 again with the bound record (reload, probe, compare with the incarnation).
func (r *dtRun) rekey(ctx context.Context) error {
	kc, err := drainKeyCheck(ctx, r.clk, r.id, r.ks, r.base, r.rec)
	if err != nil {
		return err
	}
	if kc.legacy {
		return &ErrDrainUnsupported{ErrDrainBlocked: ErrDrainBlocked{Incarnation: r.curInc()}, LegacyPlans: 1}
	}
	if kc.dropped {
		return ErrTenantNotFound
	}
	r.client, r.ik = kc.client, kc.ik
	return errDtSkip
}

// checkpoint is one Checkpoint call with the bound incarnation, its refusals mapped: another incarnation is a dropped
// tenant, an abandoned drain stops.
func (r *dtRun) checkpoint(ctx context.Context, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) (DrainRecord, error) {
	rec, err := r.opt.Checkpoint(ctx, r.opt.DrainID, r.inc, add, settle, auth)
	if err != nil {
		if errors.Is(err, ErrTenantReplaced) {
			return DrainRecord{}, r.droppedErr(ctx, seenReplaced)
		}
		return DrainRecord{}, err
	}
	r.rec = rec
	return rec, nil
}

func (r *dtRun) work(ctx context.Context) error {
	switch r.state {
	case dtSchedules:
		return r.schedules(ctx)
	case dtLive:
		if err := r.listRuns(ctx); err != nil {
			return err
		}
		return r.cancels(ctx)
	case dtSuspended:
		return r.listRuns(ctx)
	}
	return nil
}

// ---- step 1 ----------------------------------------------------------------

func dtGen(rec DrainRecord, ref ScheduleRef) (gen, settled int64) {
	for _, g := range rec.Gens {
		if g.Ref == ref {
			return g.Gen, g.SettledGen
		}
	}
	return 0, 0
}

func (r *dtRun) listSchedules(ctx context.Context, kind string) (ScheduleListing, error) {
	l, err := r.client.EnabledSchedules(ctx, kind)
	if err == nil {
		if !l.Authoritative {
			r.stall.count(causeListing)
		}
		return l, nil
	}
	if e := ctx.Err(); e != nil {
		return l, e
	}
	var us *UpstreamStatusError
	switch {
	case errors.As(err, &us):
		if us.Status == http.StatusUnauthorized {
			return l, r.rekey(ctx)
		}
		return l, err
	case errors.Is(err, errListingNotJSON):
		return l, err
	}
	// A transport error: no listing, so nothing is known and nothing is admitted.
	r.stall.count(causeListing)
	return ScheduleListing{}, nil
}

// schedules is one round of step 1 (design :995-1014). It sends only while the latest drop-plan read was current.
func (r *dtRun) schedules(ctx context.Context) error {
	if !r.latestCurrent {
		return nil
	}
	rec, err := r.checkpoint(ctx, nil, nil, nil) // part 1
	if err != nil {
		return err
	}
	var pending []ScheduleRef
	for _, g := range rec.Gens {
		if g.Gen > g.SettledGen {
			pending = append(pending, g.Ref)
		}
	}
	core, err := r.listSchedules(ctx, ScheduleKindCore) // part 2
	if err != nil {
		return err
	}
	plug, err := r.listSchedules(ctx, ScheduleKindPlugin)
	if err != nil {
		return err
	}
	listed := append(append([]ScheduleRef{}, core.Refs...), plug.Refs...)
	for _, ref := range listed { // part 3
		rec, err := r.checkpoint(ctx, []ScheduleRef{ref}, nil, nil)
		if err != nil {
			return err
		}
		gen, _ := dtGen(rec, ref)
		if err := r.disable(ctx, ref, gen); err != nil {
			return err
		}
	}
	for _, ref := range pending { // part 4
		if dtContainsRef(listed, ref) {
			continue
		}
		rec, err := r.checkpoint(ctx, nil, nil, nil)
		if err != nil {
			return err
		}
		gen, settled := dtGen(rec, ref)
		if gen <= settled {
			continue
		}
		if err := r.disable(ctx, ref, gen); err != nil {
			return err
		}
	}
	// Rule 2: the round that had nothing to do, on authoritative listings.
	r.admit = len(pending) == 0 && core.Authoritative && plug.Authoritative && len(core.Refs) == 0 && len(plug.Refs) == 0
	return nil
}

func dtContainsRef(refs []ScheduleRef, ref ScheduleRef) bool {
	for _, x := range refs {
		if x == ref {
			return true
		}
	}
	return false
}

// disable sends one guarded disable under gen and settles it on a guarded 200 or 404. A refusal stops the call.
func (r *dtRun) disable(ctx context.Context, ref ScheduleRef, gen int64) error {
	reply, err := r.client.SetScheduleEnabledGuarded(ctx, ref, false, r.inc)
	if err != nil {
		if e := ctx.Err(); e != nil {
			return e
		}
		return nil // transport: pending, re-sent next round
	}
	if reply.Status == http.StatusUnauthorized {
		return r.rekey(ctx)
	}
	r.stall.reply(reply.Guarded)
	if stop, err := r.refusal(ctx, reply); stop {
		return err
	}
	if reply.Guarded && (reply.Status == http.StatusOK || reply.Status == http.StatusNotFound) {
		_, err := r.checkpoint(ctx, nil, []ScheduleAck{{Ref: ref, Gen: gen}}, nil)
		return err
	}
	return nil
}

// ---- phase A ---------------------------------------------------------------

// listRuns lists every unsettled status across every page, with the tenant key, and fills Visible, Runs and NewRuns. A
// status whose listing fails (5xx, transport) is skipped and the round keeps the last full round's report.
func (r *dtRun) listRuns(ctx context.Context) error {
	var all []RunRef
	visible, complete := 0, true
	for _, st := range dtUnsettledStatuses {
		page, err := r.client.ListRunsByStatus(ctx, st)
		if err != nil {
			if e := ctx.Err(); e != nil {
				return e
			}
			if upstreamStatus(err) == http.StatusUnauthorized {
				return r.rekey(ctx)
			}
			var us *UpstreamStatusError
			if errors.As(err, &us) && us.Status < 500 {
				return err
			}
			complete = false
			continue
		}
		all = append(all, page.Runs...)
		visible += page.Total
	}
	r.listed = all
	if !complete {
		return nil
	}
	ids := make(map[string]bool, len(all))
	n := 0
	for _, run := range all {
		ids[run.ID] = true
		if r.haveRuns && !r.prevIDs[run.ID] {
			n++
		}
	}
	r.prevIDs, r.haveRuns, r.visible, r.newRuns = ids, true, visible, n
	r.runs = all[:min(len(all), dtRunsReported)]
	return nil
}

// cancels sends the pre-emptive guarded cancel to every listed run that is not already terminating.
func (r *dtRun) cancels(ctx context.Context) error {
	if !r.latestCurrent {
		return nil
	}
	for _, run := range r.listed {
		if run.Status == "terminating" {
			continue
		}
		reply, err := r.client.CancelGuarded(ctx, run.ID, CancelGuardedOptions{Preemptive: true, Incarnation: r.inc})
		if err != nil {
			if e := ctx.Err(); e != nil {
				return e
			}
			continue // transport: no change assumed, resent next round
		}
		if reply.Status == http.StatusUnauthorized {
			return r.rekey(ctx)
		}
		r.stall.reply(reply.Guarded)
		if stop, err := r.refusal(ctx, reply); stop {
			return err
		}
		if reply.Guarded && reply.Status == http.StatusConflict && reply.Detail == "tenant_suspended" {
			// Suspended since this round's poll: no cancel is ever sent again, and nothing authorizes the transition.
			r.state = dtSuspended
			return errDtSkip
		}
		// Every other reply (200, a skip, an unguarded one, a 5xx) leaves the run to the next round's listing.
	}
	return nil
}

// ---- the poll, phase B and step 4 ------------------------------------------

// poll reads drop-plan with the provision-scoped client and applies the read to the stall tracker. current is true only
// for a current read of the bound incarnation.
func (r *dtRun) poll(ctx context.Context) (drainPlan, bool, error) {
	pl, err := readDrainPlan(ctx, r.base, r.id)
	if err != nil {
		if e := ctx.Err(); e != nil {
			return pl, false, e
		}
		var us *UpstreamStatusError
		if errors.As(err, &us) && us.Status < 500 {
			return pl, false, err
		}
		if !r.stall.started {
			// No drop-plan read has ever answered with a count (the unbound preview): there is nothing to wait on and no
			// run is known to be stuck. The error is the answer (plan D4); nothing was sent, so a re-run is safe.
			return pl, false, err
		}
		r.latestCurrent = false
		r.keepClock()
		return pl, false, nil
	}
	switch pl.Status {
	case http.StatusForbidden:
		return pl, false, ErrDrainForbidden
	case http.StatusNotImplemented:
		if r.inc == 0 {
			return pl, false, drainPlanRefusal(pl, r.rec.Incarnation)
		}
		r.stall.count(causeGate)
		r.latestCurrent = false
		r.keepClock()
		return pl, false, nil
	case http.StatusNotFound:
		return pl, false, r.droppedErr(ctx, seenGone)
	}
	if !pl.Current {
		r.stall.count(causeLegacy)
		r.latestCurrent = false
		phase := "live"
		if pl.Plan.Suspended {
			phase = "suspended"
		}
		r.fired = r.stall.observe(phase, pl.Plan.UnsettledRuns) || r.fired
		return pl, false, nil
	}
	if r.inc == 0 {
		// Step 0's compare and bind: only I == Ik binds.
		if pl.Inc != r.ik {
			return pl, false, r.droppedErr(ctx, seenReplaced)
		}
		rec, err := r.opt.Checkpoint(ctx, r.opt.DrainID, pl.Inc, nil, nil, nil)
		if err != nil {
			if errors.Is(err, ErrTenantReplaced) {
				return pl, false, r.droppedErr(ctx, seenReplaced)
			}
			return pl, false, err
		}
		r.rec, r.inc = rec, pl.Inc
	} else if pl.Inc != r.inc {
		return pl, false, r.droppedErr(ctx, seenReplaced)
	}
	r.lastI = pl.Inc
	r.latestCurrent = true
	r.stall.plan(pl.Plan.Fence != nil)
	r.internal = -1
	if pl.Plan.UnsettledInternalRuns != nil {
		r.internal = int(*pl.Plan.UnsettledInternalRuns)
	}
	phase := "live"
	if pl.Plan.Suspended {
		phase = "suspended"
	}
	r.fired = r.stall.observe(phase, pl.Plan.UnsettledRuns) || r.fired
	return pl, true, nil
}

// pollRound reads drop-plan once and acts on it: the state transitions, step 4, and phase B. done is step 4.
func (r *dtRun) pollRound(ctx context.Context) (bool, error) {
	pl, cur, err := r.poll(ctx)
	if err != nil || !cur {
		return false, err
	}
	return r.afterRead(ctx, pl)
}

func (r *dtRun) afterRead(ctx context.Context, pl drainPlan) (bool, error) {
	switch r.state {
	case dtLegacyWait:
		r.state = dtSchedules
		if pl.Plan.Suspended {
			r.state = dtSuspended
		}
	case dtSchedules, dtLive:
		if pl.Plan.Suspended {
			r.state = dtSuspended
		}
	case dtSuspended:
		if !pl.Plan.Suspended {
			return false, ErrNotSuspended
		}
	}
	switch r.state {
	case dtSuspended:
		return pl.Plan.UnsettledRuns == 0, nil
	case dtLive:
		if pl.Plan.UnsettledRuns == 0 {
			return r.phaseB(ctx, pl)
		}
	}
	return false, nil
}

// phaseB is the fenced suspend, on the poll that read 0. A reply without a fence authorizes nothing (cause 2 was counted
// by the poll); otherwise the authorization is recorded before it is sent.
func (r *dtRun) phaseB(ctx context.Context, pl drainPlan) (bool, error) {
	auth, ok := drainAuthorize(pl, drainRouteSuspend, r.opt)
	if !ok {
		return false, nil
	}
	if _, err := r.checkpoint(ctx, nil, nil, &auth); err != nil {
		return false, err
	}
	reply, err := sendSuspendDrained(ctx, r.base, r.id, auth)
	if err != nil {
		if e := ctx.Err(); e != nil {
			return false, e
		}
		return r.afterSuspend(ctx) // ambiguous: one poll
	}
	r.stall.reply(reply.Guarded)
	if stop, err := r.refusal(ctx, reply.GuardedReply); stop {
		return false, err
	}
	switch {
	case reply.Status == http.StatusUnauthorized:
		return false, &UpstreamStatusError{Status: reply.Status, Body: truncateBody(reply.Body)}
	case reply.Status == http.StatusForbidden:
		gate, err := drained403(reply.GuardedReply, pl.Status == http.StatusOK)
		if err != nil {
			return false, err
		}
		if gate {
			r.stall.count(causeGate)
		}
		return false, nil
	case reply.Status == http.StatusNotImplemented:
		if drainedGate501(reply.GuardedReply) {
			r.stall.count(causeGate)
		}
		return false, nil
	case reply.Status == http.StatusNotFound:
		if reply.Guarded {
			return false, ErrTenantNotFound
		}
		return false, nil // an older worker's tail miss: nothing written, resent next round
	case reply.Status == http.StatusOK && reply.Guarded:
		return r.afterSuspend(ctx)
	case reply.Status >= 500:
		return r.afterSuspend(ctx)
	}
	// 409 unsettled_runs, request_expired, fence_moved, fence_required, a 400 and anything else: stay in phase A. The
	// stall timer is not reset.
	return false, nil
}

// afterSuspend is the one poll after a suspend whose outcome is known (200) or not (transport, 5xx).
func (r *dtRun) afterSuspend(ctx context.Context) (bool, error) {
	pl, cur, err := r.poll(ctx)
	if err != nil || !cur {
		return false, err
	}
	if !pl.Plan.Suspended {
		return false, nil
	}
	r.state = dtSuspended
	return pl.Plan.UnsettledRuns == 0, nil
}
