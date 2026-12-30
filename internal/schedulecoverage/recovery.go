package schedulecoverage

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"
)

// The recovery barrier is two calls so that the fence comes BEFORE the platform operation
// (rollback, restore, failover, in-place recovery): PrepareRecovery quiesces and fences the
// lineage, the operator performs the operation, and Recover reconciles the result against
// the ledger and reopens the lineage as inactive. Reopening is then a fresh Activate under
// ids that were never issued: Recover issues none.
//
// Every read, withdraw and mark write for lineage L goes through L's OWN connections (the
// database under recovery), with the row's engine_lineage_id as a parameter. An ancestor's
// connections are never used and an ancestor's incarnation is never fenced: it may be live
// on its own database.

func (c *Controller) recoverCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return c.bounded(ctx, c.recoverTimeout())
}

// quiesce is steps 1-3 of PrepareRecovery, shared with Recover(controller). The caller
// holds the operation lock. On a nil return the lineage is unreconciled, its row withdrawn,
// its generation (if any) revoked and fenced.
func (c *Controller) quiesce(ctx context.Context, pub PermitPublisher, rd EvidenceReader, lineage uuid.UUID, kind string) error {
	lc := c.lc
	// 1. Close admission before any I/O, and journal an open generation as revoking.
	lc.closeAdmission(lineage, StateUnreconciled, GenerationRecord{})
	h := lc.j.History(lineage)
	g, open := h.Open()
	if open && g.State != GenRevoking {
		if err := c.journal(Event{Type: EventGenerationRevoking, Lineage: lineage.String(), Generation: g.Generation.String()}); err != nil {
			return err
		}
	}
	// The incarnation the journal names. The fence needs nothing else to start, so it does
	// not wait on the database: every early return below that follows an evidence failure
	// still fences it (idempotently), and a fence that fails then is not reported over the
	// evidence error, which is the one the retry must clear.
	set := []uuid.UUID{uuid.Nil}
	if latest, ok := h.Latest(); ok {
		set[0] = latest.Incarnation
	}
	fenceAll := func(ctx context.Context) error {
		for _, inc := range set {
			if err := c.fenceIncarnation(ctx, lineage, inc, kind); err != nil {
				return err
			}
		}
		return nil
	}
	// The recovery context may be the thing that ran out, so the fallback fence gets its own.
	fenceAfterEvidenceFailure := func() { _ = fenceAll(context.WithoutCancel(ctx)) }
	// 2. Read the state row BEFORE withdrawing anything: a row the journal never issued is
	// the only trace of a rolled-back ledger, and deleting it first would erase it.
	rctx, cancel := context.WithTimeout(ctx, c.markTimeout())
	rows, err := rd.Permits(rctx)
	cancel()
	if err != nil {
		fenceAfterEvidenceFailure()
		return evidenceErr(err)
	}
	var row *PermitRow
	for i := range rows {
		if rows[i].Deployment == lc.cfg.Deployment && rows[i].Lineage == lineage {
			row = &rows[i]
		}
	}
	if row != nil && row.Incarnation != set[0] {
		set = append(set, row.Incarnation)
	}
	if row != nil && !h.Explains(row.Deployment, row.Incarnation, row.Generation) {
		if err := fenceAll(ctx); err != nil {
			return err
		}
		return ErrLostHistory
	}
	// 3. Withdraw, fence, journal.
	if row != nil {
		wctx, cancel := context.WithTimeout(ctx, c.markTimeout())
		err := pub.Withdraw(wctx, lc.cfg.Deployment, lineage)
		cancel()
		if err != nil {
			fenceAfterEvidenceFailure()
			return evidenceErr(err)
		}
	}
	if err := fenceAll(ctx); err != nil {
		return err
	}
	if g, open := lc.j.History(lineage).Open(); open {
		return c.journal(Event{Type: EventGenerationRevoked, Lineage: lineage.String(), Generation: g.Generation.String()})
	}
	return nil
}

