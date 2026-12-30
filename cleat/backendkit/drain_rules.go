package backendkit

// The rules more than one S5 helper applies, each implemented once (cleat#3552, design Q5): the stall rule with its six
// counted causes, the Authorization builder, and the guarded-write refusal resolver. DrainTenant, DropTenantDrained,
// RestoreSchedules and BackOutDrain call these and never carry a copy.

import (
	"context"
	"net/http"
	"time"
)

// stallCause is one of the stall rule's counted causes that is reported by count: the other two are counted by their
// own inputs, reply (cause 1, unguarded replies) and plan (cause 2, no fence).
type stallCause int

const (
	causeLegacy  stallCause = iota + 1 // (3) a legacy drop-plan reply, or a key probe reply without X-Cleat-Tenant-Incarnation
	causeGate                          // (4) a 403 read by step 3's three-part rule, or the provisioner gate's 501
	causeLock                          // (5) a guarded 501 incarnation_lock_unavailable
	causeListing                       // (6) a listing on either backend that was not authoritative
)

// drainStall is the stall rule, one for both phases (design :2558-2590). It keeps the LOWEST unsettled_runs read in the
// current phase; if that minimum has not fallen for `after` it fires. It reads the count only, never the visible list,
// so a visible `terminating` run that never settles ends the wait exactly as an invisible one does.
//
// The six causes are counted per round, per reply. beginRound zeroes all of them, so the verdict reflects the LAST
// round: a cause met in an earlier round and absent from the last is not reported.
type drainStall struct {
	clk       drainClock
	after     time.Duration
	clockOnly bool

	started bool
	phase   string
	min     int64
	since   time.Time

	// cause 1: replies to guarded-route sends
	unguarded, guarded int
	// cause 2: drop-plan replies
	noFence, fenced int
	// causes 3-6
	legacy, gate, lock, listing int
}

// newDrainStall builds the tracker. clockOnly is DrainOptions.ClockOnly: a drop-plan without a fence is then no cause.
func newDrainStall(clk drainClock, after time.Duration, clockOnly bool) *drainStall {
	return &drainStall{clk: clk, after: after, clockOnly: clockOnly}
}

// beginRound starts a new round: all six causes and the send tallies are zeroed. The minimum and its timer are NOT.
func (s *drainStall) beginRound() {
	s.unguarded, s.guarded, s.noFence, s.fenced = 0, 0, 0, 0
	s.legacy, s.gate, s.lock, s.listing = 0, 0, 0, 0
}

// reply records one reply received from a guarded-route send (cancel-guarded, a set-enabled-guarded, a drained route),
// guarded or not. A transport error is no reply and is not recorded.
func (s *drainStall) reply(guarded bool) {
	if guarded {
		s.guarded++
	} else {
		s.unguarded++
	}
}

// plan records one drop-plan reply, fenced or not. It is a no-op under ClockOnly. Cause 2 holds only when at least one
// reply arrived this round and NONE carried a fence: a round that mixes an upgraded and an older worker is not cause 2,
// so a genuinely stuck run is reported as stuck and not as an unsupported fleet.
func (s *drainStall) plan(fenced bool) {
	if s.clockOnly {
		return
	}
	if fenced {
		s.fenced++
	} else {
		s.noFence++
	}
}

// count records one reply for a cause that has no input of its own. It adds one per call.
func (s *drainStall) count(c stallCause) {
	switch c {
	case causeLegacy:
		s.legacy++
	case causeGate:
		s.gate++
	case causeLock:
		s.lock++
	case causeListing:
		s.listing++
	}
}

// observe records the unsettled_runs the phase just read and reports whether the rule fires. A new phase starts a new
// minimum and a new timer; a fall in the minimum restarts the timer; it fires when the minimum has not fallen for
// `after` on the clock (at exactly `after`, not a tick before).
func (s *drainStall) observe(phase string, unsettled int64) bool {
	now := s.clk.Now()
	if !s.started || phase != s.phase {
		s.started, s.phase, s.min, s.since = true, phase, unsettled, now
	} else if unsettled < s.min {
		s.min, s.since = unsettled, now
	}
	return now.Sub(s.since) >= s.after
}

