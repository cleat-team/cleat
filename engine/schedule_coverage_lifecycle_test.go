package engine_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sc "github.com/cleat-team/cleat/internal/schedulecoverage"
	"github.com/google/uuid"
)

// The generation lifecycle and the recovery barrier of the reference controller against
// real engine databases, on both dialects, through the restricted logins: the publisher
// writes permits, a runtime-role login reads (the controller's reader AND these tests'
// observations), the mark writer marks. The owner only stages what a restore would bring
// back. A restore is MODELLED by staging rows into another database; no backup was taken
// or restored, and session termination is a fake Fencer (cleat#5142 task 4, UNMEASURED).

type lcFence struct {
	b    sc.Binding
	kind string
}

// lcFencer records every fence in order, and can fail.
type lcFencer struct {
	mu    sync.Mutex
	calls []lcFence
	err   error
}

func (f *lcFencer) Fence(_ context.Context, b sc.Binding, kind string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, lcFence{b, kind})
	return f.err
}

func (f *lcFencer) setErr(err error) { f.mu.Lock(); f.err = err; f.mu.Unlock() }
func (f *lcFencer) count() int       { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }
func (f *lcFencer) named(inc uuid.UUID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.b.Incarnation == inc {
			n++
		}
	}
	return n
}

// lcEngine is a controller over n engine databases; serving says which database a lineage's
// logins point at, and a restart rebuilds the controller over the SAME ledger file.
type lcEngine struct {
	t          *testing.T
	d          enrollDialect
	deployment uuid.UUID
	dbs        []*enrollDB
	lineages   []uuid.UUID
	ancestors  map[uuid.UUID][]uuid.UUID
	serving    map[uuid.UUID]*enrollDB
	dir        string
	ledger     *sc.FileLedger
	ctl        *sc.Controller
	fencer     *lcFencer
	observed   chan int
}

func newLCEngine(t *testing.T, d enrollDialect, n int) *lcEngine {
	t.Helper()
	h := &lcEngine{t: t, d: d, deployment: uuid.New(), ancestors: map[uuid.UUID][]uuid.UUID{}, serving: map[uuid.UUID]*enrollDB{},
		dir: t.TempDir(), fencer: &lcFencer{}, observed: make(chan int, 8)}
	for i := 0; i < n; i++ {
		e := newEnrollDB(t, d, fmt.Sprintf("l%d", i))
		h.dbs = append(h.dbs, e)
		h.lineages = append(h.lineages, e.lineage)
		h.serving[e.lineage] = e
	}
	return h
}

// start (re)opens the ledger and builds a fresh controller: a restart, which the
// controller cannot tell from a rollback.
func (h *lcEngine) start() {
	h.t.Helper()
	if h.ledger != nil {
		h.ledger.Close()
	}
	var engines []string
	for i, e := range h.dbs {
		anc := ""
		if a := h.ancestors[e.lineage]; len(a) > 0 {
			var q []string
			for _, id := range a {
				q = append(q, fmt.Sprintf("%q", id))
			}
			anc = `, "ancestor_lineage_ids": [` + strings.Join(q, ",") + `]`
		}
		engines = append(engines, fmt.Sprintf(`{"aliases": ["l%d"], "lineage_id": %q, "destination_id": %q, "dialect": %q, "mark_writer_dsn_env": "UNUSED"%s}`,
			i, e.lineage, e.dest, h.d.scDialect, anc))
	}
	path := filepath.Join(h.t.TempDir(), "registry.json")
	body := fmt.Sprintf(`{"deployment_id": %q, "engine_targets": [%s]}`, h.deployment, strings.Join(engines, ","))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		h.t.Fatal(err)
	}
	reg, err := sc.LoadRegistry(path)
	if err != nil {
		h.t.Fatal(err)
	}
	ledger, err := sc.OpenFileLedger(h.dir)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { ledger.Close() })
	h.ledger = ledger
	writers := map[uuid.UUID]sc.MarkWriter{}
	pubs := map[uuid.UUID]sc.PermitPublisher{}
	readers := map[uuid.UUID]sc.EvidenceReader{}
	for _, l := range h.lineages {
		db := h.serving[l]
		writers[l] = sc.SQLMarkWriter{DB: db.f.writer, Dialect: h.d.scDialect}
		pubs[l] = sc.SQLPermitPublisher{DB: db.f.publisher, Dialect: h.d.scDialect}
		readers[l] = sc.SQLEvidenceReader{DB: db.f.runtime, Dialect: h.d.scDialect}
	}
	h.ctl = sc.NewController(reg, ledger, writers)
	h.ctl.MarkTimeout = 20 * time.Second // SQL Server runs emulated on arm64 hosts
	if err := h.ctl.EnableLifecycle(sc.LifecycleConfig{Deployment: h.deployment, Publishers: pubs, Readers: readers, Fencer: h.fencer,
		DrainObserver: func(_ uuid.UUID, n int) { h.observed <- n }}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *lcEngine) ctx() context.Context {
	c, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	h.t.Cleanup(cancel)
	return c
}

