package engine

import (
	"context"
	"sort"
	"sync/atomic"
)

// cleat#3782. A parent that awaits a child suspends with the 30 s fallback wake. The child's completion wakes its parent in SQL (finalize_workflow_status:
// UPDATE the parent's next_wake_at WHERE status IN ('ready','suspended')), and a parent that is still `running` -- between its GetChildResult read and its own
// finalize commit -- matches no row. The child's settlement is durable in the child's row; only the notification was lost, and the parent then slept the fallback.
//
// The fix is a lock ordering in the parent's finalize transaction: when a segment ends `ready` on a child await, the finalize first share-locks the awaited rows that
// are this run's children, reads whether they are settled, and, after the procedure has written the parent `ready`, sets next_wake_at to now when they are. A child
// that commits first is seen settled; one in flight is waited for; one that starts after the lock waits for the parent's commit, and its own wake then finds the
// parent `ready`.

// ChildWake names the child runs a suspension is waiting on. It is empty for every suspension that is not a child await.
type ChildWake struct {
	// RunIDs are the awaited runs, sorted and de-duplicated: the order the locking read takes them in.
	RunIDs []string
	// All is true when the suspension wakes only when EVERY run in RunIDs is settled (await_all_children); false when ANY one settled is enough.
	All bool
}

// newChildWake sorts and de-duplicates ids and drops empty ones.
func newChildWake(ids []string, all bool) ChildWake {
	out := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Strings(out)
	return ChildWake{RunIDs: out, All: all}
}

type childWakeKey struct{}

// childWakeState is what WithChildWakeOf attaches: the set, and whether the last finalize attempt moved the parent's wake to now.
type childWakeState struct {
	w     ChildWake
	fired atomic.Bool
}

// WithChildWakeOf returns ctx carrying sr's ChildWake for the store's finalize, or ctx unchanged when sr is nil, when its set is empty, or when the segment
// suspended on an event-write failure: the write-failure backoff owns that wake, and a wake-now would hot-loop a failing write.
func WithChildWakeOf(ctx context.Context, sr *SuspendResult) context.Context {
	if sr == nil || sr.EventWriteFailure != "" || len(sr.ChildWake.RunIDs) == 0 {
		return ctx
	}
	return context.WithValue(ctx, childWakeKey{}, &childWakeState{w: sr.ChildWake})
}

// ChildWakeFired reports whether the last finalize attempt made under ctx moved the parent's next_wake_at to now because an awaited child was already settled.
// The worker then nudges its own claim loop at once. False for a ctx WithChildWakeOf returned unchanged.
func ChildWakeFired(ctx context.Context) bool {
	st, ok := ctx.Value(childWakeKey{}).(*childWakeState)
	return ok && st.fired.Load()
}

// childWakeFrom returns the set a finalize should check, or false when there is none.
func childWakeFrom(ctx context.Context) (ChildWake, bool) {
	st, ok := ctx.Value(childWakeKey{}).(*childWakeState)
	if !ok {
		return ChildWake{}, false
	}
	return st.w, true
}

// setChildWakeFired records the outcome of one finalize attempt; a retried attempt starts from false.
func setChildWakeFired(ctx context.Context, fired bool) {
	if st, ok := ctx.Value(childWakeKey{}).(*childWakeState); ok {
		st.fired.Store(fired)
	}
}

// childWakeDue decides, from what the locking read saw, whether the parent should wake now. status holds the status of each awaited run that is this run's child;
// superseded[id] is true when another run names id as continued_from. A run that is absent, not settled, or superseded is not settled: this is never wider than
// GetChildResult's Completed (which follows the chain to its last run), or the parent would wake, read a pending child and suspend again in a loop.
func childWakeDue(w ChildWake, status map[string]string, superseded map[string]bool) bool {
	if len(w.RunIDs) == 0 {
		return false
	}
	for _, id := range w.RunIDs {
		st, ok := status[id]
		settled := ok && isSettledStatus(st) && !superseded[id]
		if w.All && !settled {
			return false
		}
		if !w.All && settled {
			return true
		}
	}
	return w.All
}

// childWakeQueries is one dialect's three statements; lockAwaitedChildren drives them.
type childWakeQueries struct {
	// ownChildren returns which of ids are this run's children. A plain read: no lock on any dialect, so a run that is not this run's child is never locked.
	ownChildren func(ids []string) ([]string, error)
	// lockStatuses share-locks those rows by primary key, in id order, and returns their status.
	lockStatuses func(ids []string) (map[string]string, error)
	// continuedFrom returns those of ids that another run names as continued_from.
	continuedFrom func(ids []string) (map[string]bool, error)
}

// lockAwaitedChildren runs the three statements and answers whether the parent is due to wake now.
func lockAwaitedChildren(w ChildWake, q childWakeQueries) (bool, error) {
	own, err := q.ownChildren(w.RunIDs)
	if err != nil || len(own) == 0 {
		return false, err
	}
	// All needs every awaited run to be this run's child; a missing one can never be settled, so there is nothing to wait for.
	if w.All && len(own) != len(w.RunIDs) {
		return false, nil
	}
	sort.Strings(own)
	status, err := q.lockStatuses(own)
	if err != nil {
		return false, err
	}
	var settled []string
	for _, id := range own {
		if st, ok := status[id]; ok && isSettledStatus(st) {
			settled = append(settled, id)
		}
	}
	superseded := map[string]bool{}
	if len(settled) > 0 {
		if superseded, err = q.continuedFrom(settled); err != nil {
			return false, err
		}
	}
	return childWakeDue(w, status, superseded), nil
}

// chunkIDs splits ids into slices of at most n, in order.
func chunkIDs(ids []string, n int) [][]string {
	var out [][]string
	for len(ids) > n {
		out = append(out, ids[:n])
		ids = ids[n:]
	}
	if len(ids) > 0 {
		out = append(out, ids)
	}
	return out
}
