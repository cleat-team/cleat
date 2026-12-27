package schedulecoverage

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

// The journal names the incarnation to fence, so a database the controller cannot reach must
// not leave the old binding open.

func TestAReadFailureInPrepareStillFencesTheJournalsIncarnation(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	p := f.activate(f.A)
	f.db[f.A].readErr = errors.New("connection refused")
	err := f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryFailover)
	wantErr(t, err, ErrEvidenceUnavailable)
	if n := f.fencer.named(p.Incarnation); n == 0 {
		t.Fatal("the old incarnation was not fenced although the journal names it")
	}
	if f.state(f.A) != StateUnreconciled {
		t.Fatalf("state %s", f.state(f.A))
	}
	// The retry, with the database back, completes.
	f.db[f.A].readErr = nil
	if err := f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryFailover); err != nil {
		t.Fatalf("the retry: %v", err)
	}
}

func TestAWithdrawFailureInPrepareStillFencesTheJournalsIncarnation(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	p := f.activate(f.A)
	f.db[f.A].withdrawErr = errors.New("connection refused")
	err := f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryRestore)
	wantErr(t, err, ErrEvidenceUnavailable)
	if n := f.fencer.named(p.Incarnation); n == 0 {
		t.Fatal("the old incarnation was not fenced although the journal names it")
	}
}

func TestAFailedFenceDoesNotMaskTheEvidenceErrorInPrepare(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	f.activate(f.A)
	f.db[f.A].readErr = errors.New("connection refused")
	f.fencer.setErr(errors.New("host unreachable"))
	wantErr(t, f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryFailover), ErrEvidenceUnavailable)
}

func TestAWithdrawFailureInRevokeStillFencesAndRetries(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	p := f.activate(f.A)
	f.db[f.A].withdrawErr = errors.New("connection refused")
	if err := f.ctl.BeginRevoke(f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	wantErr(t, f.ctl.FinishRevoke(f.ctx(), f.ctx(), f.A), ErrEvidenceUnavailable)
	if n := f.fencer.named(p.Incarnation); n == 0 {
		t.Fatal("the old incarnation was not fenced although the journal names it")
	}
	if f.state(f.A) != StateRevoking {
		t.Fatalf("state %s", f.state(f.A))
	}
	f.db[f.A].withdrawErr = nil
	if err := f.ctl.CompleteRevoke(f.ctx(), f.A); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if len(f.db[f.A].rows()) != 0 || f.state(f.A) != StateInactive {
		t.Fatalf("rows=%v state=%s", f.db[f.A].rows(), f.state(f.A))
	}
}

// lmuProbe reports a History read made while lmu is free. Admit and Redeem decide on the
// lineage state and the journal's mark set together, so the read has to be inside the
// critical section that checks the state.
type lmuProbe struct {
	Journal
	lc       *lifecycle
	watching atomic.Bool
	free     atomic.Int32
}

func (p *lmuProbe) History(l uuid.UUID) LineageHistory {
	if p.watching.Load() {
		if p.lc.lmu.TryLock() {
			p.lc.lmu.Unlock()
			p.free.Add(1)
		}
	}
	return p.Journal.History(l)
}

func TestAdmitAndRedeemReadTheMarkSetUnderTheStateLock(t *testing.T) {
	f := newLC(t)
	probe := &lmuProbe{Journal: f.ledger}
	f.build(probe)
	probe.lc = f.ctl.lc
	f.recoverController(f.A)
	f.activate(f.A)
	probe.watching.Store(true)
	adm, err := f.ctl.Admit(f.A)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ctl.Redeem(adm); err != nil {
		t.Fatal(err)
	}
	probe.watching.Store(false)
	if n := probe.free.Load(); n != 0 {
		t.Fatalf("%d journal read(s) made outside lmu", n)
	}
}