func (h *lcEngine) must(err error, what string) {
	h.t.Helper()
	if err != nil {
		h.t.Fatalf("%s: %v", what, err)
	}
}

func (h *lcEngine) wantErr(err, want error, what string) {
	h.t.Helper()
	if !errors.Is(err, want) {
		h.t.Fatalf("%s: got %v, want %v", what, err, want)
	}
}

func (h *lcEngine) recoverController(l uuid.UUID) {
	h.t.Helper()
	h.must(h.ctl.Recover(h.ctx(), l, sc.RecoveryController), "Recover(controller)")
}

func (h *lcEngine) activate(l uuid.UUID) sc.Permit {
	h.t.Helper()
	p, err := h.ctl.Activate(h.ctx(), l)
	h.must(err, "Activate")
	return p
}

func (h *lcEngine) revoke(l uuid.UUID) {
	h.t.Helper()
	h.must(h.ctl.BeginRevoke(h.ctx(), l), "BeginRevoke")
	h.must(h.ctl.FinishRevoke(h.ctx(), h.ctx(), l), "FinishRevoke")
}

func (h *lcEngine) enroll(aliases ...string) sc.EnrollResponse {
	h.t.Helper()
	resp, err := h.ctl.Enroll(h.ctx(), sc.EnrollRequest{EnrollmentID: uuid.NewString(), Kind: sc.KindShards, WorkerID: "w", Hostname: "h", EngineAliases: aliases, Sharded: true})
	h.must(err, "Enroll")
	return resp
}

// restart replays the controller over the same ledger file; to model a rolled-back ledger
// the file is replaced first.
func (h *lcEngine) restoreLedger(data []byte) {
	h.t.Helper()
	h.ledger.Close()
	if err := os.WriteFile(filepath.Join(h.dir, sc.LedgerFileName), data, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *lcEngine) ledgerBytes() []byte {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.dir, sc.LedgerFileName))
	if err != nil {
		h.t.Fatal(err)
	}
	return b
}

func permitArgs(p sc.Permit) []any {
	return []any{p.Deployment.String(), p.Lineage.String(), p.Incarnation.String(), p.Generation.String()}
}

