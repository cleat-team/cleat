package schedulecoverage

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Lifecycle refusals. Each is sentinel text only: nothing in it carries a connection
// string, a role name or driver text.
var (
	ErrNotConfigured        = errors.New("the lifecycle is not configured for this lineage (deployment id, publisher or reader missing)")
	ErrUnknownLineage       = errors.New("the lineage is not in the controller's registry")
	ErrNotReconciled        = errors.New("the lineage is not reconciled: it stays inactive until a recovery reconciles it")
	ErrRecoveryPending      = errors.New("a recovery is pending for the lineage")
	ErrGenerationOpen       = errors.New("the lineage already has an open generation: revoke it first")
	ErrLineageMarked        = errors.New("the lineage carries a mark: a marked lineage can never obtain positive coverage")
	ErrIDReused             = errors.New("an id this controller generated was issued before; nothing was published")
	ErrEvidenceUnavailable  = errors.New("the engine database's coverage evidence could not be read or written")
	ErrFenceUnavailable     = errors.New("the old binding could not be fenced")
	ErrStaleGeneration      = errors.New("the admission does not belong to the lineage's live generation")
	ErrNoGeneration         = errors.New("the lineage has no generation to revoke")
	ErrNotRevoking          = errors.New("the lineage's generation is not being revoked: call BeginRevoke first")
	ErrDrainPending         = errors.New("admissions of the revoking generation are still in flight")
	ErrNotPrepared          = errors.New("no recovery of this kind was prepared for the lineage: call PrepareRecovery first")
	ErrInvalidKind          = errors.New("unknown recovery kind (rollback, restore, failover, in_place; controller only on Recover)")
	ErrUnknownAncestry      = errors.New("the database holds evidence for a lineage outside this lineage and its declared ancestors")
	ErrLostHistory          = errors.New("the database holds evidence the controller's ledger never issued or recorded: the ledger history is lost")
	ErrHistoryUnrecoverable = errors.New("the ledger history could not be reconciled with the database; the lineage stays inactive, retry")
)

// DefaultFenceTimeout bounds one fence call. It is a chosen bound.
const DefaultFenceTimeout = 10 * time.Second

// DefaultRecoverTimeout bounds one PrepareRecovery or Recover. It is a chosen bound.
const DefaultRecoverTimeout = 40 * time.Second

// LifecycleConfig wires the generation lifecycle. Publishers and Readers are keyed by
// lineage: each is the login to THAT lineage's own database.
type LifecycleConfig struct {
	Deployment uuid.UUID
	Publishers map[uuid.UUID]PermitPublisher
	Readers    map[uuid.UUID]EvidenceReader
	// Fencer retires a binding; nil installs one that refuses.
	Fencer Fencer
	// DrainObserver is a test hook, called once, outside every lock, when a drain has to wait.
	DrainObserver func(lineage uuid.UUID, inflight int)
}

// Per-lineage runtime states. Every lineage starts unreconciled: a restarted controller
// looks like a rolled-back one, so nothing is trusted until a recovery reconciles it.
const (
	StateUnreconciled = "unreconciled"
	StateInactive     = "inactive"
	StateActive       = "active"
	StateRevoking     = "revoking"
)

type lifecycle struct {
	cfg     LifecycleConfig
	j       Journal
	fencer  Fencer
	lmu     sync.Mutex // lineage states and admissions; never held across I/O or a wait, except Admit and Redeem's in-memory journal read, which may wait out one in-flight journal append (the journal never calls back into the lifecycle)
	lin     map[uuid.UUID]*lineageRT
	nextAdm uint64
}

type lineageRT struct {
	state   string
	gen     GenerationRecord // meaningful in active and revoking
	adm     map[uint64]struct{}
	idle    []chan struct{}
	outcome string
}

// Admission is a worker's admission under one generation. It is bound to the generation,
// so a late reply on an old admission authorizes nothing.
type Admission struct {
	Deployment, Lineage, Incarnation, Generation uuid.UUID
	id                                           uint64
}

// LineageStatus is what Status reports.
type LineageStatus struct {
	Lineage uuid.UUID
	State   string
	// Permit is the live permit, set only while the lineage is active or revoking.
	Permit      *Permit
	Pending     string
	InFlight    int
	LastOutcome string
}

