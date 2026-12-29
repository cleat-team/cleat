package backendkit

// The types, errors, key check and droppedResult of the S5 guarded drain (cleat#3552, design Q5).
//
// Every exported symbol here says, in its doc comment, that the guarded drain is available on no deployment until
// D-I's coverage mechanism is enabled: a release cut between the S5 children then still ships the condition.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The defaults every unset DrainOptions / BackOutOptions field takes. Each cites the design line that states it.
const (
	// drainDefaultStallAfter is design :2560; the design itself calls 15 minutes an UNMEASURED choice.
	drainDefaultStallAfter = 15 * time.Minute
	// drainDefaultAttemptTimeout is design :1057.
	drainDefaultAttemptTimeout = 30 * time.Minute
	// drainDefaultSuspendDeadline is design :1058.
	drainDefaultSuspendDeadline = 2 * time.Minute
	// drainDefaultClockStepBack is design :1060.
	drainDefaultClockStepBack = 30 * time.Second
	// drainDefaultUnresolvedReports is design :1123.
	drainDefaultUnresolvedReports = 3
)

// drainResendInterval is how long droppedResult waits between two sends of the same recorded body. It is a policy
// choice: the design bounds the loop only by the context (:2534-2538), and nothing observable depends on the value,
// because the tests drive the loop with a fake clock. UNMEASURED; what would measure it is a worker restart's
// duration, which sets how long a lost reply stays lost.
const drainResendInterval = time.Second

// DrainOptions configures DrainTenant and DropTenantDrained.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type DrainOptions struct {
	// DrainID is app-chosen: ONE per drain of ONE tenant. Every retry, and the re-run after a resume, reuses it.
	DrainID string
	// Checkpoint is the app's write to its drain record, ATOMIC per DrainID (design :1026-1053). A nil Checkpoint is
	// ErrInvalidDrainOptions.
	Checkpoint func(ctx context.Context, drainID string, inc int64, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) (DrainRecord, error)
	// StallAfter is how long the lowest unsettled_runs may fail to fall before the drain stops. Default 15 minutes.
	StallAfter time.Duration
	// AttemptTimeout bounds one call; back-out waits this long for a running attempt. Default 30 minutes.
	AttemptTimeout time.Duration
	// SuspendDeadline: not_after = N + this on every drained request. Default 2 minutes.
	SuspendDeadline time.Duration
	// ClockStepBackBound is the most the database clock may step BACKWARDS after any reading, stated by the operator.
	// Independent of SuspendDeadline and never derived from it. Default 30 seconds.
	ClockStepBackBound time.Duration
	// ClockOnly is SEND-SIDE only: it lets an attempt authorize off a drop-plan reply that carries no fence, sending
	// no fence and recording Unfenced. A reply that carries a fence is always sent with it. The zero value (fenced)
	// never authorizes without a fence.
	ClockOnly bool
}

// withDefaults returns o with every non-positive duration replaced by its default. It is idempotent.
func (o DrainOptions) withDefaults() DrainOptions {
	if o.StallAfter <= 0 {
		o.StallAfter = drainDefaultStallAfter
	}
	if o.AttemptTimeout <= 0 {
		o.AttemptTimeout = drainDefaultAttemptTimeout
	}
	if o.SuspendDeadline <= 0 {
		o.SuspendDeadline = drainDefaultSuspendDeadline
	}
	if o.ClockStepBackBound <= 0 {
		o.ClockStepBackBound = drainDefaultClockStepBack
	}
	return o
}

// validate is the refusal made before any request: an empty DrainID or a nil Checkpoint.
func (o DrainOptions) validate() error {
	if o.DrainID == "" {
		return fmt.Errorf("%w: DrainID is empty", ErrInvalidDrainOptions)
	}
	if o.Checkpoint == nil {
		return fmt.Errorf("%w: Checkpoint is nil", ErrInvalidDrainOptions)
	}
	return nil
}