// stateRows is how many rows the RUNTIME login sees for the lineage in this database.
func stateRows(t *testing.T, e *enrollDB, lineage uuid.UUID) int {
	t.Helper()
	var n int
	if err := e.f.runtime.QueryRow(e.f.query(`SELECT COUNT(*) FROM admin.schedule_coverage_state WHERE engine_lineage_id = $1`), lineage.String()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func marksFor(t *testing.T, e *enrollDB, lineage uuid.UUID, event string) int {
	t.Helper()
	var n int
	if err := e.f.runtime.QueryRow(e.f.query(`SELECT COUNT(*) FROM admin.schedule_coverage_marks WHERE engine_lineage_id = $1 AND event_id = $2`),
		lineage.String(), event).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// stage inserts a permit row the way a restore would bring it back: through the owner,
// which is the only principal besides the publisher that can write the state table.
func stage(t *testing.T, e *enrollDB, p sc.Permit) {
	t.Helper()
	coverageExec(t, e.f.owner, e.f.query(coverageStateInsert), permitArgs(p)...)
}

// stageMark writes a mark into a database the way the mark routine would (a restored or
// cloned copy that carries it).
func stageMark(t *testing.T, e *enrollDB, d enrollDialect, lineage uuid.UUID, event string, ev sc.Evidence) {
	t.Helper()
	if err := (sc.SQLMarkWriter{DB: e.f.writer, Dialect: d.scDialect}).RecordMark(t.Context(), lineage, uuid.MustParse(event), ev); err != nil {
		t.Fatal(err)
	}
}

func TestRestoredProofCannotMark(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 2)
		a, b := h.dbs[0], h.dbs[1]
		l := h.lineages[0]
		h.start()
		h.recoverController(l)
		g1 := h.activate(l)
		a.f.eligible(t, true, permitArgs(g1))
		tok, err := h.ctl.Admit(l)
		h.must(err, "Admit")

		fences := h.fencer.count()
		h.must(h.ctl.PrepareRecovery(h.ctx(), l, sc.RecoveryRestore), "PrepareRecovery(restore)")
		if h.fencer.count() != fences+1 || h.fencer.named(g1.Incarnation) != 1 {
			t.Fatalf("prepare fenced %d times, G1's incarnation %d", h.fencer.count()-fences, h.fencer.named(g1.Incarnation))
		}
		if stateRows(t, a, l) != 0 {
			t.Fatal("the old database still holds the permit row after the prepare")
		}
		h.wantErr(h.ctl.Redeem(tok), sc.ErrStaleGeneration, "Redeem of the pre-restore admission")

		// While the lineage is unreconciled it is marked in the OLD database.
		resp := h.enroll("l0")
		if resp.Status != sc.StatusCommitted {
			t.Fatalf("%+v", resp)
		}
		// The restored database carries only the old positive row: positive at the database
		// alone, and nothing else about the lineage.
		stage(t, b, g1)
		b.f.eligible(t, true, permitArgs(g1))
		h.serving[l] = b
		h.start()
		_, err = h.ctl.Admit(l)
		h.wantErr(err, sc.ErrNotReconciled, "Admit after the restart")
		_, err = h.ctl.Activate(h.ctx(), l)
		h.wantErr(err, sc.ErrNotReconciled, "Activate before Recover")

		h.must(h.ctl.Recover(h.ctx(), l, sc.RecoveryRestore), "Recover(restore)")
		if stateRows(t, b, l) != 0 {
			t.Fatal("the restored permit row survived the recovery")
		}
		if marksFor(t, b, l, resp.EventID) != 1 {
			t.Fatal("the mark the restored database lacked was not replayed where the runtime login can see it")
		}
		_, err = h.ctl.Activate(h.ctx(), l)
		h.wantErr(err, sc.ErrLineageMarked, "Activate on the restored, marked lineage")
		b.f.eligible(t, false, permitArgs(g1))
		_, err = h.ctl.Admit(l)
		if err == nil {
			t.Fatal("covered access was served on a marked lineage")
		}
	})
}

func TestRestoredProofWithoutAMarkReopensOnlyUnderFreshIds(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 2)
		b := h.dbs[1]
		l := h.lineages[0]
		h.start()
		h.recoverController(l)
		g1 := h.activate(l)
		h.must(h.ctl.PrepareRecovery(h.ctx(), l, sc.RecoveryRestore), "PrepareRecovery")
		stage(t, b, g1)
		h.serving[l] = b
		h.start()
		h.must(h.ctl.Recover(h.ctx(), l, sc.RecoveryRestore), "Recover")
		g2 := h.activate(l)
		if g2.Incarnation == g1.Incarnation || g2.Generation == g1.Generation {
			t.Fatalf("recovery reopened under the old ids: %+v vs %+v", g1, g2)
		}
		b.f.eligible(t, false, permitArgs(g1))
		b.f.eligible(t, true, permitArgs(g2))
	})
}