// EnableLifecycle turns the lifecycle on. The ledger must be a Journal. Every registered
// lineage starts unreconciled.
func (c *Controller) EnableLifecycle(cfg LifecycleConfig) error {
	j, ok := c.ledger.(Journal)
	if !ok {
		return errors.New("the ledger does not keep a lifecycle journal")
	}
	if c.lc != nil {
		return errors.New("the lifecycle is already enabled")
	}
	lc := &lifecycle{cfg: cfg, j: j, fencer: cfg.Fencer, lin: map[uuid.UUID]*lineageRT{}}
	if lc.fencer == nil {
		lc.fencer = refusingFencer{}
	}
	for _, t := range c.reg.Engines {
		lc.lin[t.Lineage] = &lineageRT{state: StateUnreconciled, adm: map[uint64]struct{}{}}
	}
	c.lc = lc
	return nil
}

func (c *Controller) fenceTimeout() time.Duration {
	if c.FenceTimeout > 0 {
		return c.FenceTimeout
	}
	return DefaultFenceTimeout
}

func (c *Controller) recoverTimeout() time.Duration {
	if c.RecoverTimeout > 0 {
		return c.RecoverTimeout
	}
	return DefaultRecoverTimeout
}

// deps resolves the lineage and its two logins, or says which is missing.
func (c *Controller) deps(l uuid.UUID) (PermitPublisher, EvidenceReader, error) {
	if c.lc == nil {
		return nil, nil, ErrNotConfigured
	}
	if _, ok := c.reg.Lineage(l); !ok {
		return nil, nil, ErrUnknownLineage
	}
	pub, rd := c.lc.cfg.Publishers[l], c.lc.cfg.Readers[l]
	if c.lc.cfg.Deployment == uuid.Nil || pub == nil || rd == nil {
		return nil, nil, ErrNotConfigured
	}
	return pub, rd, nil
}

// journal appends a lifecycle event. It gets a fresh event id unless it carries one (a
// replayed mark_committed names the enrolled event it repeats).
func (c *Controller) journal(e Event) error {
	if e.EventID == "" {
		e.EventID = c.newID().String()
	}
	if err := c.lc.j.Append(e); err != nil {
		return &LedgerError{Err: err}
	}
	return nil
}

func (c *Controller) bounded(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

func evidenceErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", ErrEvidenceUnavailable, err)
}

// fence calls the Fencer under FenceTimeout. The fencer's own error text is not passed on.
func (c *Controller) fence(ctx context.Context, b Binding, kind string) error {
	fctx, cancel := context.WithTimeout(ctx, c.fenceTimeout())
	defer cancel()
	if err := c.lc.fencer.Fence(fctx, b, kind); err != nil {
		if errors.Is(err, ErrNoFencer) {
			return fmt.Errorf("%w: no fence is configured", ErrFenceUnavailable)
		}
		return ErrFenceUnavailable
	}
	return nil
}

func (lc *lifecycle) rt(l uuid.UUID) *lineageRT {
	st := lc.lin[l]
	if st == nil {
		st = &lineageRT{state: StateUnreconciled, adm: map[uint64]struct{}{}}
		lc.lin[l] = st
	}
	return st
}

// setState moves a lineage under lmu and records an outcome line.
func (lc *lifecycle) setState(l uuid.UUID, state string, g GenerationRecord, outcome string) {
	lc.lmu.Lock()
	defer lc.lmu.Unlock()
	st := lc.rt(l)
	st.state, st.gen = state, g
	if outcome != "" {
		st.outcome = outcome
	}
}

func (lc *lifecycle) note(l uuid.UUID, outcome string) {
	lc.lmu.Lock()
	lc.rt(l).outcome = outcome
	lc.lmu.Unlock()
}

// abortLocked ends every live admission of a lineage and wakes a drain.
func (st *lineageRT) abortLocked() {
	st.adm = map[uint64]struct{}{}
	st.wakeLocked()
}

func (st *lineageRT) wakeLocked() {
	if len(st.adm) == 0 {
		for _, ch := range st.idle {
			close(ch)
		}
		st.idle = nil
	}
}

// closeAdmission is the first step of every barrier: the lineage stops admitting, and the
// admissions it holds are aborted, in one critical section.
func (lc *lifecycle) closeAdmission(l uuid.UUID, state string, g GenerationRecord) {
	lc.lmu.Lock()
	defer lc.lmu.Unlock()
	st := lc.rt(l)
	st.state, st.gen = state, g
	st.abortLocked()
}