// Authorization is what one drained request is about to carry, recorded by Checkpoint before it is sent.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type Authorization struct {
	// Route is "suspend-drained" or "drop-drained".
	Route string
	// NotAfter is N + SuspendDeadline, N from the drop-plan reply the authorization is based on.
	NotAfter time.Time
	// Fence is nil when the request is sent without a fence.
	Fence *int64
	// Incarnation is from the same reply; always sent, fenced or not.
	Incarnation int64
	// Wait is SuspendDeadline + 2*ClockStepBackBound.
	Wait time.Duration
}

// The two routes an Authorization names.
const (
	drainRouteSuspend = "suspend-drained"
	drainRouteDrop    = "drop-drained"
)

// DrainRecord is the app's record of one drain, as Checkpoint returns it.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type DrainRecord struct {
	// State is "draining", "restoring", "restored" or "dropped".
	State string
	// Saved is the restoration set; it never shrinks.
	Saved []ScheduleRef
	// Gens holds one entry per Saved entry, the same set in the same order: Saved is the restoration list, Gens its
	// counters.
	Gens                                []ScheduleGen
	SuspendAuthorized, Fenced, Unfenced bool
	// Incarnation is bound by the first Checkpoint that carried one; 0 is unbound.
	Incarnation int64
	// AuthorizedWait is the max Wait over UNFENCED authorizations.
	AuthorizedWait time.Duration
	// LastDrop is the last drop-drained authorized; resent, never re-authorized.
	LastDrop *Authorization
}

// ScheduleRef names one schedule: Kind "core" (ID is the name) or "plugin" (ID is the id).
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type ScheduleRef struct {
	Kind string
	ID   string
}

// The two kinds of ScheduleRef.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
const (
	ScheduleKindCore   = "core"
	ScheduleKindPlugin = "plugin"
)

// ScheduleAck is an acknowledgment of one generation of one reference.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type ScheduleAck struct {
	Ref ScheduleRef
	Gen int64
}

// ScheduleGen is one reference's counters: pending while Gen > SettledGen.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type ScheduleGen struct {
	Ref        ScheduleRef
	Gen        int64
	SettledGen int64
}

// RestoreResult is what RestoreSchedules settled. Missing: a 404 (deleted since). Unproven: a guarded 501, which
// settles nothing.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type RestoreResult struct {
	Enabled, Missing, Unproven []ScheduleRef
}

// BackOutOptions is what only the app can do for BackOutDrain.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type BackOutOptions struct {
	DrainID string
	// Flip moves the record draining→restoring under Checkpoint's lock; idempotent.
	Flip func(ctx context.Context, drainID string) (DrainRecord, error)
	// AttemptsDone is step 2: every attempt returned or is past AttemptTimeout.
	AttemptsDone func(ctx context.Context) error
	// Resume is step 4: the operator's resume-drained with the record's incarnation, as reported.
	Resume func(ctx context.Context, tenantID string, incarnation int64) (ResumeReport, error)
	// Finish sets "restored" or "dropped" under the same lock.
	Finish func(ctx context.Context, drainID, state string) error
	// UnresolvedReports is, per step (3, 4, 7), the number of CONSECUTIVE replies that settle nothing before
	// ErrBackOutUnsupported; a resolving one resets it. Default 3.
	UnresolvedReports int
}

// withDefaults returns o with UnresolvedReports defaulted, and nothing else: DrainOptions has no such field.
func (o BackOutOptions) withDefaults() BackOutOptions {
	if o.UnresolvedReports <= 0 {
		o.UnresolvedReports = drainDefaultUnresolvedReports
	}
	return o
}

// ResumeReport is the reply the operator saw: 200 (+fence, +incarnation), 404, or 409 with its detail. Guarded: it
// carried "guarded": true (only resume-drained does). Err is a transport error or 5xx, so the Reports tell the
// causes apart.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type ResumeReport struct {
	Status             int
	Detail             string
	Guarded            bool
	Fence, Incarnation *int64
	Err                string
}

// BackOutResult is BackOutDrain's outcome: "restored" or "dropped". Drop is droppedResult's, when "dropped". Gone: an
// unbound record's step 7 read 404.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type BackOutResult struct {
	Outcome string
	Drop    DropResult
	Gone    bool
}

