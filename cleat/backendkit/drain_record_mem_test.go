package backendkit

import (
	"context"
	"slices"
	"sync"
)

// memDrainRecord is the test-only in-memory drain record: Checkpoint, Flip and Finish under one mutex, as design
// :1026-1053 says the app's record does under the lock on the drain's row. Every case test of the S5 helpers uses it.
//
// Checkpoint refuses, in this order, and changes nothing when it does:
//  1. inc < 0, or inc == 0 with add, settle or auth → ErrInvalidDrainOptions;
//  2. add, settle or auth on a record whose Incarnation is still 0 → ErrDrainUnbound (only a bind-only call binds);
//  3. a bound record and inc > 0 ≠ the bound one → ErrTenantReplaced;
//  4. a state other than "draining", the read form included → ErrDrainAbandoned.
//
// Then it binds, unions add (every add increments that reference's Gen, a pending one included), settles each ack only
// at the reference's current Gen, and records an authorization. It returns a deep copy.
type memDrainRecord struct {
	mu    sync.Mutex
	rec   DrainRecord
	calls []memCall
	hold  chan struct{}
}

// memCall is one Checkpoint's arguments and result, in call order.
type memCall struct {
	Inc    int64
	Add    []ScheduleRef
	Settle []ScheduleAck
	Auth   *Authorization
	Rec    DrainRecord
	Err    error
}

func newMemDrainRecord() *memDrainRecord {
	return &memDrainRecord{rec: DrainRecord{State: "draining"}}
}

// holdNext makes the next Checkpoint call wait, BEFORE it takes the record's lock, until the returned release is
// called: one call delivered late (case (o2)).
func (m *memDrainRecord) holdNext() (release func()) {
	ch := make(chan struct{})
	m.mu.Lock()
	m.hold = ch
	m.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

// log returns the calls so far.
func (m *memDrainRecord) log() []memCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

func (m *memDrainRecord) Checkpoint(ctx context.Context, drainID string, inc int64, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) (DrainRecord, error) {
	m.mu.Lock()
	h := m.hold
	m.hold = nil
	m.mu.Unlock()
	if h != nil {
		select {
		case <-h:
		case <-ctx.Done():
			return DrainRecord{}, ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, err := m.checkpointLocked(inc, add, settle, auth)
	m.calls = append(m.calls, memCall{Inc: inc, Add: slices.Clone(add), Settle: slices.Clone(settle), Auth: memCopyAuth(auth), Rec: rec, Err: err})
	return rec, err
}

func (m *memDrainRecord) checkpointLocked(inc int64, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) (DrainRecord, error) {
	writes := len(add) > 0 || len(settle) > 0 || auth != nil
	switch {
	case inc < 0, inc == 0 && writes:
		return DrainRecord{}, ErrInvalidDrainOptions
	case writes && m.rec.Incarnation == 0:
		return DrainRecord{}, ErrDrainUnbound
	case inc > 0 && m.rec.Incarnation != 0 && inc != m.rec.Incarnation:
		return DrainRecord{}, ErrTenantReplaced
	case m.rec.State != "draining":
		return DrainRecord{}, ErrDrainAbandoned
	}
	if inc > 0 && m.rec.Incarnation == 0 {
		m.rec.Incarnation = inc
	}
	for _, ref := range add {
		i := m.index(ref)
		if i < 0 {
			m.rec.Saved = append(m.rec.Saved, ref)
			m.rec.Gens = append(m.rec.Gens, ScheduleGen{Ref: ref})
			i = len(m.rec.Gens) - 1
		}
		m.rec.Gens[i].Gen++
	}
	for _, ack := range settle {
		if i := m.index(ack.Ref); i >= 0 && ack.Gen == m.rec.Gens[i].Gen {
			m.rec.Gens[i].SettledGen = ack.Gen
		}
	}
	if auth != nil {
		m.rec.SuspendAuthorized = true
		if auth.Fence == nil {
			m.rec.Unfenced = true
			m.rec.AuthorizedWait = max(m.rec.AuthorizedWait, auth.Wait)
		} else {
			m.rec.Fenced = true
		}
		if auth.Route == drainRouteDrop {
			m.rec.LastDrop = memCopyAuth(auth)
		}
	}
	return memCopyRecord(m.rec), nil
}

func (m *memDrainRecord) index(ref ScheduleRef) int {
	return slices.IndexFunc(m.rec.Gens, func(g ScheduleGen) bool { return g.Ref == ref })
}

// Flip takes draining→restoring, idempotently, and returns the record.
func (m *memDrainRecord) Flip(ctx context.Context, drainID string) (DrainRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rec.State == "draining" {
		m.rec.State = "restoring"
	}
	return memCopyRecord(m.rec), nil
}

// Finish sets the final state.
func (m *memDrainRecord) Finish(ctx context.Context, drainID, state string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rec.State = state
	return nil
}

// snapshot is the record as it stands, without a Checkpoint call (so without a log entry).
func (m *memDrainRecord) snapshot() DrainRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return memCopyRecord(m.rec)
}

func memCopyAuth(a *Authorization) *Authorization {
	if a == nil {
		return nil
	}
	c := *a
	if a.Fence != nil {
		f := *a.Fence
		c.Fence = &f
	}
	return &c
}

func memCopyRecord(r DrainRecord) DrainRecord {
	r.Saved = slices.Clone(r.Saved)
	r.Gens = slices.Clone(r.Gens)
	r.LastDrop = memCopyAuth(r.LastDrop)
	return r
}

// memOptions is DrainOptions wired to the record.
func (m *memDrainRecord) options(id string) DrainOptions {
	return DrainOptions{DrainID: id, Checkpoint: m.Checkpoint}
}
