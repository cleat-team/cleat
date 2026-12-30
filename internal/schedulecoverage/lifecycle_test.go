package schedulecoverage

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestEveryLineageStartsUnreconciled(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	p := f.activate(f.A)
	if _, err := f.ctl.Admit(f.A); err != nil {
		t.Fatal(err)
	}
	// The journal ends "active". A new controller over it must trust nothing.
	f.open()
	_, err := f.ctl.Admit(f.A)
	wantErr(t, err, ErrNotReconciled)
	_, err = f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrNotReconciled)
	if g, open := f.ledger.History(f.A).Open(); !open || g.Generation != p.Generation {
		t.Fatalf("the journal should still show G open: %+v", g)
	}
}

func TestAnInjectedRepeatIdIsRefused(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	p := f.activate(f.A)
	if err := f.ctl.BeginRevoke(f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	if err := f.ctl.FinishRevoke(f.ctx(), f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	// The generator now hands out the first generation's incarnation again, then a fresh one.
	ids := []uuid.UUID{p.Incarnation, uuid.New()}
	f.ctl.newID = func() uuid.UUID { id := ids[0]; ids = append(ids[1:], uuid.New()); return id }
	_, err := f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrIDReused)
	if rows := f.db[f.A].rows(); len(rows) != 0 {
		t.Fatalf("a refused activation published %v", rows)
	}
	// One id repeated as both incarnation and generation is the same refusal.
	same := uuid.New()
	f.ctl.newID = func() uuid.UUID { return same }
	_, err = f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrIDReused)
}

func TestAFenceFailureLeavesTheLineageInactive(t *testing.T) {
	f := newLC(t)
	f.fencer.setErr(errors.New("host unreachable"))
	err := f.ctl.Recover(f.ctx(), f.A, RecoveryController)
	wantErr(t, err, ErrFenceUnavailable)
	if strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("the fencer's own text was passed on: %v", err)
	}
	_, err = f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrNotReconciled)
	f.fencer.setErr(nil)
	f.recoverController(f.A)
	f.activate(f.A)
}

func TestAPublishFailureAfterIssueStaysInactive(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	f.db[f.A].publishErr = errors.New("connection refused")
	_, err := f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrEvidenceUnavailable)
	g, open := f.ledger.History(f.A).Open()
	if !open || g.State != GenIssued {
		t.Fatalf("the generation should be issued and not active: %+v", g)
	}
	if _, err := f.ctl.Admit(f.A); err == nil {
		t.Fatal("admitted under a generation that was never published")
	}
	f.db[f.A].publishErr = nil
	_, err = f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrGenerationOpen)
	// Revoke clears it: the issued generation is withdrawn and fenced like any other.
	if err := f.ctl.BeginRevoke(f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	if err := f.ctl.FinishRevoke(f.ctx(), f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	if f.fencer.named(g.Incarnation) != 1 {
		t.Fatalf("the issued generation's incarnation was fenced %d times", f.fencer.named(g.Incarnation))
	}
	if p := f.activate(f.A); p.Generation == g.Generation {
		t.Fatal("the next generation reused the id")
	}
}

func TestAWithdrawFailureInPrepareStaysUnreconciled(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	f.activate(f.A)
	f.db[f.A].withdrawErr = errors.New("connection refused")
	err := f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryRestore)
	wantErr(t, err, ErrEvidenceUnavailable)
	if h := f.ledger.History(f.A); h.Pending != "" {
		t.Fatalf("a failed prepare journaled recovery_prepared: %q", h.Pending)
	}
	if g, _ := f.ledger.History(f.A).Open(); g.State != GenRevoking {
		t.Fatalf("the journal should say revoking so a retry resumes: %+v", g)
	}
	if f.state(f.A) != StateUnreconciled {
		t.Fatalf("state %s", f.state(f.A))
	}
	_, err = f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrNotReconciled)
	f.db[f.A].withdrawErr = nil
	if err := f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryRestore); err != nil {
		t.Fatalf("the retry: %v", err)
	}
}