// DropResult is how a drop ended. Heads is nil exactly when no drop-drained reply was decoded ("none could be read"):
// a replaced tenant, "not ours", an unreadable resend, or an error. The heads are the tombstone's, whoever dropped it.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type DropResult struct {
	AlreadyDropped, Replaced bool
	Heads                    *AuditHeads
}

// AuditHeads are the two audit chain heads of a drop-drained reply: Audit from `audit_chain`, Domain from
// `audit_domain_chain`. Either is nil when the worker sent null.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type AuditHeads struct {
	Audit, Domain *AuditChainHead
}

// RunRef names one unsettled run.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type RunRef struct {
	ID, Status, DefName string
}

// The errors a drain returns.
var (
	// ErrDrainAbandoned is Checkpoint's refusal after the flip to restoring; the helper stops and sends nothing more.
	//
	// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
	ErrDrainAbandoned = errors.New("backendkit: drain abandoned")
	// ErrTenantReplaced means the tenant id now names another incarnation: the bound one was dropped. Nothing is sent
	// to the new one.
	//
	// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
	ErrTenantReplaced = errors.New("backendkit: tenant id names another incarnation")
	// ErrDrainUnbound means the record names no incarnation: Checkpoint's refusal of add/auth before step 0's bind,
	// and DropTenantDrained's of an unbound record.
	//
	// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
	ErrDrainUnbound = errors.New("backendkit: drain record is bound to no incarnation")
	// ErrIncarnationConflict means a guarded write was refused for the incarnation the tenant still has, while
	// drop-plan still names the record's: nothing more is sent. No drop explains it, so it is a worker bug or a
	// topology this design did not foresee, and it goes to the operator as a request, never as a normal drain result.
	//
	// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
	ErrIncarnationConflict = errors.New("backendkit: guarded write refused for the incarnation the tenant still has")
	// ErrDrainForbidden means a 403 the gate rule does not read as an older allow-list: nothing more is sent.
	//
	// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
	ErrDrainForbidden = errors.New("backendkit: the provision key may not reach this drain route")
	// ErrInvalidDrainOptions means an empty DrainID, a nil Checkpoint, or an incarnation the helper never sends.
	//
	// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
	ErrInvalidDrainOptions = errors.New("backendkit: invalid drain options")

	// ErrTenantIDDropped is the guarded routes' `tenant_id_dropped` detail.
	//
	// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
	ErrTenantIDDropped = errors.New("backendkit: tenant id was dropped")
	// ErrNotSuspended is the guarded routes' `not_suspended` detail.
	//
	// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
	ErrNotSuspended = errors.New("backendkit: tenant is not suspended")
	// ErrUnsettledRuns is the guarded routes' `unsettled_runs` detail.
	//
	// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
	ErrUnsettledRuns = errors.New("backendkit: tenant has unsettled runs")
	// ErrFenceMoved is the suspend-drained and drop-drained `fence_moved` detail: the tenant was resumed since the
	// fence was read.
	//
	// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
	ErrFenceMoved = errors.New("backendkit: tenant fence moved")
)

// DrainKeyLostError is a drain helper's lost key, after its drop-plan read. It unwraps to ErrTenantKeyLost.
// Incarnation is what every recovery request must carry (resume-drained, recovery-key's "incarnation"); KeyIDs are
// as ErrTenantKeyLost's.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type DrainKeyLostError struct {
	Incarnation int64
	KeyIDs      []string
}

func (e *DrainKeyLostError) Error() string {
	return fmt.Sprintf("%v (incarnation %d, key IDs: %q)", ErrTenantKeyLost, e.Incarnation, e.KeyIDs)
}

// Unwrap makes the loss match ErrTenantKeyLost.
func (e *DrainKeyLostError) Unwrap() error { return ErrTenantKeyLost }

// ErrDrainBlocked is the stall rule's verdict that a run is stuck. The app stops, sends no DELETE, never force-fails,
// and raises an operator request carrying these fields, Incarnation among them.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type ErrDrainBlocked struct {
	// Phase is "live" or "suspended".
	Phase string
	// Unsettled is the lowest unsettled_runs read in the phase; Visible and Runs come from the listings, Internal from
	// S5b (-1 on a worker without it).
	Unsettled, Visible, Internal, NewRuns int
	Runs                                  []RunRef
	// Incarnation is the record's, or on an unbound record the last current drop-plan read's (0 when none was read).
	Incarnation int64
}

