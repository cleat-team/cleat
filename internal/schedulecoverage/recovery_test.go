package schedulecoverage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestARestoredPermitIsUnusableAndALostMarkIsReplayed(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	g1 := f.activate(f.A)
	old, _ := f.ctl.Admit(f.A)
	resp := f.enrollShards("a")
	if resp.Status != StatusCommitted {
		t.Fatalf("%+v", resp)
	}
	event := uuid.MustParse(resp.EventID)
	// The operator restores a backup taken before the enrollment: it holds G1's row and no mark.
	if err := f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryRestore); err != nil {
		t.Fatal(err)
	}
	wantErr(t, f.ctl.Redeem(old), ErrStaleGeneration)
	f.db[f.A].restore(dbSnapshot{permits: []PermitRow{g1}, marks: map[MarkRow]Evidence{}})
	if err := f.ctl.Recover(f.ctx(), f.A, RecoveryRestore); err != nil {
		t.Fatal(err)
	}
	if len(f.db[f.A].rows()) != 0 || !f.db[f.A].has(f.A, event) {
		t.Fatalf("rows=%v mark replayed=%v", f.db[f.A].rows(), f.db[f.A].has(f.A, event))
	}
	_, err := f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrLineageMarked)
	if _, err := f.ctl.Admit(f.A); err == nil {
		t.Fatal("admitted on a marked lineage")
	}
}

func TestAClonesLineageInheritsTheMarksOfItsAncestor(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	resp := f.enrollShards("a")
	if resp.Status != StatusCommitted {
		t.Fatalf("%+v", resp)
	}
	event := uuid.MustParse(resp.EventID)
	// A also holds a live permit of its own, which a clone must never withdraw or fence.
	ga := Permit{Deployment: f.deployment, Lineage: f.A, Incarnation: uuid.New(), Generation: uuid.New()}
	if err := f.db[f.A].Publish(f.ctx(), ga); err != nil {
		t.Fatal(err)
	}
	// The clone's database carries a copy of A's rows, or none.
	for _, copyRows := range []bool{true, false} {
		if err := f.ctl.PrepareRecovery(f.ctx(), f.C, RecoveryRestore); err != nil {
			t.Fatal(err)
		}
		f.db[f.C].restore(dbSnapshot{marks: map[MarkRow]Evidence{}})
		if copyRows {
			f.db[f.C].marks[MarkRow{f.A, event}] = Evidence{}
		}
		fences := f.fencer.count()
		if err := f.ctl.Recover(f.ctx(), f.C, RecoveryRestore); err != nil {
			t.Fatalf("copyRows=%v: %v", copyRows, err)
		}
		if !f.db[f.C].has(f.C, event) {
			t.Fatalf("copyRows=%v: the clone's own lineage lacks the inherited mark", copyRows)
		}
		if f.fencer.named(ga.Incarnation) != 0 || f.fencer.count() != fences {
			t.Fatal("an ancestor's incarnation was fenced")
		}
		if len(f.db[f.A].rows()) != 1 {
			t.Fatal("the ancestor's live permit was touched")
		}
		_, err := f.ctl.Activate(f.ctx(), f.C)
		wantErr(t, err, ErrLineageMarked)
	}
}