func TestRecoveryRequiresAFenceBeforeTheOperation(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 2)
		a, b := h.dbs[0], h.dbs[1]
		l := h.lineages[0]
		h.start()
		h.recoverController(l)
		g1 := h.activate(l)
		tok, err := h.ctl.Admit(l)
		h.must(err, "Admit")

		// (a) Recover with no prepare changes nothing.
		fences := h.fencer.count()
		h.wantErr(h.ctl.Recover(h.ctx(), l, sc.RecoveryRestore), sc.ErrNotPrepared, "unprepared Recover")
		a.f.eligible(t, true, permitArgs(g1))
		h.must(h.ctl.Redeem(tok), "Redeem after a refused Recover")
		if h.fencer.count() != fences {
			t.Fatal("a refused Recover fenced")
		}

		// (b) The fence is in place before the operation is staged.
		h.must(h.ctl.PrepareRecovery(h.ctx(), l, sc.RecoveryRestore), "PrepareRecovery")
		if h.fencer.named(g1.Incarnation) != 1 {
			t.Fatal("the operation would start with the old binding unfenced")
		}
		_, err = h.ctl.Admit(l)
		h.wantErr(err, sc.ErrNotReconciled, "Admit after prepare")
		h.wantErr(h.ctl.Redeem(tok), sc.ErrStaleGeneration, "Redeem after prepare")
		stage(t, b, g1)
		h.serving[l] = b
		h.start()
		h.must(h.ctl.Recover(h.ctx(), l, sc.RecoveryRestore), "Recover")
		g2 := h.activate(l)
		if g2.Generation == g1.Generation {
			t.Fatal("ids reused")
		}

		// (c) A fence that cannot be established leaves the lineage closed.
		h.fencer.setErr(errors.New("the host is down"))
		err = h.ctl.PrepareRecovery(h.ctx(), l, sc.RecoveryFailover)
		h.wantErr(err, sc.ErrFenceUnavailable, "PrepareRecovery with a failing fence")
		if g, open := h.ledger.History(l).Open(); !open || g.State != sc.GenRevoking {
			t.Fatalf("the journal should say revoking: %+v", g)
		}
		_, err = h.ctl.Activate(h.ctx(), l)
		h.wantErr(err, sc.ErrNotReconciled, "Activate after a failed fence")
		h.fencer.setErr(nil)
		h.must(h.ctl.PrepareRecovery(h.ctx(), l, sc.RecoveryFailover), "repaired PrepareRecovery")
		h.must(h.ctl.Recover(h.ctx(), l, sc.RecoveryFailover), "repaired Recover")
		g3 := h.activate(l)
		if g3.Generation == g2.Generation || g3.Incarnation == g2.Incarnation {
			t.Fatal("ids reused after the repaired recovery")
		}
	})
}

func TestRevocationFencesInFlightDrain(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 1)
		e := h.dbs[0]
		l := h.lineages[0]
		h.start()
		h.recoverController(l)
		g1 := h.activate(l)
		tok, err := h.ctl.Admit(l)
		h.must(err, "Admit")
		h.must(h.ctl.Redeem(tok), "Redeem before revocation")

		h.must(h.ctl.BeginRevoke(h.ctx(), l), "BeginRevoke")
		_, err = h.ctl.Admit(l)
		if err == nil {
			t.Fatal("a new admission was granted while revoking")
		}
		h.wantErr(h.ctl.Redeem(tok), sc.ErrStaleGeneration, "Redeem of a live admission after BeginRevoke")
		_, err = h.ctl.Activate(h.ctx(), l)
		h.wantErr(err, sc.ErrGenerationOpen, "Activate while revoking")

		fences := h.fencer.count()
		done := make(chan error, 1)
		go func() { done <- h.ctl.FinishRevoke(h.ctx(), h.ctx(), l) }()
		select {
		case n := <-h.observed:
			if n != 1 {
				t.Fatalf("the drain saw %d admissions in flight", n)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the drain never reported waiting for the admitted action")
		}
		e.f.eligible(t, true, permitArgs(g1)) // the row stays while the admitted work runs
		if h.fencer.count() != fences {
			t.Fatal("incompatible access was opened (fenced) before the admitted action finished")
		}
		select {
		case err := <-done:
			t.Fatalf("FinishRevoke returned before the admitted action finished: %v", err)
		case <-time.After(300 * time.Millisecond):
		}
		h.ctl.Release(tok)
		select {
		case err := <-done:
			h.must(err, "FinishRevoke")
		case <-time.After(30 * time.Second):
			t.Fatal("FinishRevoke did not finish after the release")
		}
		e.f.eligible(t, false, permitArgs(g1))
		if stateRows(t, e, l) != 0 || h.fencer.named(g1.Incarnation) != 1 || h.fencer.count() != fences+1 {
			t.Fatalf("rows=%d fences naming G1=%d total=%d", stateRows(t, e, l), h.fencer.named(g1.Incarnation), h.fencer.count()-fences)
		}
		g2 := h.activate(l)
		h.wantErr(h.ctl.Redeem(tok), sc.ErrStaleGeneration, "Redeem of the old admission under G2")
		e.f.eligible(t, true, permitArgs(g2))
		e.f.eligible(t, false, permitArgs(g1))
	})
}