func (e *ErrDrainBlocked) Error() string {
	return fmt.Sprintf("backendkit: drain blocked in phase %q: %d unsettled (%d visible, %d internal), %d new runs, incarnation %d",
		e.Phase, e.Unsettled, e.Visible, e.Internal, e.NewRuns, e.Incarnation)
}

// ErrDrainUnsupported is returned IN PLACE OF ErrDrainBlocked when the stall rule fires and the last round met any
// of six causes, each counted per reply. It says the fleet cannot yet do this drain, not that a run is stuck, so it
// does NOT satisfy errors.As(err, **ErrDrainBlocked); its embedded fields are reachable as u.Phase, u.Runs and so on.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type ErrDrainUnsupported struct {
	ErrDrainBlocked
	// Unguarded counts replies to guarded-route sends that lacked `guarded`; NoFence the drop-plan replies without a
	// fence; LegacyPlans the legacy drop-plan replies and header-less key probes; GateRefusals the gate 403s and
	// provisioner-gate 501s; LockUnavailable the guarded 501 incarnation_lock_unavailable replies; UnguardedListings
	// the non-authoritative listings.
	Unguarded, NoFence, LegacyPlans, GateRefusals, LockUnavailable, UnguardedListings int
}

func (e *ErrDrainUnsupported) Error() string {
	var causes []string
	for _, c := range []struct {
		name string
		n    int
	}{
		{"unguarded replies", e.Unguarded}, {"no fence", e.NoFence}, {"legacy plans", e.LegacyPlans},
		{"gate refusals", e.GateRefusals}, {"lock unavailable", e.LockUnavailable}, {"unguarded listings", e.UnguardedListings},
	} {
		if c.n > 0 {
			causes = append(causes, fmt.Sprintf("%s: %d", c.name, c.n))
		}
	}
	return fmt.Sprintf("backendkit: the fleet cannot do this drain (%s) in phase %q, incarnation %d",
		strings.Join(causes, ", "), e.Phase, e.Incarnation)
}

// ErrBackOutUnsupported says a back-out step ended unresolved after UnresolvedReports replies; the record's state
// stays "restoring". Phase is "wait" (step 3), "resume" (step 4), "restore" (steps 5-6) or "final" (step 7). Reports
// says which cause each reply was; Unproven names, in phase "restore", the references a guarded 501 left unsettled.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
type ErrBackOutUnsupported struct {
	Phase    string
	Reports  []ResumeReport
	Unproven []ScheduleRef
}

func (e *ErrBackOutUnsupported) Error() string {
	return fmt.Sprintf("backendkit: back-out unresolved in phase %q after %d report(s), %d reference(s) unproven",
		e.Phase, len(e.Reports), len(e.Unproven))
}

// drainClock is the seam every helper's wait goes through, so a test drives time without sleeping.
type drainClock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

// drainRealClock is the wall clock.
type drainRealClock struct{}

func (drainRealClock) Now() time.Time { return time.Now() }

// Sleep waits d, or returns ctx.Err() when the context ends first.
func (drainRealClock) Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// drainSeen is what a drop-plan read showed about the bound tenant. droppedResult is only ever called with a value
// derived from such a read: seenGone from a 404, seenReplaced from a current reply naming another incarnation. A
// route-level refusal (drop-drained 409 incarnation_moved, resume-drained 404 or 409 incarnation_moved) says only that
// the bound incarnation is gone; the caller that gets one makes the read (resolveIncarnationMoved does it, once) and
// passes what the read showed. A caller must not pass seenGone on a route reply alone: on a live replacement that
// would send a drop-drained to it, which the design forbids.
type drainSeen int

const (
	seenGone drainSeen = iota + 1
	seenReplaced
)

