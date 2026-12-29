package backendkit

// RestoreSchedules: step 5-6 of the guarded drain's back-out (cleat#3552, design Q5, :1105-1115 and :2822-2876).
//
// It enables each schedule the drain disabled, through the guarded route only, carrying the incarnation the record is
// bound to, with every key it sends proven to resolve to that incarnation first. It never sends /enable, /disable or a
// plugin non-guarded write, on any path, a miss included.
//
// Identifiers here carry the prefix rs so that the S5 children, which share one package, cannot collide.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// RestoreSchedules enables, with the guarded route and carrying inc, each schedule in saved: the record's restoration
// list, which is the ONLY set it writes (it takes no other list). It sends one enable per entry, core and plugin, in
// order.
//
// Before its first write, and again for every key a 401 makes it reload, it proves the key resolves to inc by a probe
// (GET /api/keys, X-Cleat-Tenant-Incarnation). A key that resolves elsewhere is never used to write.
//
// Per reply, the entry is settled or the call stops:
//
//   - guarded 200 → Enabled; guarded 404 (the schedule was deleted since) → Missing, and a nil error if nothing else
//     is open.
//   - guarded 501 incarnation_lock_unavailable → Unproven, and the pass CONTINUES: one enable per saved entry, none
//     skipped because an earlier one answered 501 (design :2857-2858, which overrides :890's "stop" for restores).
//   - a reply without `guarded` (an older worker's 404, including a plugin-absent one), any other guarded status, or a
//     transport error → the entry is unsettled and the pass continues: an enable is idempotent.
//   - guarded 409 incarnation_moved, or a key that resolves to another incarnation → the pass stops, nothing more is
//     sent, and ONE drop-plan read decides: ErrTenantNotFound (the tenant is gone), ErrTenantReplaced (another
//     incarnation holds the id), ErrIncarnationConflict (the read still names inc), or *ErrDrainUnsupported{LegacyPlans}
//     (a legacy plan).
//   - guarded 403 incarnation_unauthenticated, or a key probe without the incarnation header → stops with
//     *ErrDrainUnsupported{LegacyPlans: 1}, no read.
//   - a definitive 401 (the key store still holds the key that was refused) → stops with *TenantKeyLostError, which
//     matches ErrTenantKeyLost, and is not retried. The drop-plan read that tells a lost key from a dropped tenant is
//     the caller's: BackOutDrain makes it.
//
// The error is nil only when every entry is Enabled or Missing. Otherwise it is, joined where both apply,
// *ErrDrainUnsupported{LockUnavailable: n} for n Unproven entries, and an error naming the count for entries that were
// unsettled. A caller decides from len(RestoreResult.Unproven) and errors.Is/errors.As, never from text. On a stop the
// result holds the entries settled before it; an entry not yet sent is in no list.
//
// Refused before any request, with ErrInvalidDrainOptions, when saved is non-empty and: inc is not positive, ks or
// base is nil, or ctx carries no deadline (the probe retries 5xx and timeouts until the context ends, as
// EnsureAndConfirm's does). An empty saved sends nothing and returns an empty result. A reference with an unknown
// Kind or an empty ID is not a refusal of the call: it is unsettled, sent nowhere, and the rest are restored, because
// refusing the whole call would keep every valid schedule disabled on every retry.
//
// The guarded drain is available on no deployment until D-I's coverage mechanism is enabled (cleat#3552).
func (p *Provisioner) RestoreSchedules(ctx context.Context, tenantID string, inc int64, ks KeyStore, base *Client, saved []ScheduleRef) (RestoreResult, error) {
	res, _, err := rsRestore(ctx, tenantID, inc, ks, base, saved, nil)
	return res, err
}

// rsRestore is RestoreSchedules' core, which BackOutDrain calls with the record's LastDrop so that the one drop-plan
// read after an incarnation_moved goes through droppedResult with it (design :2826-2827). The DropResult is
// droppedResult's, and is the zero value on every outcome that did not end in "dropped". It uses the real clock.
func rsRestore(ctx context.Context, tenantID string, inc int64, ks KeyStore, base *Client, saved []ScheduleRef, lastDrop *Authorization) (RestoreResult, DropResult, error) {
	return rsRestoreAt(ctx, drainRealClock{}, tenantID, inc, ks, base, saved, lastDrop)
}

// rsKey is a tenant client whose key was proven to resolve to the incarnation, with the record it was built from.
type rsKey struct {
	client *Client
	kr     KeyRecord
}

// rsValidate is the refusal made before any request. An empty saved is not an error: there is nothing to do.
func rsValidate(ctx context.Context, inc int64, ks KeyStore, base *Client, saved []ScheduleRef) error {
	if len(saved) == 0 {
		return nil
	}
	switch {
	case inc <= 0:
		return fmt.Errorf("%w: RestoreSchedules needs a positive incarnation, got %d", ErrInvalidDrainOptions, inc)
	case ks == nil || base == nil:
		return fmt.Errorf("%w: RestoreSchedules needs a key store and a base client", ErrInvalidDrainOptions)
	}
	if _, ok := ctx.Deadline(); !ok {
		return fmt.Errorf("%w: RestoreSchedules needs a context deadline", ErrInvalidDrainOptions)
	}
	return nil
}

// rsRefOK reports whether ref can be written at all: a known Kind and a non-empty ID.
func rsRefOK(ref ScheduleRef) bool {
	return (ref.Kind == ScheduleKindCore || ref.Kind == ScheduleKindPlugin) && ref.ID != ""
}