func TestRevocationAbortsAnUndrainedAdmissionBeforeReopening(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 1)
		e := h.dbs[0]
		l := h.lineages[0]
		h.start()
		h.recoverController(l)
		g1 := h.activate(l)
		tok, err := h.ctl.Admit(l)
		h.must(err, "Admit")
		h.must(h.ctl.BeginRevoke(h.ctx(), l), "BeginRevoke")
		h.fencer.setErr(errors.New("down"))
		drain, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- h.ctl.FinishRevoke(drain, h.ctx(), l) }()
		select {
		case <-h.observed:
		case <-time.After(10 * time.Second):
			t.Fatal("the drain never waited")
		}
		cancel()
		select {
		case err := <-done:
			h.wantErr(err, sc.ErrFenceUnavailable, "FinishRevoke with a failing fence")
		case <-time.After(30 * time.Second):
			t.Fatal("FinishRevoke did not return after its drain was cancelled")
		}
		// Aborted, withdrawn, fence attempted; the lineage stays closed.
		e.f.eligible(t, false, permitArgs(g1))
		if h.fencer.named(g1.Incarnation) != 1 {
			t.Fatal("the fence was not attempted")
		}
		h.ctl.Release(tok) // a late release of an aborted admission is a no-op
		_, err = h.ctl.Activate(h.ctx(), l)
		h.wantErr(err, sc.ErrGenerationOpen, "Activate after a failed revocation")
		h.fencer.setErr(nil)
		h.must(h.ctl.FinishRevoke(h.ctx(), h.ctx(), l), "the repaired FinishRevoke")
		h.activate(l)
	})
}

func TestActivationIsRefusedForAMarkedLineage(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 3)
		control, journalOnly, outOfBand := h.dbs[0], h.dbs[1], h.dbs[2]
		h.start()
		for _, l := range h.lineages {
			h.recoverController(l)
		}
		// Control: the runtime login does see a mark when there is one.
		resp := h.enroll("l0")
		if resp.Status != sc.StatusCommitted || marksFor(t, control, control.lineage, resp.EventID) != 1 {
			t.Fatalf("control: %+v", resp)
		}
		// (a) A mark only the journal holds: the writer is refused, the enrollment incomplete.
		journalOnly.setWriterExecute(t, false)
		resp = h.enroll("l1")
		if resp.Status != sc.StatusIncomplete || marksFor(t, journalOnly, journalOnly.lineage, resp.EventID) != 0 {
			t.Fatalf("(a): %+v", resp)
		}
		_, err := h.ctl.Activate(h.ctx(), journalOnly.lineage)
		h.wantErr(err, sc.ErrLineageMarked, "Activate on a journal-only mark")
		if stateRows(t, journalOnly, journalOnly.lineage) != 0 {
			t.Fatal("a permit row was written for a marked lineage")
		}
		// (b) A mark written out of band, which the journal never heard of.
		stageMark(t, outOfBand, d, outOfBand.lineage, uuid.NewString(), sc.NewEvidence(true, false, []uuid.UUID{outOfBand.lineage}, []uuid.UUID{outOfBand.dest}, nil))
		_, err = h.ctl.Activate(h.ctx(), outOfBand.lineage)
		h.wantErr(err, sc.ErrLineageMarked, "Activate on an out-of-band mark")
		if stateRows(t, outOfBand, outOfBand.lineage) != 0 {
			t.Fatal("a permit row was written for a marked lineage")
		}
	})
}