// Activate publishes a fresh generation for an enrolled lineage.
func (c *Controller) Activate(ctx context.Context, lineage uuid.UUID) (Permit, error) {
	pub, rd, err := c.deps(lineage)
	if err != nil {
		return Permit{}, err
	}
	if err := c.acquire(ctx); err != nil {
		return Permit{}, err
	}
	defer c.releaseOp()
	lc := c.lc
	wctx := context.WithoutCancel(ctx)

	lc.lmu.Lock()
	state := lc.rt(lineage).state
	lc.lmu.Unlock()
	h := lc.j.History(lineage)
	switch {
	case state == StateUnreconciled:
		return Permit{}, ErrNotReconciled
	case h.Pending != "":
		return Permit{}, fmt.Errorf("%w: %s", ErrRecoveryPending, h.Pending)
	}
	if _, open := h.Open(); open || state != StateInactive {
		return Permit{}, ErrGenerationOpen
	}
	if len(h.Marks) > 0 {
		return Permit{}, ErrLineageMarked
	}
	mctx, cancel := context.WithTimeout(wctx, c.markTimeout())
	marks, err := rd.Marks(mctx)
	cancel()
	if err != nil {
		return Permit{}, evidenceErr(err)
	}
	for _, m := range marks {
		if m.Lineage == lineage {
			return Permit{}, ErrLineageMarked
		}
	}

	inc, gen := c.newID(), c.newID()
	if inc == gen || lc.j.Issued(inc) || lc.j.Issued(gen) {
		return Permit{}, ErrIDReused
	}
	p := Permit{Deployment: lc.cfg.Deployment, Lineage: lineage, Incarnation: inc, Generation: gen}
	if err := c.journal(Event{Type: EventGenerationIssued, Lineage: lineage.String(), Deployment: p.Deployment.String(),
		Incarnation: inc.String(), Generation: gen.String()}); err != nil {
		return Permit{}, err
	}
	pctx, cancel := context.WithTimeout(wctx, c.markTimeout())
	err = pub.Publish(pctx, p)
	cancel()
	if err != nil {
		lc.note(lineage, "activate: the permit could not be published; the generation stays issued and inactive")
		return Permit{}, evidenceErr(err)
	}
	if err := c.journal(Event{Type: EventGenerationActivated, Lineage: lineage.String(), Generation: gen.String()}); err != nil {
		lc.note(lineage, "activate: the permit is published but its activation could not be journaled; revoke it")
		return Permit{}, err
	}
	lc.setState(lineage, StateActive, GenerationRecord{Deployment: p.Deployment, Incarnation: inc, Generation: gen, State: GenActive}, "activate: ok")
	return p, nil
}

// Admit admits one action under the lineage's live generation. It succeeds only while the
// lineage is active and unmarked.
func (c *Controller) Admit(lineage uuid.UUID) (Admission, error) {
	if c.lc == nil {
		return Admission{}, ErrNotConfigured
	}
	lc := c.lc
	lc.lmu.Lock()
	defer lc.lmu.Unlock()
	// The mark set is read under lmu, in the same critical section as the state check: a
	// mark the journal holds when the state is read vetoes, and one that lands after is
	// followed by enrollBarrier's abort, which Redeem sees as a dead admission.
	marked := len(lc.j.History(lineage).Marks) > 0
	st := lc.rt(lineage)
	switch {
	case st.state == StateUnreconciled:
		return Admission{}, ErrNotReconciled
	case st.state != StateActive:
		return Admission{}, ErrStaleGeneration
	case marked:
		return Admission{}, ErrLineageMarked
	}
	lc.nextAdm++
	st.adm[lc.nextAdm] = struct{}{}
	return Admission{Deployment: st.gen.Deployment, Lineage: lineage, Incarnation: st.gen.Incarnation, Generation: st.gen.Generation, id: lc.nextAdm}, nil
}

// Redeem is the server-side generation binding: it passes only while the admission's
// generation is the lineage's live one, not closing, the admission is still live, and the
// journal holds no mark for the lineage. A reply that arrives after a revocation, a
// recovery or an enrollment therefore authorizes nothing.
func (c *Controller) Redeem(a Admission) error {
	if c.lc == nil {
		return ErrNotConfigured
	}
	lc := c.lc
	lc.lmu.Lock()
	defer lc.lmu.Unlock()
	marked := len(lc.j.History(a.Lineage).Marks) > 0 // under lmu, as in Admit
	st := lc.rt(a.Lineage)
	if st.state != StateActive || st.gen.Generation != a.Generation || st.gen.Incarnation != a.Incarnation {
		return ErrStaleGeneration
	}
	if _, live := st.adm[a.id]; !live {
		return ErrStaleGeneration
	}
	if marked {
		return ErrLineageMarked
	}
	return nil
}