// PrepareRecovery runs before the platform operation of the given kind (rollback, restore,
// failover or in_place; controller recovery is Recover alone). It closes admission, aborts
// admitted actions, withdraws the lineage's permit row, fences the old binding and journals
// the recovery as pending. Until Recover(kind) succeeds the lineage stays unreconciled, so
// a restored copy of an old positive row matches no permit the controller holds. A failure
// leaves the lineage unreconciled (and revoking in the journal): retry.
func (c *Controller) PrepareRecovery(ctx context.Context, lineage uuid.UUID, kind string) error {
	if !isPreparedKind(kind) {
		return ErrInvalidKind
	}
	pub, rd, err := c.deps(lineage)
	if err != nil {
		return err
	}
	if err := c.acquire(ctx); err != nil {
		return err
	}
	defer c.releaseOp()
	if p := c.lc.j.History(lineage).Pending; p != "" && p != kind {
		return fmt.Errorf("%w: a %s recovery is pending", ErrRecoveryPending, p)
	}
	rctx, cancel := c.recoverCtx(ctx)
	defer cancel()
	if err := c.quiesce(rctx, pub, rd, lineage, kind); err != nil {
		c.lc.note(lineage, "prepare "+kind+": "+err.Error())
		return err
	}
	if err := c.journal(Event{Type: EventRecoveryPrepared, Lineage: lineage.String(), Kind: kind}); err != nil {
		return err
	}
	c.lc.note(lineage, "prepare "+kind+": ok")
	return nil
}

// Recover finishes a recovery. For rollback, restore, failover and in_place it requires a
// prior PrepareRecovery of the same kind. For controller (the controller's own state rolled
// back, or simply restarted) there is no operation to precede it, so it quiesces itself,
// and it refuses while a prepared recovery is pending: finishing that one is Recover(kind).
//
// It reads every state and mark row from the lineage's database, withdraws the permit rows
// the journal explains, refuses evidence the journal cannot account for, replays every mark
// the journal records for the lineage and its ancestors that the database lacks (under the
// recorded event ids, idempotently), and only then journals the lineage reconciled. A
// refusal leaves it unreconciled.
func (c *Controller) Recover(ctx context.Context, lineage uuid.UUID, kind string) error {
	if kind != RecoveryController && !isPreparedKind(kind) {
		return ErrInvalidKind
	}
	pub, rd, err := c.deps(lineage)
	if err != nil {
		return err
	}
	w, ok := c.writers[lineage]
	if !ok {
		return ErrNotConfigured
	}
	if err := c.acquire(ctx); err != nil {
		return err
	}
	defer c.releaseOp()
	lc := c.lc
	pending := lc.j.History(lineage).Pending
	if kind == RecoveryController {
		if pending != "" {
			return fmt.Errorf("%w: a %s recovery is pending; finish it with Recover(%s)", ErrRecoveryPending, pending, pending)
		}
	} else if pending != kind {
		return ErrNotPrepared
	}
	rctx, cancel := c.recoverCtx(ctx)
	defer cancel()
	err = c.recover(rctx, pub, rd, w, lineage, kind)
	if err != nil && errors.Is(rctx.Err(), context.DeadlineExceeded) &&
		(errors.Is(err, ErrEvidenceUnavailable) || errors.Is(err, ErrFenceUnavailable) || errors.Is(err, ErrHistoryUnrecoverable)) {
		err = fmt.Errorf("%w: the recovery ran out of time; retry", ErrHistoryUnrecoverable)
	}
	if err != nil {
		lc.note(lineage, "recover "+kind+": "+err.Error())
		return err
	}
	lc.setState(lineage, StateInactive, GenerationRecord{}, "recover "+kind+": ok")
	return nil
}