func TestAnEnrollmentOnAnActiveLineageRevokesBeforeCommitting(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 3)
		h.start()
		for _, l := range h.lineages {
			h.recoverController(l)
		}
		// Committed: the row is gone and the admitted action is aborted.
		e0 := h.dbs[0]
		g := h.activate(h.lineages[0])
		tok, err := h.ctl.Admit(h.lineages[0])
		h.must(err, "Admit")
		resp := h.enroll("l0")
		if resp.Status != sc.StatusCommitted {
			t.Fatalf("%+v", resp)
		}
		if stateRows(t, e0, e0.lineage) != 0 || h.fencer.named(g.Incarnation) != 1 {
			t.Fatalf("rows=%d fences=%d", stateRows(t, e0, e0.lineage), h.fencer.named(g.Incarnation))
		}
		h.wantErr(h.ctl.Redeem(tok), sc.ErrStaleGeneration, "Redeem after the enrollment")

		// The mark write fails: incomplete, and the row is ALREADY gone, so no row ever stands beside a mark.
		e1 := h.dbs[1]
		g1 := h.activate(h.lineages[1])
		e1.setWriterExecute(t, false)
		resp = h.enroll("l1")
		if resp.Status != sc.StatusIncomplete || stateRows(t, e1, e1.lineage) != 0 || h.fencer.named(g1.Incarnation) != 1 {
			t.Fatalf("%+v rows=%d", resp, stateRows(t, e1, e1.lineage))
		}
		e1.setWriterExecute(t, true)
		if resp = h.enroll("l1"); resp.Status != sc.StatusCommitted {
			t.Fatalf("the retry: %+v", resp)
		}
		if h.fencer.named(g1.Incarnation) != 1 {
			t.Fatal("the retry fenced again for a generation that was already revoked")
		}

		// The fence fails: incomplete, row gone, lineage revoking; a repaired retry commits.
		e2 := h.dbs[2]
		g2 := h.activate(h.lineages[2])
		h.fencer.setErr(errors.New("down"))
		resp = h.enroll("l2")
		if resp.Status != sc.StatusIncomplete || stateRows(t, e2, e2.lineage) != 0 || marksFor(t, e2, e2.lineage, resp.EventID) != 0 {
			t.Fatalf("%+v", resp)
		}
		if st, err := h.ctl.Status(e2.lineage); err != nil || st.State != sc.StateRevoking {
			t.Fatalf("%+v %v", st, err)
		}
		h.fencer.setErr(nil)
		if resp = h.enroll("l2"); resp.Status != sc.StatusCommitted || h.fencer.named(g2.Incarnation) < 2 {
			t.Fatalf("the repaired retry: %+v", resp)
		}
	})
}

func TestAStaleGenerationCannotBeRedeemed(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 1)
		e := h.dbs[0]
		l := h.lineages[0]
		h.start()
		h.recoverController(l)
		g1 := h.activate(l)
		h.revoke(l)
		g2 := h.activate(l)
		// The owner writes G1's ids back over the primary-key row, which is all a restore
		// of an old row does: at the database G1 is positive again, so a row is not evidence.
		coverageExec(t, e.f.owner, e.f.query(`UPDATE admin.schedule_coverage_state SET destination_incarnation_id = $3, generation_id = $4
			WHERE deployment_id = $1 AND engine_lineage_id = $2`), permitArgs(g1)...)
		e.f.eligible(t, true, permitArgs(g1))
		e.f.eligible(t, false, permitArgs(g2))
		st, err := h.ctl.Status(l)
		h.must(err, "Status")
		if st.Permit == nil || st.Permit.Generation != g2.Generation || st.Permit.Generation == g1.Generation {
			t.Fatalf("the controller's live permit is %+v, not G2", st.Permit)
		}
		tok, err := h.ctl.Admit(l)
		h.must(err, "Admit")
		if tok.Generation != g2.Generation {
			t.Fatalf("admitted under %s, want G2", tok.Generation)
		}
	})
}