// Release ends an admission. An aborted or unknown one is a no-op.
func (c *Controller) Release(a Admission) {
	if c.lc == nil {
		return
	}
	lc := c.lc
	lc.lmu.Lock()
	defer lc.lmu.Unlock()
	st := lc.rt(a.Lineage)
	delete(st.adm, a.id)
	st.wakeLocked()
}

// Status reports a lineage's state without taking the operation lock, so it answers while a
// recovery runs: authoritative when a response was lost or an operation answered ErrBusy.
func (c *Controller) Status(lineage uuid.UUID) (LineageStatus, error) {
	if c.lc == nil {
		return LineageStatus{}, ErrNotConfigured
	}
	if _, ok := c.reg.Lineage(lineage); !ok {
		return LineageStatus{}, ErrUnknownLineage
	}
	lc := c.lc
	pending := lc.j.History(lineage).Pending
	lc.lmu.Lock()
	defer lc.lmu.Unlock()
	st := lc.rt(lineage)
	s := LineageStatus{Lineage: lineage, State: st.state, Pending: pending, InFlight: len(st.adm), LastOutcome: st.outcome}
	if st.state == StateActive || st.state == StateRevoking {
		s.Permit = &Permit{Deployment: st.gen.Deployment, Lineage: lineage, Incarnation: st.gen.Incarnation, Generation: st.gen.Generation}
	}
	return s, nil
}

// BeginRevoke closes new admission for the lineage's open generation (journal first); once
// it returns nil, Admit and Redeem refuse. It is idempotent on a generation already revoking.
func (c *Controller) BeginRevoke(ctx context.Context, lineage uuid.UUID) error {
	if _, _, err := c.deps(lineage); err != nil {
		return err
	}
	if err := c.acquire(ctx); err != nil {
		return err
	}
	defer c.releaseOp()
	lc := c.lc
	lc.lmu.Lock()
	state := lc.rt(lineage).state
	lc.lmu.Unlock()
	if state == StateUnreconciled {
		return ErrNotReconciled
	}
	g, open := lc.j.History(lineage).Open()
	if !open {
		return ErrNoGeneration
	}
	if g.State != GenRevoking {
		if err := c.journal(Event{Type: EventGenerationRevoking, Lineage: lineage.String(), Generation: g.Generation.String()}); err != nil {
			return err
		}
	}
	// Admissions already held stay live: FinishRevoke drains them, or aborts them at its
	// deadline. New ones are refused from here on, and Redeem refuses every one.
	lc.setState(lineage, StateRevoking, g, "revoke: closed to new admission")
	return nil
}

// Drain waits for the revoking generation's live admissions to end. When ctx ends first it
// aborts every one of them: ctx bounds the wait only, and an aborted admission is ended by
// the fence that follows. It takes neither lock while it waits.
func (c *Controller) Drain(ctx context.Context, lineage uuid.UUID) error {
	if c.lc == nil {
		return ErrNotConfigured
	}
	lc := c.lc
	lc.lmu.Lock()
	st := lc.rt(lineage)
	if st.state != StateRevoking {
		lc.lmu.Unlock()
		return nil
	}
	n := len(st.adm)
	if n == 0 {
		lc.lmu.Unlock()
		return nil
	}
	ch := make(chan struct{})
	st.idle = append(st.idle, ch)
	lc.lmu.Unlock()
	if obs := lc.cfg.DrainObserver; obs != nil {
		obs(lineage, n)
	}
	select {
	case <-ch:
	case <-ctx.Done():
		lc.lmu.Lock()
		lc.rt(lineage).abortLocked()
		lc.lmu.Unlock()
	}
	return nil
}