func TestAControllerRecoveryDoesNotConsumeAPendingRestore(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	f.activate(f.A)
	if err := f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryRestore); err != nil {
		t.Fatal(err)
	}
	f.open() // the controller restarts with a restore pending
	before := journalLines(t, f.dir)
	err := f.ctl.Recover(f.ctx(), f.A, RecoveryController)
	wantErr(t, err, ErrRecoveryPending)
	if !strings.Contains(err.Error(), "Recover(restore)") {
		t.Fatalf("the refusal should name the way out: %v", err)
	}
	if string(journalLines(t, f.dir)) != string(before) {
		t.Fatal("a refused Recover(controller) changed the journal")
	}
	_, err = f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrNotReconciled)
	if err := f.ctl.Recover(f.ctx(), f.A, RecoveryRestore); err != nil {
		t.Fatal(err)
	}
	f.activate(f.A)
}

func TestPrepareRefusesTheControllerKind(t *testing.T) {
	f := newLC(t)
	err := f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryController)
	wantErr(t, err, ErrInvalidKind)
	err = f.ctl.PrepareRecovery(f.ctx(), f.A, "teleport")
	wantErr(t, err, ErrInvalidKind)
	if err := f.ledger.Append(Event{Type: EventRecoveryPrepared, EventID: uuid.NewString(), Lineage: f.A.String(), Kind: RecoveryController}); err == nil {
		t.Fatal("the journal accepted a prepared controller recovery, which no call could clear")
	}
	if err := f.ctl.Recover(f.ctx(), f.A, "teleport"); !errors.Is(err, ErrInvalidKind) {
		t.Fatalf("%v", err)
	}
}

func TestRedeemRefusesOnceAnEnrollmentNamesTheLineage(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	f.activate(f.A)
	adm, err := f.ctl.Admit(f.A)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ctl.Redeem(adm); err != nil {
		t.Fatal(err)
	}
	// Enroll's generation_revoking append (which follows `enrolled`) is blocked, so the
	// generation stays active and the mark in the journal is the only thing left to refuse.
	f.build(&blockRevoking{Journal: f.ledger})
	f.ctl.lc.cfg.Fencer = f.fencer
	f.ctl.lc.lmu.Lock()
	f.ctl.lc.rt(f.A).state = StateActive
	g, _ := f.ledger.History(f.A).Open()
	f.ctl.lc.rt(f.A).gen = g
	f.ctl.lc.lmu.Unlock()
	adm, err = f.ctl.Admit(f.A)
	if err != nil {
		t.Fatal(err)
	}
	resp := f.enrollShards("a")
	if resp.Status == StatusCommitted {
		t.Fatalf("committed while the barrier was blocked: %+v", resp)
	}
	wantErr(t, f.ctl.Redeem(adm), ErrLineageMarked)
	_, err = f.ctl.Admit(f.A)
	wantErr(t, err, ErrLineageMarked)
}

type blockRevoking struct{ Journal }

func (b *blockRevoking) Append(e Event) error {
	if e.Type == EventGenerationRevoking {
		return errors.New("journal refuses")
	}
	return b.Journal.Append(e)
}