func (c *Controller) recover(ctx context.Context, pub PermitPublisher, rd EvidenceReader, w MarkWriter, lineage uuid.UUID, kind string) error {
	lc := c.lc
	if kind == RecoveryController {
		if err := c.quiesce(ctx, pub, rd, lineage, kind); err != nil {
			return err
		}
	} else {
		lc.closeAdmission(lineage, StateUnreconciled, GenerationRecord{})
	}
	// 2. Read every state and mark row.
	rctx, cancel := context.WithTimeout(ctx, c.markTimeout())
	permits, err := rd.Permits(rctx)
	cancel()
	if err != nil {
		return evidenceErr(err)
	}
	rctx, cancel = context.WithTimeout(ctx, c.markTimeout())
	marks, err := rd.Marks(rctx)
	cancel()
	if err != nil {
		return evidenceErr(err)
	}
	family := append([]uuid.UUID{lineage}, c.reg.AncestorsOf(lineage)...)
	hist := map[uuid.UUID]LineageHistory{}
	for _, f := range family {
		hist[f] = lc.j.History(f)
	}
	inFamily := func(id uuid.UUID) bool { _, ok := hist[id]; return ok }

	// 3. Withdraw the rows the journal explains; remember what it does not.
	var unknownAncestry, lostHistory bool
	var unexplainedOwn []PermitRow
	for _, r := range permits {
		switch {
		case r.Deployment != lc.cfg.Deployment || !inFamily(r.Lineage):
			unknownAncestry = true
		case hist[r.Lineage].Explains(r.Deployment, r.Incarnation, r.Generation):
			wctx, cancel := context.WithTimeout(ctx, c.markTimeout())
			err := pub.Withdraw(wctx, r.Deployment, r.Lineage)
			cancel()
			if err != nil {
				return evidenceErr(err)
			}
			if r.Lineage == lineage {
				// The restored copy of this lineage's own binding. An ancestor's is never fenced.
				if err := c.fence(ctx, Binding{Deployment: r.Deployment, Lineage: lineage, Incarnation: r.Incarnation}, kind); err != nil {
					return err
				}
			}
		default:
			lostHistory = true
			if r.Lineage == lineage {
				unexplainedOwn = append(unexplainedOwn, r)
			}
		}
	}
	for _, m := range marks {
		if !inFamily(m.Lineage) {
			unknownAncestry = true
			continue
		}
		known := false
		for _, f := range family {
			if _, ok := hist[f].Marks[m.Event]; ok {
				known = true
			}
		}
		if !known {
			lostHistory = true
		}
	}
	// 4. Refuse, in order.
	if unknownAncestry {
		return ErrUnknownAncestry
	}
	if lostHistory {
		for _, r := range unexplainedOwn {
			if err := c.fence(ctx, Binding{Deployment: r.Deployment, Lineage: lineage, Incarnation: r.Incarnation}, kind); err != nil {
				return err
			}
		}
		return ErrLostHistory
	}
	// 5. Replay every mark the family's history records that the database lacks.
	have := map[uuid.UUID]bool{}
	for _, m := range marks {
		if m.Lineage == lineage {
			have[m.Event] = true
		}
	}
	want := map[uuid.UUID]Evidence{}
	for _, f := range family {
		for e, ev := range hist[f].Marks {
			want[e] = ev
		}
	}
	events := make([]uuid.UUID, 0, len(want))
	for e := range want {
		events = append(events, e)
	}
	sort.Slice(events, func(i, j int) bool { return events[i].String() < events[j].String() })
	for _, e := range events {
		if have[e] {
			continue
		}
		mctx, cancel := context.WithTimeout(ctx, c.markTimeout())
		err := w.RecordMark(mctx, lineage, e, want[e])
		cancel()
		if err != nil {
			return fmt.Errorf("%w: a mark could not be replayed", ErrHistoryUnrecoverable)
		}
		if err := c.journal(Event{Type: EventMarkCommitted, Lineage: lineage.String(), EventID: e.String()}); err != nil {
			return fmt.Errorf("%w: a replayed mark could not be journaled", ErrHistoryUnrecoverable)
		}
	}
	rctx, cancel = context.WithTimeout(ctx, c.markTimeout())
	marks, err = rd.Marks(rctx)
	cancel()
	if err != nil {
		return fmt.Errorf("%w: the replayed marks could not be read back", ErrHistoryUnrecoverable)
	}
	have = map[uuid.UUID]bool{}
	for _, m := range marks {
		if m.Lineage == lineage {
			have[m.Event] = true
		}
	}
	for _, e := range events {
		if !have[e] {
			return fmt.Errorf("%w: a replayed mark is not visible to the runtime login", ErrHistoryUnrecoverable)
		}
	}
	// 6. Reconciled.
	return c.journal(Event{Type: EventLineageReconciled, Lineage: lineage.String(), Kind: kind})
}