func TestACloneInheritsTheLineageVeto(t *testing.T) {
	for _, copied := range []bool{true, false} {
		t.Run(fmt.Sprintf("copied=%v", copied), func(t *testing.T) {
			forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
				h := newLCEngine(t, d, 2)
				a, b := h.dbs[0], h.dbs[1]
				l, clone := h.lineages[0], h.lineages[1]
				h.ancestors[clone] = []uuid.UUID{l}
				h.start()
				h.recoverController(l)
				g := h.activate(l)
				resp := h.enroll("l0")
				if resp.Status != sc.StatusCommitted {
					t.Fatalf("%+v", resp)
				}
				// A also holds a live-looking row of L's, which the clone's recovery must leave alone.
				coverageExec(t, a.f.publisher, a.f.query(coverageStateInsert), permitArgs(g)...)
				ev := h.ledger.History(l).Marks[uuid.MustParse(resp.EventID)]

				h.must(h.ctl.PrepareRecovery(h.ctx(), clone, sc.RecoveryRestore), "PrepareRecovery(clone)")
				stage(t, b, g)
				if copied {
					stageMark(t, b, d, l, resp.EventID, ev)
				}
				fences := h.fencer.count()
				h.must(h.ctl.Recover(h.ctx(), clone, sc.RecoveryRestore), "Recover(clone)")
				if marksFor(t, b, clone, resp.EventID) != 1 {
					t.Fatal("the clone's own lineage lacks the inherited mark")
				}
				if stateRows(t, b, l) != 0 {
					t.Fatal("the ancestor's row was not withdrawn from the clone's database")
				}
				if stateRows(t, a, l) != 1 {
					t.Fatal("the ancestor's live row was touched on the ancestor's own database")
				}
				if h.fencer.named(g.Incarnation) != 1 || h.fencer.count() != fences {
					t.Fatalf("a fence named the ancestor's incarnation during the clone's recovery (%d calls for G, %d new)", h.fencer.named(g.Incarnation), h.fencer.count()-fences)
				}
				_, err := h.ctl.Activate(h.ctx(), clone)
				h.wantErr(err, sc.ErrLineageMarked, "Activate(clone)")
			})
		})
	}
}

func TestUnknownAncestryOrLostHistoryStaysInactive(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 4)
		h.start()
		inactive := func(l uuid.UUID, what string) {
			t.Helper()
			_, err := h.ctl.Activate(h.ctx(), l)
			h.wantErr(err, sc.ErrNotReconciled, what)
		}
		// (a) A lineage the registry does not know.
		stranger := uuid.New()
		_, err := h.ctl.Activate(h.ctx(), stranger)
		h.wantErr(err, sc.ErrUnknownLineage, "Activate(stranger)")
		h.wantErr(h.ctl.Recover(h.ctx(), stranger, sc.RecoveryController), sc.ErrUnknownLineage, "Recover(stranger)")

		// (b) A mark for a lineage that is neither this one nor a declared ancestor.
		l0, e0 := h.lineages[0], h.dbs[0]
		other := uuid.New()
		stageMark(t, e0, d, other, uuid.NewString(), sc.NewEvidence(true, false, []uuid.UUID{other}, []uuid.UUID{uuid.New()}, nil))
		h.wantErr(h.ctl.Recover(h.ctx(), l0, sc.RecoveryController), sc.ErrUnknownAncestry, "Recover with a stranger's mark")
		inactive(l0, "Activate after unknown ancestry")

		// (c) An empty journal against a mark the database holds.
		l1, e1 := h.lineages[1], h.dbs[1]
		stageMark(t, e1, d, l1, uuid.NewString(), sc.NewEvidence(true, false, []uuid.UUID{l1}, []uuid.UUID{e1.dest}, nil))
		h.wantErr(h.ctl.Recover(h.ctx(), l1, sc.RecoveryController), sc.ErrLostHistory, "Recover against an empty journal")
		inactive(l1, "Activate after lost history")

		// (d) A mark the journal records and the database lacks cannot be replayed.
		l2, e2 := h.lineages[2], h.dbs[2]
		h.recoverController(l2)
		resp := h.enroll("l2")
		if resp.Status != sc.StatusCommitted {
			t.Fatalf("%+v", resp)
		}
		h.must(h.ctl.PrepareRecovery(h.ctx(), l2, sc.RecoveryRollback), "PrepareRecovery")
		coverageExec(t, e2.f.owner, e2.f.query(`DELETE FROM admin.schedule_coverage_marks WHERE engine_lineage_id = $1`), l2.String())
		e2.setWriterExecute(t, false)
		h.wantErr(h.ctl.Recover(h.ctx(), l2, sc.RecoveryRollback), sc.ErrHistoryUnrecoverable, "Recover with the writer refused")
		inactive(l2, "Activate after an unrecoverable ledger")
		e2.setWriterExecute(t, true)
		h.must(h.ctl.Recover(h.ctx(), l2, sc.RecoveryRollback), "the repaired Recover")
		if marksFor(t, e2, l2, resp.EventID) != 1 {
			t.Fatal("the mark was not replayed once the writer worked")
		}
	})
}