func TestUnknownAncestryOrLostHistoryStaysInactive(t *testing.T) {
	f := newLC(t)
	_, err := f.ctl.Activate(f.ctx(), uuid.New())
	wantErr(t, err, ErrUnknownLineage)
	wantErr(t, f.ctl.Recover(f.ctx(), uuid.New(), RecoveryController), ErrUnknownLineage)

	// (b) a mark for a lineage outside this one and its declared ancestors.
	f.db[f.B].marks[MarkRow{f.A, uuid.New()}] = Evidence{} // A is not B's ancestor
	wantErr(t, f.ctl.Recover(f.ctx(), f.B, RecoveryController), ErrUnknownAncestry)
	_, err = f.ctl.Activate(f.ctx(), f.B)
	wantErr(t, err, ErrNotReconciled)

	// (c) an empty journal against an earlier mark: the journal is the thing that is wrong.
	g := newLC(t)
	g.db[g.A].marks[MarkRow{g.A, uuid.New()}] = Evidence{}
	wantErr(t, g.ctl.Recover(g.ctx(), g.A, RecoveryController), ErrLostHistory)
	_, err = g.ctl.Activate(g.ctx(), g.A)
	wantErr(t, err, ErrNotReconciled)

	// (d) a mark that cannot be replayed.
	h := newLC(t)
	h.recoverController(h.A)
	h.enrollShards("a")
	h.db[h.A].marks = map[MarkRow]Evidence{}
	h.db[h.A].writeErr = os_ErrPermission
	wantErr(t, h.ctl.Recover(h.ctx(), h.A, RecoveryController), ErrHistoryUnrecoverable)
	_, err = h.ctl.Activate(h.ctx(), h.A)
	wantErr(t, err, ErrNotReconciled)
}

var os_ErrPermission = os.ErrPermission

func TestAControllerRollbackStaysInactiveUntilReissued(t *testing.T) {
	// (a) the row alone: the rolled-back ledger never heard of the generation that is live.
	f := newLC(t)
	f.recoverController(f.A)
	t0 := append([]byte(nil), journalLines(t, f.dir)...)
	g1 := f.activate(f.A)
	if err := os.WriteFile(filepath.Join(f.dir, LedgerFileName), t0, 0o600); err != nil {
		t.Fatal(err)
	}
	f.open()
	err := f.ctl.Recover(f.ctx(), f.A, RecoveryController)
	wantErr(t, err, ErrLostHistory)
	if f.fencer.named(g1.Incarnation) == 0 {
		t.Fatal("the unexplained row's incarnation was not fenced")
	}
	if len(f.db[f.A].rows()) != 1 {
		t.Fatal("the row the journal cannot explain was withdrawn: it is the only evidence of the rollback")
	}
	_, err = f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrNotReconciled)

	// (b) a generation and a mark, both lost with the rolled-back ledger.
	g := newLC(t)
	g.recoverController(g.B)
	g.recoverController(g.A)
	snap := append([]byte(nil), journalLines(t, g.dir)...)
	g.activate(g.A)
	if err := os.WriteFile(filepath.Join(g.dir, LedgerFileName), snap, 0o600); err != nil {
		t.Fatal(err)
	}
	g.db[g.A].marks[MarkRow{g.A, uuid.New()}] = Evidence{}
	g.open()
	wantErr(t, g.ctl.Recover(g.ctx(), g.A, RecoveryController), ErrLostHistory)

	// Control: nothing was written after the copy, so recovering from it is the same as a restart.
	h := newLC(t)
	h.recoverController(h.A)
	p1 := h.activate(h.A)
	h.open()
	h.recoverController(h.A)
	if p2 := h.activate(h.A); p2.Incarnation == p1.Incarnation || p2.Generation == p1.Generation {
		t.Fatal("ids were reused")
	}
}

func TestRecoveryIssuesFreshNonReusedIds(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	seen := map[uuid.UUID]bool{}
	take := func(p Permit) {
		t.Helper()
		for _, id := range []uuid.UUID{p.Incarnation, p.Generation} {
			if seen[id] || !f.ledger.Issued(id) {
				t.Fatalf("id %s reused or not in the journal", id)
			}
			seen[id] = true
		}
	}
	take(f.activate(f.A))
	for _, kind := range []string{RecoveryRollback, RecoveryRestore, RecoveryFailover, RecoveryInPlace} {
		if err := f.ctl.PrepareRecovery(f.ctx(), f.A, kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if err := f.ctl.Recover(f.ctx(), f.A, kind); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		take(f.activate(f.A))
	}
	f.open()
	f.recoverController(f.A)
	take(f.activate(f.A))
}