// rsMoved is the one place an "another incarnation" outcome is resolved: the single drop-plan read through child 1's
// resolver. A nil error from the resolver means the outcome is "dropped" with LastDrop resent, which a restore cannot
// treat as success, so it is ErrTenantNotFound, with the DropResult kept.
func rsMoved(ctx context.Context, clk drainClock, base *Client, id string, inc int64, lastDrop *Authorization) (DropResult, error) {
	dr, err := resolveIncarnationMoved(ctx, clk, base, id, DrainRecord{Incarnation: inc, LastDrop: lastDrop})
	if err == nil {
		err = ErrTenantNotFound
	}
	return dr, err
}

// rsProveKey loads the tenant's key, probes it, and returns a client only for a key that resolves to inc. It is
// drainKeyCheck's loop with different exits where the key is lost: here a lost key is *TenantKeyLostError with no
// drop-plan read, because RestoreSchedules' contract names that error and BackOutDrain makes the read.
func rsProveKey(ctx context.Context, clk drainClock, id string, inc int64, ks KeyStore, base *Client, lastDrop *Authorization) (rsKey, DropResult, error) {
	for ctx.Err() == nil {
		kr, err := ks.Load(ctx, id)
		if err != nil {
			return rsKey{}, DropResult{}, err
		}
		if kr.Current != nil && kr.Current.Recovery {
			return rsKey{}, DropResult{}, ErrRecoveryInProgress
		}
		if !usableKey(kr.Current) {
			return rsKey{}, DropResult{}, tenantKeyLost(kr)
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
				return rsKey{}, DropResult{}, rerr
			}
			if restart {
				continue
			}
			return rsKey{}, DropResult{}, tenantKeyLost(kr)
		}
		if err != nil {
			return rsKey{}, DropResult{}, err
		}
		ik := drainParseIncarnation(header.Get(drainIncarnationHeader))
		if ik == 0 {
			return rsKey{}, DropResult{}, refusalStop(refusalUnauthenticated, inc)
		}
		if ik != inc {
			dr, err := rsMoved(ctx, clk, base, id, inc, lastDrop)
			return rsKey{}, dr, err
		}
		return rsKey{client: client, kr: kr}, DropResult{}, nil
	}
	return rsKey{}, DropResult{}, ctx.Err()
}

// rsRestoreAt is rsRestore with the clock droppedResult's resend loop sleeps on.
func rsRestoreAt(ctx context.Context, clk drainClock, id string, inc int64, ks KeyStore, base *Client, saved []ScheduleRef, lastDrop *Authorization) (RestoreResult, DropResult, error) {
	var res RestoreResult
	if err := rsValidate(ctx, inc, ks, base, saved); err != nil {
		return res, DropResult{}, err
	}
	if len(saved) == 0 {
		return res, DropResult{}, nil
	}
	key, dr, err := rsProveKey(ctx, clk, id, inc, ks, base, lastDrop)
	if err != nil {
		return res, dr, err
	}
	unsettled := 0
	for i := 0; i < len(saved); {
		ref := saved[i]
		if !rsRefOK(ref) {
			unsettled++
			i++
			continue
		}
		reply, err := key.client.SetScheduleEnabledGuarded(ctx, ref, true, inc)
		if err != nil {
			if ctx.Err() != nil {
				return res, DropResult{}, ctx.Err()
			}
			unsettled++
			i++
			continue
		}
		if reply.Status == http.StatusUnauthorized {
			restart, rerr := reloadAfterUnauthorized(ctx, ks, id, key.kr)
			if rerr != nil {
				return res, DropResult{}, rerr
			}
			if !restart {
				return res, DropResult{}, tenantKeyLost(key.kr)
			}
			// A different key is not yet a proven one: probe it, then send the SAME entry again.
			if key, dr, err = rsProveKey(ctx, clk, id, inc, ks, base, lastDrop); err != nil {
				return res, dr, err
			}
			continue
		}
		switch guardedRefusal(reply) {
		case refusalMoved:
			dr, err := rsMoved(ctx, clk, base, id, inc, lastDrop)
			return res, dr, err
		case refusalUnauthenticated:
			return res, DropResult{}, refusalStop(refusalUnauthenticated, inc)
		case refusalLockUnavailable:
			res.Unproven = append(res.Unproven, ref)
		default:
			switch {
			case reply.Guarded && reply.Status == http.StatusOK:
				res.Enabled = append(res.Enabled, ref)
			case reply.Guarded && reply.Status == http.StatusNotFound:
				res.Missing = append(res.Missing, ref)
			default:
				// A reply without `guarded` (an older worker's 404, a plugin-absent one included), or a guarded
				// status this table does not name: nothing is known to have been written.
				unsettled++
			}
		}
		i++
	}
	return res, DropResult{}, rsOutcome(inc, res, unsettled)
}

// rsOutcome is the error after a full pass: nil only when every entry is Enabled or Missing.
func rsOutcome(inc int64, res RestoreResult, unsettled int) error {
	var errs []error
	if n := len(res.Unproven); n > 0 {
		errs = append(errs, &ErrDrainUnsupported{ErrDrainBlocked: ErrDrainBlocked{Incarnation: inc}, LockUnavailable: n})
	}
	if unsettled > 0 {
		errs = append(errs, fmt.Errorf("backendkit: %d schedule(s) not restored: no guarded reply settled them", unsettled))
	}
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	}
	return errors.Join(errs...)
}