// CompleteRevoke withdraws the revoking generation's permit row, fences its binding and
// journals it revoked. A failure leaves the lineage revoking (closed); a retry repeats the
// steps, which are idempotent. It is a no-op once the generation is revoked. ctx bounds the
// wait for the operation lock only.
func (c *Controller) CompleteRevoke(ctx context.Context, lineage uuid.UUID) error {
	pub, _, err := c.deps(lineage)
	if err != nil {
		return err
	}
	if err := c.acquire(ctx); err != nil {
		return err
	}
	defer c.releaseOp()
	lc := c.lc
	g, open := lc.j.History(lineage).Open()
	lc.lmu.Lock()
	st := lc.rt(lineage)
	state, live := st.state, len(st.adm)
	lc.lmu.Unlock()
	if !open {
		if state == StateRevoking {
			lc.setState(lineage, StateInactive, GenerationRecord{}, "")
		}
		return nil
	}
	if state != StateRevoking || g.State != GenRevoking {
		return ErrNotRevoking
	}
	if live > 0 {
		return ErrDrainPending
	}
	if err := c.retire(context.WithoutCancel(ctx), pub, lineage, g, FenceRevoke); err != nil {
		lc.note(lineage, "revoke: "+err.Error())
		return err
	}
	lc.setState(lineage, StateInactive, GenerationRecord{}, "revoke: ok")
	return nil
}

// FinishRevoke is Drain then CompleteRevoke: drain bounds the wait for admitted actions (and
// aborts them when it ends), lock bounds the wait for the operation lock afterwards. They are
// separate so a caller with one deadline can give each wait its share.
func (c *Controller) FinishRevoke(drain, lock context.Context, lineage uuid.UUID) error {
	if err := c.Drain(drain, lineage); err != nil {
		return err
	}
	return c.CompleteRevoke(lock, lineage)
}

// fenceIncarnation fences one incarnation of a lineage and journals the fence.
func (c *Controller) fenceIncarnation(ctx context.Context, lineage, incarnation uuid.UUID, kind string) error {
	if err := c.fence(ctx, Binding{Deployment: c.lc.cfg.Deployment, Lineage: lineage, Incarnation: incarnation}, kind); err != nil {
		return err
	}
	return c.journal(Event{Type: EventFenceEstablished, Lineage: lineage.String(), Kind: kind, Incarnation: incarnation.String()})
}

// retire is steps 3-5 of a revocation, the caller holding the operation lock: withdraw the
// row, fence the generation's incarnation, journal both. On the success path withdraw comes
// first, so a failure of the fence leaves no positive evidence behind it. When the withdraw
// fails the fence is still tried, under its own bound: the journal names the incarnation, a
// database the controller cannot reach says nothing about the binding, and a fence is
// idempotent. The withdraw's error is the one returned, and the retry repeats every step.
func (c *Controller) retire(ctx context.Context, pub PermitPublisher, lineage uuid.UUID, g GenerationRecord, kind string) error {
	wctx, cancel := context.WithTimeout(ctx, c.markTimeout())
	err := pub.Withdraw(wctx, c.lc.cfg.Deployment, lineage)
	cancel()
	if err != nil {
		_ = c.fenceIncarnation(context.WithoutCancel(ctx), lineage, g.Incarnation, kind)
		return evidenceErr(err)
	}
	if err := c.fenceIncarnation(ctx, lineage, g.Incarnation, kind); err != nil {
		return err
	}
	return c.journal(Event{Type: EventGenerationRevoked, Lineage: lineage.String(), Generation: g.Generation.String()})
}

// enrollBarrier runs inside Enroll, holding the operation lock, after the enrolled event is
// journaled and before the lineage's mark is written: if the lineage has an open generation
// it is revoked now, so no permit row stands beside a mark. It does not drain (it holds the
// lock); the fence ends what admitted actions still hold open.
func (c *Controller) enrollBarrier(ctx context.Context, lineage uuid.UUID) error {
	if c.lc == nil {
		return nil
	}
	lc := c.lc
	g, open := lc.j.History(lineage).Open()
	if !open {
		return nil
	}
	pub, _, err := c.deps(lineage)
	if err != nil {
		return err
	}
	if g.State != GenRevoking {
		if err := c.journal(Event{Type: EventGenerationRevoking, Lineage: lineage.String(), Generation: g.Generation.String()}); err != nil {
			return err
		}
	}
	lc.lmu.Lock()
	st := lc.rt(lineage)
	if st.state != StateUnreconciled {
		st.state, st.gen = StateRevoking, g
	}
	st.abortLocked()
	lc.lmu.Unlock()
	if err := c.retire(context.WithoutCancel(ctx), pub, lineage, g, FenceRevoke); err != nil {
		return err
	}
	lc.lmu.Lock()
	if st := lc.rt(lineage); st.state == StateRevoking {
		st.state, st.gen = StateInactive, GenerationRecord{}
	}
	lc.lmu.Unlock()
	return nil
}