// droppedResult is the one path for "the tenant this drain is bound to is gone" (design step 5). pc is the
// provision-scoped client, the `base` of DropTenantDrained.
//
//   - LastDrop nil: this drain authorized no drop and nothing is sent. gone → ErrTenantNotFound, replaced →
//     ErrTenantReplaced; back-out maps both to outcome dropped.
//   - LastDrop set, replaced: nothing is sent; DropResult{Replaced: true}, ErrTenantReplaced.
//   - LastDrop set, gone: LastDrop is sent, the IDENTICAL body and headers every time, until a guarded reply ends it:
//     200 → the heads (AlreadyDropped as the reply says); 404, 409 incarnation_moved or fence_moved, and every other
//     guarded reply short of a retryable 5xx → DropResult{} (heads unavailable); a transport error, a reply without `guarded`
//     (an older worker's 404 or gate 403, nothing written) or a guarded 5xx other than 501 → wait drainResendInterval and send the
//     same bytes again. The context ends the loop, and the outcome is still dropped with heads unavailable, so the
//     error is nil.
//
// It never calls Checkpoint and never rebuilds not_after: a resend can do only what its recorded authorization
// allowed.
func droppedResult(ctx context.Context, clk drainClock, pc *Client, id string, rec DrainRecord, seen drainSeen) (DropResult, error) {
	if rec.LastDrop == nil {
		if seen == seenReplaced {
			return DropResult{}, ErrTenantReplaced
		}
		return DropResult{}, ErrTenantNotFound
	}
	if seen == seenReplaced {
		return DropResult{Replaced: true}, ErrTenantReplaced
	}
	for ctx.Err() == nil {
		reply, err := sendDropDrained(ctx, pc, id, *rec.LastDrop)
		if err == nil && reply.Guarded {
			switch {
			case reply.Status >= 500 && reply.Status != http.StatusNotImplemented:
				// try again: a guarded 5xx is a worker that could not answer. A 501 is not one: it is the provisioner
				// gate's definitive answer (a worker without the drained routes), and repeating it cannot change it.
			case reply.Status == http.StatusOK:
				if reply.Heads == nil {
					return DropResult{}, nil
				}
				return DropResult{AlreadyDropped: reply.Reply.AlreadyDropped, Heads: reply.Heads}, nil
			default:
				// 404, 409 incarnation_moved / fence_moved, and any other definitive refusal: nothing more to learn.
				return DropResult{}, nil
			}
		}
		if clk.Sleep(ctx, drainResendInterval) != nil {
			break
		}
	}
	return DropResult{}, nil
}

// keyChecked is step -1's result. client is the tenant client built from the record's Current; ik the incarnation
// the probe resolved the key to; legacy a probe reply without the header (the caller counts cause 3 or stops); dropped
// that the bound tenant is gone and drop is droppedResult's answer.
type keyChecked struct {
	client  *Client
	ik      int64
	legacy  bool
	dropped bool
	drop    DropResult
}