// verdict is what the fired rule returns, filled from base: *ErrDrainUnsupported when the last round met any cause,
// *ErrDrainBlocked otherwise.
func (s *drainStall) verdict(base ErrDrainBlocked) error {
	u := ErrDrainUnsupported{ErrDrainBlocked: base}
	met := false
	// (1) at least one guarded-route send, every reply to them unguarded, and no guarded reply among them.
	if s.unguarded >= 1 && s.guarded == 0 {
		u.Unguarded, met = s.unguarded, true
	}
	// (2) at least one drop-plan reply, none with a fence.
	if s.noFence >= 1 && s.fenced == 0 {
		u.NoFence, met = s.noFence, true
	}
	for _, c := range []struct {
		n   int
		dst *int
	}{{s.legacy, &u.LegacyPlans}, {s.gate, &u.GateRefusals}, {s.lock, &u.LockUnavailable}, {s.listing, &u.UnguardedListings}} {
		if c.n > 0 {
			*c.dst, met = c.n, true
		}
	}
	if met {
		return &u
	}
	b := base
	return &b
}

// drainAuthorize builds the Authorization for one drained request from a CURRENT drop-plan read (design :1062-1072).
//
//   - NotAfter = N + SuspendDeadline, Incarnation = I, Wait = SuspendDeadline + 2*ClockStepBackBound.
//   - Fence = the plan's fence whenever it reports one, ClockOnly or not.
//   - With no fence it authorizes (Fence nil) only under ClockOnly; otherwise it reports false, and the caller counts
//     cause 2 and sends nothing (D-G).
//
// A plan that is not current, an unknown route, or a plan without `now` is false. The options' zero durations take
// their defaults.
func drainAuthorize(plan drainPlan, route string, opt DrainOptions) (Authorization, bool) {
	if !plan.Current || plan.Plan.Now == nil || (route != drainRouteSuspend && route != drainRouteDrop) {
		return Authorization{}, false
	}
	opt = opt.withDefaults()
	a := Authorization{
		Route:       route,
		NotAfter:    plan.Plan.Now.Add(opt.SuspendDeadline),
		Fence:       plan.Plan.Fence,
		Incarnation: plan.Inc,
		Wait:        opt.SuspendDeadline + 2*opt.ClockStepBackBound,
	}
	if a.Fence == nil && !opt.ClockOnly {
		return Authorization{}, false
	}
	return a, true
}

// resolveIncarnationMoved is the guarded-write refusal rule's resolver for a refusal naming another incarnation (a
// guarded 409 incarnation_moved, or a key that resolved elsewhere): it makes EXACTLY ONE drop-plan read with pc, the
// provision-scoped client, and sends nothing else except droppedResult's own resend of LastDrop.
//
//   - 404 → droppedResult(seenGone); another current incarnation → droppedResult(seenReplaced).
//   - the record's own incarnation → ErrIncarnationConflict: no drop explains the refusal, nothing more is sent.
//   - a legacy reply → *ErrDrainUnsupported{LegacyPlans: 1}; 501 → {GateRefusals: 1}; 403 → ErrDrainForbidden.
//   - a transport error → returned.
//
// A caller with no record (RestoreSchedules) passes DrainRecord{Incarnation: inc}. A nil error means the outcome is
// dropped and DropResult is droppedResult's.
func resolveIncarnationMoved(ctx context.Context, clk drainClock, pc *Client, id string, rec DrainRecord) (DropResult, error) {
	pl, err := readDrainPlan(ctx, pc, id)
	if err != nil {
		return DropResult{}, err
	}
	if err := drainPlanRefusal(pl, rec.Incarnation); err != nil {
		return DropResult{}, err
	}
	switch {
	case pl.Status == http.StatusNotFound:
		return droppedResult(ctx, clk, pc, id, rec, seenGone)
	case !pl.Current:
		return DropResult{}, &ErrDrainUnsupported{ErrDrainBlocked: ErrDrainBlocked{Incarnation: rec.Incarnation}, LegacyPlans: 1}
	case pl.Inc != rec.Incarnation:
		return droppedResult(ctx, clk, pc, id, rec, seenReplaced)
	}
	return DropResult{}, ErrIncarnationConflict
}

// refusalStop is the error for the two refusals that stop a call with no read: a guarded 403
// incarnation_unauthenticated is read as a probe reply without the header (LegacyPlans), a guarded 501
// incarnation_lock_unavailable is LockUnavailable. Any other kind is nil. Whether a refusal stops the call is the
// caller's: DrainTenant and DropTenantDrained stop on all three, back-out's schedule restore stops on 409 and 403 and
// continues past a 501.
func refusalStop(k refusalKind, inc int64) error {
	switch k {
	case refusalUnauthenticated:
		return &ErrDrainUnsupported{ErrDrainBlocked: ErrDrainBlocked{Incarnation: inc}, LegacyPlans: 1}
	case refusalLockUnavailable:
		return &ErrDrainUnsupported{ErrDrainBlocked: ErrDrainBlocked{Incarnation: inc}, LockUnavailable: 1}
	}
	return nil
}