func TestAnEnrollmentOnAnActiveLineageRevokesBeforeMarking(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	p := f.activate(f.A)
	adm, _ := f.ctl.Admit(f.A)
	resp := f.enrollShards("a")
	if resp.Status != StatusCommitted {
		t.Fatalf("%+v", resp)
	}
	if len(f.db[f.A].rows()) != 0 || f.fencer.named(p.Incarnation) != 1 {
		t.Fatalf("rows=%v fences=%d", f.db[f.A].rows(), f.fencer.named(p.Incarnation))
	}
	wantErr(t, f.ctl.Redeem(adm), ErrStaleGeneration)
	if _, err := f.ctl.Admit(f.A); err == nil {
		t.Fatal("admitted after an enrollment")
	}
	if g, open := f.ledger.History(f.A).Open(); open {
		t.Fatalf("generation still open: %+v", g)
	}
	// A failing fence makes the enrollment incomplete and leaves no mark behind a live row.
	f2 := newLC(t)
	f2.recoverController(f2.A)
	f2.activate(f2.A)
	f2.fencer.setErr(errors.New("no"))
	resp = f2.enrollShards("a")
	if resp.Status != StatusIncomplete || f2.db[f2.A].marks == nil || len(f2.db[f2.A].marks) != 0 {
		t.Fatalf("%+v marks=%d", resp, len(f2.db[f2.A].marks))
	}
	if len(f2.db[f2.A].rows()) != 0 {
		t.Fatal("the row must be withdrawn before the fence")
	}
	f2.fencer.setErr(nil)
	if resp = f2.enrollShards("a"); resp.Status != StatusCommitted {
		t.Fatalf("the retry: %+v", resp)
	}
}