func TestRecoveryIssuesFreshNonReusedIds(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 1)
		e := h.dbs[0]
		l := h.lineages[0]
		h.start()
		h.recoverController(l)
		seen := map[uuid.UUID]bool{}
		check := func(p sc.Permit, what string) {
			t.Helper()
			for _, id := range []uuid.UUID{p.Incarnation, p.Generation} {
				if seen[id] || !h.ledger.Issued(id) {
					t.Fatalf("%s: id %s reused, or not in the journal", what, id)
				}
				seen[id] = true
			}
			rows, err := (sc.SQLEvidenceReader{DB: e.f.runtime, Dialect: d.scDialect}).Permits(t.Context())
			if err != nil || len(rows) != 1 || rows[0] != p {
				t.Fatalf("%s: the database shows %+v (%v), not the permit issued", what, rows, err)
			}
		}
		check(h.activate(l), "first")
		for _, kind := range []string{sc.RecoveryRollback, sc.RecoveryRestore, sc.RecoveryFailover, sc.RecoveryInPlace} {
			h.must(h.ctl.PrepareRecovery(h.ctx(), l, kind), "prepare "+kind)
			h.must(h.ctl.Recover(h.ctx(), l, kind), "recover "+kind)
			check(h.activate(l), kind)
		}
		h.start()
		h.recoverController(l)
		check(h.activate(l), "controller")
	})
}

func TestAControllerRollbackStaysInactiveUntilReissued(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		// (a) The row only: the copied ledger never heard of the generation that is live.
		h := newLCEngine(t, d, 1)
		e, l := h.dbs[0], h.lineages[0]
		h.start()
		h.recoverController(l)
		t0 := h.ledgerBytes()
		g1 := h.activate(l)
		h.restoreLedger(t0)
		h.start()
		err := h.ctl.Recover(h.ctx(), l, sc.RecoveryController)
		h.wantErr(err, sc.ErrLostHistory, "Recover(controller) on a rolled-back ledger")
		if h.fencer.named(g1.Incarnation) == 0 {
			t.Fatal("the row's incarnation was not fenced")
		}
		if stateRows(t, e, l) != 1 {
			t.Fatal("the row the ledger cannot explain was withdrawn: it was the only trace of the rollback")
		}
		_, err = h.ctl.Activate(h.ctx(), l)
		h.wantErr(err, sc.ErrNotReconciled, "Activate after (a)")

		// (b) A generation and an enrollment, both lost with the rolled-back ledger.
		h2 := newLCEngine(t, d, 1)
		e2, l2 := h2.dbs[0], h2.lineages[0]
		h2.start()
		h2.recoverController(l2)
		t0 = h2.ledgerBytes()
		h2.activate(l2)
		if resp := h2.enroll("l0"); resp.Status != sc.StatusCommitted {
			t.Fatalf("%+v", resp)
		}
		h2.restoreLedger(t0)
		h2.start()
		h2.wantErr(h2.ctl.Recover(h2.ctx(), l2, sc.RecoveryController), sc.ErrLostHistory, "Recover(controller) after (b)")
		_, err = h2.ctl.Activate(h2.ctx(), l2)
		h2.wantErr(err, sc.ErrNotReconciled, "Activate after (b)")
		if stateRows(t, e2, l2) != 0 {
			t.Fatal("a row appeared")
		}

		// Control: nothing was written after the copy, so recovering from it is a plain restart.
		h3 := newLCEngine(t, d, 1)
		l3 := h3.lineages[0]
		h3.start()
		h3.recoverController(l3)
		t0 = h3.ledgerBytes()
		h3.restoreLedger(t0)
		h3.start()
		h3.recoverController(l3)
		g := h3.activate(l3)
		if g.Generation == g1.Generation {
			t.Fatal("ids reused")
		}
	})
}