// drainKeyCheck is step -1 (design :774-806). rec.Incarnation == 0 means unbound. base is the worker's client: the
// tenant client is derived from it, and the drop-plan reads use it as the provision-scoped client.
//
//  1. A Recovery Current → ErrRecoveryInProgress, zero requests.
//  2. No record or no usable Current → the lost-key read.
//  3. The probe, GET /api/keys with the tenant key, retried over 5xx and timeouts. 200 with a positive
//     X-Cleat-Tenant-Incarnation → ik; without it → legacy. A bound record with ik ≠ rec.Incarnation → the refusal
//     resolver (one drop-plan read; nothing is sent with that key). 403/501 → ErrKeyManagementUnavailable. A 401 →
//     reload: a changed key goes round again, so every key a reload yields is probed and compared (the proven-key
//     rule); the same key → the lost-key read.
//  4. The lost-key read, one drop-plan: 404 or another current incarnation on a bound record → droppedResult; legacy →
//     ErrDrainUnsupported; 501/403 as the resolver; otherwise DrainKeyLostError with the record's incarnation (the
//     read's when unbound) and the KeyIDs the key store holds.
//
// Anything else the probe returns (a transport error that is not a timeout) is returned with nothing else sent. A 5xx
// or a timeout on the probe is retried until the context ends, so the context must carry a deadline, as
// EnsureAndConfirm's must.
func drainKeyCheck(ctx context.Context, clk drainClock, id string, ks KeyStore, base *Client, rec DrainRecord) (keyChecked, error) {
	for ctx.Err() == nil {
		kr, err := ks.Load(ctx, id)
		if err != nil {
			return keyChecked{}, err
		}
		if kr.Current != nil && kr.Current.Recovery {
			return keyChecked{}, ErrRecoveryInProgress
		}
		if !usableKey(kr.Current) {
			return drainLostKey(ctx, clk, id, base, kr, rec)
		}
		client := deriveTenantClient(base, id, kr.Current.Secret)
		var header http.Header
		err = retryHandshake(ctx, false, func() error {
			h, perr := drainProbe(ctx, client)
			header = h
			return perr
		})
		if upstreamStatus(err) == http.StatusUnauthorized {
			restart, rerr := reloadAfterUnauthorized(ctx, ks, id, kr)
			if rerr != nil {
				return keyChecked{}, rerr
			}
			if restart {
				continue
			}
			return drainLostKey(ctx, clk, id, base, kr, rec)
		}
		if err != nil {
			return keyChecked{}, err
		}
		ik := drainParseIncarnation(header.Get(drainIncarnationHeader))
		if ik == 0 {
			return keyChecked{client: client, legacy: true}, nil
		}
		if rec.Incarnation > 0 && ik != rec.Incarnation {
			dr, err := resolveIncarnationMoved(ctx, clk, base, id, rec)
			if err != nil {
				return keyChecked{}, err
			}
			return keyChecked{dropped: true, drop: dr}, nil
		}
		return keyChecked{client: client, ik: ik}, nil
	}
	return keyChecked{}, ctx.Err()
}

// drainParseIncarnation reads a positive integer, or 0 for anything else (absent, zero, negative, not an integer).
func drainParseIncarnation(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// drainLostKey is step -1's lost-key read: the one drop-plan that tells a lost key from a dropped tenant.
func drainLostKey(ctx context.Context, clk drainClock, id string, base *Client, kr KeyRecord, rec DrainRecord) (keyChecked, error) {
	pl, err := readDrainPlan(ctx, base, id)
	if err != nil {
		return keyChecked{}, err
	}
	if err := drainPlanRefusal(pl, rec.Incarnation); err != nil {
		return keyChecked{}, err
	}
	switch {
	case pl.Status == http.StatusNotFound:
		return drainKeyDropped(droppedResult(ctx, clk, base, id, rec, seenGone))
	case !pl.Current:
		return keyChecked{}, &ErrDrainUnsupported{ErrDrainBlocked: ErrDrainBlocked{Incarnation: rec.Incarnation}, LegacyPlans: 1}
	case rec.Incarnation > 0 && pl.Inc != rec.Incarnation:
		return drainKeyDropped(droppedResult(ctx, clk, base, id, rec, seenReplaced))
	}
	inc := rec.Incarnation
	if inc == 0 {
		inc = pl.Inc
	}
	lost := &DrainKeyLostError{Incarnation: inc}
	var detail *TenantKeyLostError
	if errors.As(tenantKeyLost(kr), &detail) {
		lost.KeyIDs = detail.KeyIDs
	}
	return keyChecked{}, lost
}

func drainKeyDropped(dr DropResult, err error) (keyChecked, error) {
	if err != nil {
		return keyChecked{}, err
	}
	return keyChecked{dropped: true, drop: dr}, nil
}

// drainPlanRefusal maps a drop-plan read the caller cannot go on from: 501 is the provisioner gate's answer (a
// sharded worker, or MySQL) → ErrDrainUnsupported{GateRefusals: 1}; 403 → ErrDrainForbidden. Any other read is nil.
// The key check's lost-key read and the refusal resolver both use it, so the two cannot read the same reply
// differently. inc is the incarnation the returned error reports.
func drainPlanRefusal(pl drainPlan, inc int64) error {
	switch pl.Status {
	case http.StatusNotImplemented:
		return &ErrDrainUnsupported{ErrDrainBlocked: ErrDrainBlocked{Incarnation: inc}, GateRefusals: 1}
	case http.StatusForbidden:
		return ErrDrainForbidden
	}
	return nil
}