func TestRevocationFencesInFlightDrainInProcess(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	p := f.activate(f.A)
	adm, _ := f.ctl.Admit(f.A)
	if err := f.ctl.Redeem(adm); err != nil {
		t.Fatal(err)
	}
	if err := f.ctl.BeginRevoke(f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	wantErr(t, f.ctl.Redeem(adm), ErrStaleGeneration)
	if _, err := f.ctl.Admit(f.A); err == nil {
		t.Fatal("admitted while revoking")
	}
	_, err := f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrGenerationOpen)
	done := make(chan error, 1)
	fencesBefore := f.fencer.count()
	go func() { done <- f.ctl.FinishRevoke(f.ctx(), f.ctx(), f.A) }()
	select {
	case n := <-f.observed:
		if n != 1 {
			t.Fatalf("observer saw %d in flight", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the drain never reported waiting")
	}
	if len(f.db[f.A].rows()) != 1 || f.fencer.count() != fencesBefore {
		t.Fatal("the row was withdrawn or a fence ran before the admitted action finished")
	}
	f.ctl.Release(adm)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(f.db[f.A].rows()) != 0 || f.fencer.named(p.Incarnation) != 1 {
		t.Fatalf("rows=%v fences=%d", f.db[f.A].rows(), f.fencer.named(p.Incarnation))
	}
}

func TestRevocationAbortsAnUndrainedAdmission(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	f.activate(f.A)
	adm, _ := f.ctl.Admit(f.A)
	if err := f.ctl.BeginRevoke(f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	f.fencer.setErr(errors.New("down"))
	dctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.ctl.FinishRevoke(dctx, f.ctx(), f.A) }()
	<-f.observed
	cancel()
	err := <-done
	wantErr(t, err, ErrFenceUnavailable)
	if f.state(f.A) != StateRevoking {
		t.Fatalf("state %s", f.state(f.A))
	}
	f.ctl.Release(adm) // a late release of an aborted admission is a no-op
	_, err = f.ctl.Activate(f.ctx(), f.A)
	wantErr(t, err, ErrGenerationOpen)
	f.fencer.setErr(nil)
	if err := f.ctl.FinishRevoke(f.ctx(), f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	f.activate(f.A)
}

func TestAStaleGenerationCannotBeRedeemedInProcess(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	f.activate(f.A)
	old, _ := f.ctl.Admit(f.A)
	f.ctl.Release(old)
	if err := f.ctl.BeginRevoke(f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	if err := f.ctl.FinishRevoke(f.ctx(), f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	g2 := f.activate(f.A)
	wantErr(t, f.ctl.Redeem(old), ErrStaleGeneration)
	adm, err := f.ctl.Admit(f.A)
	if err != nil || adm.Generation != g2.Generation {
		t.Fatalf("%+v %v", adm, err)
	}
	// An admission forged from the old generation's ids but a live id is refused too.
	forged := adm
	forged.Generation = old.Generation
	wantErr(t, f.ctl.Redeem(forged), ErrStaleGeneration)
	if err := f.ctl.Redeem(adm); err != nil {
		t.Fatal(err)
	}
}

func TestARecoveryThatOutrunsItsBoundIsResumable(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	var ids []string
	for i := 0; i < 3; i++ {
		// Enrolled while the lineage is reachable, then lost from the database below.
		resp, err := f.ctl.Enroll(f.ctx(), shardsReq(uuid.NewString(), "a"))
		if err != nil || resp.Status != StatusCommitted {
			t.Fatalf("%+v %v", resp, err)
		}
		ids = append(ids, resp.EventID)
	}
	db := f.db[f.A]
	if err := f.ctl.PrepareRecovery(f.ctx(), f.A, RecoveryRestore); err != nil {
		t.Fatal(err)
	}
	db.restore(dbSnapshot{marks: map[MarkRow]Evidence{}}) // the restored copy has none of the marks
	db.writeDelay = 200 * time.Millisecond
	f.ctl.RecoverTimeout = 300 * time.Millisecond
	f.ctl.MarkTimeout = 250 * time.Millisecond
	err := f.ctl.Recover(f.ctx(), f.A, RecoveryRestore)
	wantErr(t, err, ErrHistoryUnrecoverable)
	if f.state(f.A) != StateUnreconciled {
		t.Fatalf("state %s", f.state(f.A))
	}
	partial := len(db.marks)
	if partial == 0 || partial == 3 {
		t.Fatalf("the first attempt should replay some marks and not all: %d", partial)
	}
	f.ctl.RecoverTimeout = 10 * time.Second
	db.writeDelay = 0
	before := len(db.marks)
	if err := f.ctl.Recover(f.ctx(), f.A, RecoveryRestore); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if before != partial || len(db.marks) != 3 {
		t.Fatalf("partial=%d final=%d", partial, len(db.marks))
	}
	for _, id := range ids {
		if !db.has(f.A, uuid.MustParse(id)) {
			t.Fatalf("mark %s not replayed", id)
		}
	}
}

func TestALifecycleCallBehindALongOneAnswersInTime(t *testing.T) {
	f := newLC(t)
	f.recoverController(f.A)
	f.recoverController(f.B)
	pb := f.activate(f.B)
	f.activate(f.A)
	f.fencer.block = make(chan struct{})
	fencesBefore := f.fencer.count()
	srv := NewServer(f.ctl, "worker", "operator")
	srv.OperatorDeadline = 1500 * time.Millisecond
	// The fence holds the lock until the test releases it, long after the revoke has answered.
	f.ctl.FenceTimeout = 20 * time.Second
	f.ctl.RecoverTimeout = 30 * time.Second
	ts := httptest.NewServer(srv)
	defer ts.Close()
	post := func(path, body string) (int, string, time.Duration) {
		req, _ := http.NewRequest("POST", ts.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer operator")
		start := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var sb strings.Builder
		buf := make([]byte, 1024)
		for {
			n, err := resp.Body.Read(buf)
			sb.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return resp.StatusCode, sb.String(), time.Since(start)
	}
	// A recovery of A holds the operation lock while its fence blocks, until its own bound.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		post(PreparePath, `{"lineage_id":"`+f.A.String()+`","kind":"restore"}`)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for f.fencer.count() == fencesBefore {
		if time.Now().After(deadline) {
			t.Fatal("the recovery never reached its fence")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// B is a lineage the recovery is not touching. BeginRevoke of B is the call that waits for
	// the operation lock, so it is the one that answers ErrBusy; B's state shows nothing changed.
	code, body, took := post(RevokePath, `{"lineage_id":"`+f.B.String()+`","drain_timeout_ms":0}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, `"busy"`) {
		t.Fatalf("%d %s", code, body)
	}
	if took > srv.OperatorDeadline {
		t.Fatalf("the revoke took %s, past the %s deadline", took, srv.OperatorDeadline)
	}
	// Nothing changed for B, and status answers while the lock is held.
	st, err := f.ctl.Status(f.B)
	if err != nil || st.State != StateActive || st.Permit == nil || st.Permit.Generation != pb.Generation {
		t.Fatalf("%+v %v", st, err)
	}
	req, _ := http.NewRequest("GET", ts.URL+StatusPath+"?lineage_id="+f.B.String(), nil)
	req.Header.Set("Authorization", "Bearer operator")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("status: %v %v", resp, err)
	}
	resp.Body.Close()
	close(f.fencer.block)
	wg.Wait()
}

func TestTheOperatorAndWorkerTokensDoNotCrossRoutes(t *testing.T) {
	f := newLC(t)
	srv := NewServer(f.ctl, "worker-token", "operator-token")
	do := func(method, path, token, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	good := `{"lineage_id":"` + f.A.String() + `"}`
	for _, p := range []string{ActivatePath, RevokePath, PreparePath, RecoverPath} {
		if c, _ := do("POST", p, "worker-token", good); c != 401 {
			t.Fatalf("worker token on %s: %d", p, c)
		}
		if c, _ := do("POST", p, "", good); c != 401 {
			t.Fatalf("no token on %s: %d", p, c)
		}
	}
	if c, _ := do("GET", StatusPath, "worker-token", ""); c != 401 {
		t.Fatalf("worker token on status: %d", c)
	}
	if c, _ := do("POST", EnrollPath, "operator-token", `{}`); c != 401 {
		t.Fatalf("operator token on enroll: %d", c)
	}
	if c, _ := do("POST", LifecyclePrefix+"nope", "operator-token", good); c != 404 {
		t.Fatalf("unknown lifecycle route: %d", c)
	}
	if c, _ := do("GET", ActivatePath, "operator-token", ""); c != 405 {
		t.Fatalf("GET activate: %d", c)
	}
	// Strict bodies.
	for _, body := range []string{`{"lineage_id":"` + f.A.String() + `","kind":"restore"}`, `{"lineage_id":"x"}`, `{}`, good + good} {
		if c, _ := do("POST", ActivatePath, "operator-token", body); c != 400 {
			t.Fatalf("activate with %q: %d", body, c)
		}
	}
	// The codes of the documented refusals.
	post := func(path, body string) (int, string) { return do("POST", path, "operator-token", body) }
	if c, b := post(ActivatePath, good); c != 409 || !strings.Contains(b, "not_reconciled") {
		t.Fatalf("%d %s", c, b)
	}
	if c, b := post(ActivatePath, `{"lineage_id":"`+uuid.NewString()+`"}`); c != 422 || !strings.Contains(b, "unknown_lineage") {
		t.Fatalf("%d %s", c, b)
	}
	if c, b := post(PreparePath, `{"lineage_id":"`+f.A.String()+`","kind":"controller"}`); c != 422 || !strings.Contains(b, "invalid_kind") {
		t.Fatalf("%d %s", c, b)
	}
	if c, b := post(RecoverPath, `{"lineage_id":"`+f.A.String()+`","kind":"restore"}`); c != 409 || !strings.Contains(b, "not_prepared") {
		t.Fatalf("%d %s", c, b)
	}
	if c, b := post(RecoverPath, `{"lineage_id":"`+f.A.String()+`","kind":"controller"}`); c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	if c, b := post(ActivatePath, good); c != 200 || !strings.Contains(b, "generation_id") {
		t.Fatalf("%d %s", c, b)
	}
	if c, b := post(RevokePath, `{"lineage_id":"`+f.A.String()+`","drain_timeout_ms":99999999}`); c != 400 {
		t.Fatalf("%d %s", c, b)
	}
	if c, b := post(RevokePath, `{"lineage_id":"`+f.A.String()+`","drain_timeout_ms":0}`); c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	// No operator token configured: no lifecycle route exists at all.
	bare := NewServer(f.ctl, "worker-token", "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", ActivatePath, strings.NewReader(good))
	req.Header.Set("Authorization", "Bearer ")
	bare.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("no operator token configured: %d", rec.Code)
	}
	req = httptest.NewRequest("POST", ActivatePath, strings.NewReader(good))
	req.Header.Set("Authorization", "Bearer worker-token")
	rec = httptest.NewRecorder()
	bare.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("worker token on an absent route: %d", rec.Code)
	}
}

func TestTheRegistryValidatesAncestry(t *testing.T) {
	a, b := uuid.NewString(), uuid.NewString()
	reg := func(aAnc, bAnc string) string {
		return `{"engine_targets":[
		 {"aliases":["a"],"lineage_id":"` + a + `","destination_id":"` + uuid.NewString() + `","dialect":"postgres","mark_writer_dsn_env":"X"` + aAnc + `},
		 {"aliases":["b"],"lineage_id":"` + b + `","destination_id":"` + uuid.NewString() + `","dialect":"postgres","mark_writer_dsn_env":"X"` + bAnc + `}]}`
	}
	anc := func(ids ...string) string { return `,"ancestor_lineage_ids":["` + strings.Join(ids, `","`) + `"]` }
	for name, body := range map[string]string{
		"self":       reg(anc(a), ""),
		"unknown":    reg(anc(uuid.NewString()), ""),
		"cycle":      reg(anc(b), anc(a)),
		"not a UUID": reg(anc("nope"), ""),
	} {
		if _, err := parseRegistry([]byte(body)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	r, err := parseRegistry([]byte(reg("", anc(a))))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.AncestorsOf(uuid.MustParse(b)); len(got) != 1 || got[0].String() != a {
		t.Fatalf("%v", got)
	}
	if _, err := parseRegistry([]byte(`{"deployment_id":"x","engine_targets":[]}`)); err == nil {
		t.Fatal("a deployment_id that is not a UUID was accepted")
	}
	// A task-3 registry, with none of the new fields, still parses.
	if _, err := parseRegistry([]byte(`{"engine_targets":[{"aliases":["a"],"lineage_id":"` + a + `","destination_id":"` + uuid.NewString() + `","dialect":"postgres","mark_writer_dsn_env":"X"}]}`)); err != nil {
		t.Fatal(err)
	}
}

func TestCommandFencerTreatsAnyNonZeroOrTimeoutAsUnfenced(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b := Binding{Deployment: uuid.New(), Lineage: uuid.New(), Incarnation: uuid.New()}
	if err := (CommandFencer{Path: script("ok", "exit 0")}).Fence(context.Background(), b, "restore"); err != nil {
		t.Fatalf("exit 0: %v", err)
	}
	if err := (CommandFencer{Path: script("one", "exit 1")}).Fence(context.Background(), b, "restore"); err == nil {
		t.Fatal("exit 1 counted as fenced")
	}
	if err := (CommandFencer{Path: filepath.Join(dir, "absent")}).Fence(context.Background(), b, "restore"); err == nil {
		t.Fatal("a missing program counted as fenced")
	}
	start := time.Now()
	if err := (CommandFencer{Path: script("slow", "sleep 5"), Timeout: 200 * time.Millisecond}).Fence(context.Background(), b, "restore"); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("a program past the timeout counted as fenced, or was waited for: %v after %s", err, time.Since(start))
	}
	// argv, and an empty environment.
	out := filepath.Join(dir, "out")
	t.Setenv("COVERAGE_FENCE_SECRET", "must-not-be-seen")
	rec := script("rec", `echo "$@" > `+out+`; env >> `+out)
	if err := (CommandFencer{Path: rec}).Fence(context.Background(), Binding{Deployment: b.Deployment, Lineage: b.Lineage}, FenceRevoke); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(out)
	if !strings.HasPrefix(string(got), "revoke "+b.Deployment.String()+" "+b.Lineage.String()+" -\n") {
		t.Fatalf("argv: %q", got)
	}
	if strings.Contains(string(got), "must-not-be-seen") || strings.Contains(string(got), "COVERAGE_FENCE_SECRET") {
		t.Fatalf("the controller's environment reached the fence command: %q", got)
	}
}
