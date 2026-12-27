package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// Until cleat#4426 every Go run was charged the table's 24 MiB, fixed at claim time. Since then a core module is charged the linear memory read at its wait plus
// residentStoreAllowance, and a component still gets the table.
//
// Residency: a wait that cannot be answered yet may PARK, holding the run on its worker until the wait is due, instead of suspending it and replaying
// it on a later claim (cleat#4162; the design and the measurements behind every default here are docs/design/resident-suspended-runs.md). The choice
// is parkOrSuspend's (park.go); this file is the wake source it asks.
//
// EVERYTHING HERE IS A REFUSAL BY DEFAULT. A refusal is always safe: the wait suspends exactly as it does today, so the worst a wrong number in this file
// can do is park less than it could. What it must never do is park something it cannot get back, which is why the set is closed by a drain, why a park
// ends on its context, and why a language with no measured cost is not admitted at all.
//
// WHAT IS AND IS NOT MEASURED, because the defaults below are only as good as these:
//   - the memory of a held instance is measured for MINIMAL guests, not for real workflows: Go in design section 9a, Python and C# in WS-cleat1's component-held-
//     instances measurement (2026-11-20, cleat-internal/measurements/component-held-instances-2026-11-20/README.md, arm64 only). Go, Python and C# are admitted. Each
//     figure below is the measured one ROUNDED UP to a whole MiB, and the more expensive of the measured guests where there were two. What a guest ALLOCATES before it
//     blocks is not in any TABLE figure (which charges components; a core module's charge is read at its wait and includes it, cleat#4426) and adds on top roughly one for one (measured: a guest that touched 64 MiB cost 64 MiB more, in both Python and C#), so a table
//     entry is a floor for a guest that does real work, never a ceiling.
//   - the replay cost model (a fixed start-up of 0.44 to 0.67 s per claim) is measured; the cost PER EVENT is not, so it defaults to zero and the
//     multiplier has no effect until it is. With the defaults the window is the floor.
//   - the 10x multiplier, the 10 s floor and the 5 min cap are a starting point, not measurements. Tuning them on real workflows is cleat#4187.

// residentStoreAllowance is what a held core module is charged on top of its measured linear memory: the wasmtime store, the engine session and the blocked host
// call's native thread (cleat#4426). It is the 1 MiB the table's Python and C# lines carry. Measured 2026-12-14 on linux/arm64 for held Go runs (docs/benchmarks/resident-measured-charge/README.md): the summed
// charge was 3.6 MiB (idle) to 4.0 MiB (16 MiB held) per run ABOVE the increase in Pss, because memory.size counts pages the guest never touched, so the allowance was not what covered the
// store and session there. That is one platform and an engine test process, not a worker daemon, and x86-64 is unmeasured.
const residentStoreAllowance = 1 << 20

// defaultResidentInstanceBytes is what admitting one held instance of a language is charged against the resident-memory budget. A language absent
// from this table is REFUSED: there is no figure for it, and "unknown, so probably small" is the wrong way to fail. Java, Rust and JavaScript have no figure.
var defaultResidentInstanceBytes = map[string]uint64{
	// design section 9a: 2.5 MiB for a minimal Go guest and 19.6 MiB after the guest had allocated and dropped about 256 MiB. Rounded up from the second.
	"go": 24 << 20,
	// The rule for every language is the one Go's line already follows: the measured figure after a guest has allocated and dropped about 256 MiB, rounded up, because a too-high
	// charge can only make residency park less. The pattern is the stage-0 probe's (design section 9a): 4 MiB chunks, one byte written per 4 KiB page, each kept in a static until the
	// next replaces it, then dropped. Re-measured 2026-11-23 on the fixed builds, held through the real residency path, Pss, a fit over N = 4 to 16, two repetitions, the held
	// count read from the set and equal to N in every row (raw rows: feature/resident-memory-percent-design, testdata/heldmem/raw/churn/).
	//
	// Python: 9.5 MiB after that churn (1.3 with none, once a component is built with the dense data segments of cleat#4387; 12.1 before it). Plus 1 MiB for the store and the
	// session, 10.5, rounded up to 11. THE CAVEAT: a component built BEFORE cleat#4387 costs about 8 MiB more, and the engine cannot tell the two apart from the bytes;
	// --memory-soft-limit, which reads the cgroup's real use, is what catches it.
	"python": 11 << 20,
	// C#: about 33 MiB after stage-0 churn and 17 MiB idle, from the arm64 Pss fit over N=4,8,16,32 using 8 MiB segments and
	// GCConserveMemory=9 (cleat#4440, docs/benchmarks/csharp-gc-options.md). Add 1 MiB for the store and session and round up to 34.
	// Older 8 MiB builds and builds that opt out still cost about 57 MiB after churn. Builds predating cleat#4386 can cost about 65 MiB.
	// The table charges these builds as C# too. Rebuild components and use the worker's memory soft limit to guard actual usage.
	// What is NOT in any of these TABLE figures (which charge components; a core module's charge is read at its wait and includes it, cleat#4426) is LIVE data: wasm memory never shrinks and 1 MiB held costs about 1 MiB (measured), so a guest that once held 100 MiB keeps it, which is a
	// property of the workflow and which no per-language figure can know. Smaller garbage does not grow an instance: 256 MiB dropped as 16 KiB or 1 MiB blocks, at once, left C# at 16.8 and
	// Python at 1.3 to 2.4. So every figure is for a guest that churns LARGE objects and never a ceiling for one that holds a lot.
	"csharp": 34 << 20,
}

// WHAT IS DELIBERATELY NOT CHARGED: the compiled component. WS-cleat1 measured a per-process fixed cost for Python (+493 to +510 MiB) and C# (+81 MiB), and an earlier
// version of this file charged it to the budget once per distinct component. It was removed, on the coordinator's reading and the code's: compiled components live in an
// LRU cache (componentCache, cleat#3748) that holds them whether or not anything is held, so a worker that ran the workflow at all already carries that memory and holding
// does not add it, and the measured figure also contained the Go runtime and wasmtime baseline, which holding obviously does not add either. Charging it made the default
// budget refuse a second Python definition (512 MiB each against a default of about 860 MiB) for memory the worker was already using. It belongs to the worker's own
// memory guard (--memory-soft-limit), not to this budget. NOT MEASURED, and so not charged: that a held instance PINS a compiled component the LRU would otherwise have
// evicted (an instance holds its code alive, so it can); if that is measured to matter, charge that part and only that part.

// Why a wait was not parked, and why a parked run was sent back. They are metric label values and are read by tests, so they are constants.
const (
	residentRefusedKind     = "kind"           // a kind with no wake source here (only timers and store-driven waits have one), or a store-driven wait that carries no Recheck
	residentRefusedLanguage = "language"       // no measured cost for this language
	residentRefusedWindow   = "window"         // due later than the window allows: parking it would hold the run for nothing
	residentRefusedCount    = "count"          // the resident-run limit is reached
	residentRefusedMemory   = "memory"         // admitting it would exceed the resident-memory budget
	residentRefusedPressure = "pressure"       // the worker is at or over its memory soft limit
	residentRefusedDraining = "draining"       // the worker is shutting down
	residentRefusedCode     = "code"           // the cache has already evicted the compiled code the run executes (see CodeCached)
	residentRefusedDeadline = "deadline"       // the run's own context (the wall-clock ceiling, the workflow deadline) ends at or before the wake
	residentEndedDeadline   = "deadline"       // the timer fired: the caller's clock decides whether the wait is over
	residentEndedCancelled  = "cancelled"      // the run's context ended while parked
	residentEndedEvicted    = "evicted"        // the set sent the run back (see the eviction reasons)
	residentEndedWoke       = "woke"           // a store-driven wait's recheck found a delivery (or a settlement): the call reads and consumes it
	residentEndedUpdate     = "update"         // a held resumable WaitForEvent slice's recheck found a pending update: its loop claims and takes it (cleat#4750)
	residentEndedRecheckErr = "recheck_failed" // a store-driven wait's recheck could not tell, so the hold ended as a refusal and the run suspends
)

// The results of one recheck, the label of cleat_resident_rechecks_total.
const (
	residentRecheckFound = "found"
	residentRecheckNone  = "none"
	residentRecheckError = "error"
)

// recheckKindUpdate is the KIND of the recheck a held resumable WaitForEvent slice runs against the update store (cleat#4750), the second series on
// cleat_resident_rechecks_total. It is deliberately NOT named with the residentRecheck prefix: TestEveryResidencyLabelValueTheEngineRecordsHasAStartUpZero collects
// the constants with that prefix as recheck RESULTS, and "update" is a kind, not a result — naming it that way would demand a {result="update"} series the engine
// never records. It shares its value with the wakeUpdate kind's name on purpose: both are "the update store", read by the same call.
const recheckKindUpdate = "update"

// The reasons a parked run is sent back, exported because the worker names them when it evicts.
const (
	ResidentEvictedShutdown = "shutdown" // the worker began draining
	ResidentEvictedPressure = "pressure" // the worker reached its memory hard limit
	ResidentEvictedCode     = "code"     // the cache evicted the compiled code under the run (EvictCode): a hold never outlives its code's cache entry
)

// ResidencyConfig is the whole policy. The zero value is OFF: MaxRuns is zero, so every wait suspends as it always has.
type ResidencyConfig struct {
	// MaxRuns is the most runs held at once. Zero turns residency off. It is deliberately small when it is on, because a parked instance holds an OS
	// thread (design 4.6: about one per instance) and the thread cost at larger counts was not measured.
	MaxRuns int
	// MemoryBudgetBytes bounds the sum of the per-instance charges of the runs held. Zero means MaxRuns times the dearest admitted language, which is the bound MaxRuns
	// already implies. That is the bound the TABLE's figures imply and nothing more (a Go core module is charged what it measured, up to the per-store limit plus 1 MiB, which can exceed the dearest table figure, so one run's charge is not bounded by it): the table is the cost of the RUNTIME, not of what a guest allocates before it blocks
	// (measured: that adds on top roughly one for one), so the default can still be exceeded by the real memory of real guests, which is what --memory-soft-limit is for;
	// it is NOT a promise that nothing is refused on memory, and it must not be read as one.
	MemoryBudgetBytes uint64
	// WindowFloor and WindowCap bound how far ahead a wait may be due and still be parked: window = clamp(ReplayMultiplier x estimated replay, floor, cap).
	WindowFloor, WindowCap time.Duration
	// ReplayMultiplier is how many times the cost of the replay a park saves a run is willing to spend holding it.
	ReplayMultiplier float64
	// ReplayFixed and ReplayPerEvent estimate what replaying the run would cost: fixed start-up plus a cost per recorded event. The first is
	// measured (0.44 to 0.67 s); the second is not and defaults to zero.
	ReplayFixed, ReplayPerEvent time.Duration
	// DeadlineMargin is how much room a wait must leave before a deadline that CANNOT be paused: a wait due at or after (deadline - margin) is refused. The run's own
	// limits (the workflow deadline and the ceiling) CAN be paused and are, for the hold (execution_limits.go), so this applies only to a deadline on a context the
	// caller supplied. The margin is for the late timer and for the run to come back as a suspension before that deadline; it is not for the work after the wake,
	// which restarts the run's own limits. Measured on real wasmtime, a MINIMAL guest, 120 samples: a hold ended by a cancel was back as a suspension in a median of
	// 0.3 ms, p90 about 1 ms and at most 9 ms (6.8 ms under -race) on a loaded machine, so 100 ms is about ten times the worst sample. It is not measured for a guest
	// with real defers or a large history.
	DeadlineMargin time.Duration
	// RecheckInterval is how often a held store-driven wait (a signal or a promise) asks the store whether what it waits for has arrived. The worker sets it to --poll, so on a dialect
	// with no NOTIFY a held run waits at most one interval for its signal. On Postgres the NOTIFY listener calls Nudge, which makes the recheck run at once, and this interval is the
	// backstop that finds what a lost nudge would. Zero means store-driven waits are not held, which is the safe reading of an unset field. Each recheck is one store read per held
	// run for a promise, or one per awaited name for a signal, bounded by MaxRuns; a held RESUMABLE WaitForEvent slice's recheck adds one read of the pending updates (cleat#4750).
	// It is not a claim check (that runs once, when the wait ends).
	RecheckInterval time.Duration
	// NudgeMinInterval is the least time between two rechecks of one held store-driven wait when a Nudge is what triggers them (the interval tick is not limited by it). Nudge is driven by
	// the worker's NOTIFY listener, whose channel carries EVERY dispatch wake-up (a start, a completion, a signal: eleven write paths), so without a floor a write-heavy database would
	// turn each held wait into one store read per write. A nudge that arrives inside the gap is not dropped: it is answered once, when the gap ends, so the wait is never more than this
	// late and never more than one read per gap. Zero means no floor.
	NudgeMinInterval time.Duration
	// InstanceBytes is the per-language charge for each held instance; nil means defaultResidentInstanceBytes.
	InstanceBytes map[string]uint64
	// Pressure reports the worker's memory pressure from 0 (under the soft limit) up to 1 (at the hard limit). A park is refused while it is above
	// zero. nil means no second guard, which only tests use.
	Pressure func() float64
	// Metrics receives the residency counters; nil records nothing.
	Metrics *prometheus.Metrics

	// clock is replaced in tests, so that no assertion depends on wall-clock time.
	clock residentClock
}

// DefaultResidencyConfig is the policy with residency OFF and every other number at its conservative default.
func DefaultResidencyConfig() ResidencyConfig {
	return ResidencyConfig{
		WindowFloor:      10 * time.Second,
		WindowCap:        5 * time.Minute,
		ReplayMultiplier: 10,
		ReplayFixed:      500 * time.Millisecond,
		DeadlineMargin:   100 * time.Millisecond,
		RecheckInterval:  500 * time.Millisecond, // the worker's --poll default
		NudgeMinInterval: 50 * time.Millisecond,
	}
}

// Validate refuses a policy that cannot mean what it says, at boot, where an operator reads it, and not as a silent refusal on every park.
func (c ResidencyConfig) Validate() error {
	switch {
	case c.MaxRuns < 0:
		return fmt.Errorf("resident run limit %d is negative", c.MaxRuns)
	case c.WindowFloor < 0 || c.WindowCap < 0:
		return fmt.Errorf("resident window floor %s and cap %s must not be negative", c.WindowFloor, c.WindowCap)
	case c.WindowCap < c.WindowFloor:
		return fmt.Errorf("resident window cap %s is below its floor %s", c.WindowCap, c.WindowFloor)
	case c.ReplayMultiplier <= 0:
		return fmt.Errorf("resident replay multiplier %g must be positive", c.ReplayMultiplier)
	case c.ReplayFixed < 0 || c.ReplayPerEvent < 0:
		return fmt.Errorf("resident replay cost estimates must not be negative")
	case c.DeadlineMargin < 0:
		return fmt.Errorf("resident deadline margin %s must not be negative", c.DeadlineMargin)
	case c.RecheckInterval < 0:
		return fmt.Errorf("resident recheck interval %s must not be negative", c.RecheckInterval)
	case c.NudgeMinInterval < 0:
		return fmt.Errorf("resident nudge interval %s must not be negative", c.NudgeMinInterval)
	}
	return nil
}

// window is how far ahead a wait of a run with eventCount recorded events may be due and still be parked.
func (c ResidencyConfig) window(eventCount int) time.Duration {
	if eventCount < 0 {
		eventCount = 0
	}
	est := c.ReplayFixed + time.Duration(eventCount)*c.ReplayPerEvent
	w := time.Duration(float64(est) * c.ReplayMultiplier)
	if w < c.WindowFloor {
		w = c.WindowFloor
	}
	if w > c.WindowCap {
		w = c.WindowCap
	}
	return w
}

// residentClock is the two things the set needs from time, so a test can fire a timer without waiting for one.
type residentClock interface {
	Now() time.Time
	// After returns a channel that receives when d has passed, and a function that releases the timer.
	After(d time.Duration) (<-chan time.Time, func())
}

type realResidentClock struct{}

func (realResidentClock) Now() time.Time { return time.Now() }
func (realResidentClock) After(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// ResidentSet is the worker's shared record of the runs it is holding. It decides admission and can send every run back; it never decides that a wait
// is OVER, which stays the caller's, by the clock (park.go).
type ResidentSet struct {
	cfg ResidencyConfig

	mu     sync.Mutex
	parked map[*residentSlot]struct{}
	bytes  uint64
	closed bool
	// codeCached, when set (AttachToCodeCache), says whether the compiled code with this identity is still in the cache. It is read under mu, in the same critical section
	// that parks a run, which is what closes the race EvictCode alone leaves open: the cache reports an eviction AFTER it releases its own lock, so either admission sees the
	// code gone and refuses, or the run is already parked when EvictCode takes mu and finds it. There is no lock inversion: nothing holds the cache's lock while taking mu.
	codeCached func(codeID string) bool
	// nudge is closed and replaced by Nudge, so every held store-driven wait that fetched it before its last recheck wakes at once (a broadcast; guarded by mu).
	nudge chan struct{}
}

type residentSlot struct {
	// workflowID is the recipient key: the workflow whose signal delivery a same-worker NudgeRun wakes.
	workflowID string
	// signalNudge is a private generation for a held signal wait, guarded by ResidentSet.mu.
	signalNudge chan struct{}
	bytes       uint64
	// codeKey is the identity of the code the run executes (ResidentRunInfo.CodeKey); empty means unknown, which EvictCode never matches.
	codeKey string
	// evict is closed exactly once, by evictAll, to send the run back; reason says why.
	evict  chan struct{}
	reason string
}

// NewResidentSet builds the set. It validates the policy, so a bad one fails where it is configured.
func NewResidentSet(cfg ResidencyConfig) (*ResidentSet, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.InstanceBytes == nil {
		cfg.InstanceBytes = defaultResidentInstanceBytes
	}
	if cfg.clock == nil {
		cfg.clock = realResidentClock{}
	}
	if cfg.MemoryBudgetBytes == 0 && cfg.MaxRuns > 0 {
		var dearest uint64
		for _, b := range cfg.InstanceBytes {
			if b > dearest {
				dearest = b
			}
		}
		cfg.MemoryBudgetBytes = dearest * uint64(cfg.MaxRuns)
	}
	// The budget is a fixed fact of the set, so it is recorded once here and the charged figure moves with each hold (cleat#4377).
	if m := cfg.Metrics; m != nil && cfg.MaxRuns > 0 && cfg.MemoryBudgetBytes > 0 {
		m.AddResidentMemoryBudget(context.Background(), int64(cfg.MemoryBudgetBytes))
		// And every series it can emit at 0, so a worker that has held nothing says so instead of leaving the series out (cleat#4474).
		m.StartResidentSeriesAtZero(context.Background(), residentStartUpSeries())
	}
	return &ResidentSet{cfg: cfg, parked: map[*residentSlot]struct{}{}, nudge: make(chan struct{})}, nil
}

// residentStartUpSeries is every series the residency counters can emit, by the label values resident.go records. It is what a set with residency on starts at zero. The pairs are the
// ones a wait can actually produce, not a cross product: only a timer and a store-driven wait (signal or promise) can be held, so only they have outcomes; only a store-driven wait is
// rechecked, so only it can end "woke" or "recheck_failed"; and a kind with no wake source is refused for its kind and for nothing else. A pair left out would reappear as the gap this
// exists to close, so TestEveryResidencyLabelValueTheEngineRecordsHasAStartUpZero reads the constants above and fails on a value that is in none of these lists.
func residentStartUpSeries() prometheus.ResidentSeries {
	var s prometheus.ResidentSeries
	timer, signal, promise := wakeTimer.String(), wakeSignal.String(), wakePromise.String()
	for _, outcome := range []string{residentEndedDeadline, residentEndedCancelled, residentEndedEvicted} {
		s.Parks = append(s.Parks, [2]string{timer, outcome}, [2]string{signal, outcome}, [2]string{promise, outcome})
	}
	s.Parks = append(s.Parks, [2]string{signal, residentEndedWoke}, [2]string{signal, residentEndedUpdate}, [2]string{signal, residentEndedRecheckErr})
	s.Parks = append(s.Parks, [2]string{promise, residentEndedWoke}, [2]string{promise, residentEndedRecheckErr})
	for _, reason := range []string{residentRefusedLanguage, residentRefusedWindow, residentRefusedCount, residentRefusedMemory, residentRefusedPressure, residentRefusedDraining, residentRefusedCode, residentRefusedDeadline} {
		s.Refusals = append(s.Refusals, [2]string{timer, reason}, [2]string{signal, reason}, [2]string{promise, reason})
	}
	s.Refusals = append(s.Refusals, [2]string{signal, residentRefusedKind}, [2]string{promise, residentRefusedKind})
	for _, kind := range []wakeKind{wakeChild, wakeUpdate} {
		s.Refusals = append(s.Refusals, [2]string{kind.String(), residentRefusedKind})
	}
	for _, result := range []string{residentRecheckFound, residentRecheckNone, residentRecheckError} {
		s.Rechecks = append(s.Rechecks, [2]string{signal, result}, [2]string{promise, result})
		// The update read a held resumable WaitForEvent slice runs (cleat#4750): its own kind, the same three results.
		s.Rechecks = append(s.Rechecks, [2]string{recheckKindUpdate, result})
	}
	s.Evictions = []string{ResidentEvictedShutdown, ResidentEvictedPressure, ResidentEvictedCode}
	return s
}

// DearestResidentInstanceBytes is the largest per-language charge in the default table. The worker uses it for the one case with no better number: a host whose memory
// it cannot read, where the budget falls back to a few runs of the dearest language instead of a share of a size it does not know (cleat#4377).
func DearestResidentInstanceBytes() uint64 {
	var dearest uint64
	for _, b := range defaultResidentInstanceBytes {
		if b > dearest {
			dearest = b
		}
	}
	return dearest
}

// Enabled says whether the set will ever park anything.
func (s *ResidentSet) Enabled() bool { return s != nil && s.cfg.MaxRuns > 0 }

// Len is how many runs are held now.
func (s *ResidentSet) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.parked)
}

// Drain sends every held run back and refuses every park from now on. It is idempotent and is what a worker calls when it starts to shut down: a run
// that is parked is in flight, so a drain that waited for it would wait for its wake.
func (s *ResidentSet) Drain() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.EvictAll(ResidentEvictedShutdown)
}

// EvictAll sends every held run back, and leaves the set open for new parks. A run sent back suspends as a refusal would have: nothing is lost, the
// next claim replays it.
func (s *ResidentSet) EvictAll(reason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	for slot := range s.parked {
		if slot.reason == "" {
			slot.reason = reason
			close(slot.evict)
		}
	}
	s.mu.Unlock()
}

// EvictCode sends back every held run whose code is cached under key, and leaves the set open. It is called when the compiled-code cache evicts that key
// (wasmtimeBackend.OnModuleEvicted): a held instance refcounts the code it runs, so without this a hold would keep alive code the cache had decided to free, up to
// --resident-max-runs times the size of a compiled component (about 500 MiB for Python) of memory no bound accounts for. A run sent back suspends as a refusal would
// have, nothing is lost, and the next claim replays it (which recompiles the code). Holds therefore never outlive their code's cache entry.
func (s *ResidentSet) EvictCode(key string) {
	if s == nil || key == "" {
		return
	}
	s.mu.Lock()
	for slot := range s.parked {
		if slot.codeKey == key && slot.reason == "" {
			slot.reason = ResidentEvictedCode
			close(slot.evict)
		}
	}
	s.mu.Unlock()
}

// AttachToCodeCache connects the set to a backend's compiled-code cache, so that when the cache evicts code every held run of it is sent back (EvictCode). It reports
// whether the backend has a cache to attach to: a backend that is not the wasmtime one, or a build without cgo, has none and nothing is lost by that (nothing is held
// there). It is a method, and not three lines in the worker's main, so that the end-to-end row exercises the same wiring the worker uses.
func (s *ResidentSet) AttachToCodeCache(backend any) bool {
	h, ok := backend.(interface {
		OnModuleEvicted(func(string))
		CodeCached(string) bool
	})
	if !ok {
		return false
	}
	s.mu.Lock()
	s.codeCached = h.CodeCached
	s.mu.Unlock()
	h.OnModuleEvicted(s.EvictCode)
	return true
}

// ResidentRunInfo is what the set needs to know about one run to decide on it.
type ResidentRunInfo struct {
	WorkflowID string
	// CodeKey is the identity of the run's compiled code (CodeID of its wasm bytes); EvictCode matches on it. With no cache attached it is not consulted. WITH one attached an
	// empty CodeKey is REFUSED, not skipped: a run that names no code can never be sent back by an eviction, so holding it would be a pin nothing could see. The worker always sets it.
	CodeKey string
	// Language is the guest's language as its metadata declares it; only a language with a measured cost is admitted.
	Language string
	// EventCount is how many events the run's history held when it was claimed, which is what the replay estimate is made from.
	EventCount int
	// ClaimCheck reports whether the store still has this execution assigned to this worker: nil if it does, an error if it does not OR if that could not be
	// established. It is run every time a held run is about to go back to its guest (parkOrSuspend), because a terminate, a cancel or a reclaim made while the
	// run was held is otherwise learned only at the next heartbeat, and in the meantime the guest could act: measured on a real worker, a run terminated while
	// held reached its next outbound call, which a suspended run cannot. REQUIRED: WithResidency installs no wake source for a handle without one.
	ClaimCheck func(ctx context.Context) error
	// PublishState writes the run's query state to the store WITHOUT ending its segment, and is called at HOLD ADMISSION (parkOrSuspend), just before the run is held, whenever the
	// run has query state the store does not yet hold. A held run never returns to the worker, and the worker writes query state only when an execution returns, so without this
	// a client asking what the run is doing sees nothing it set before its wait, for the whole hold (cleat#4162, the AI agent platform scenario). An error REFUSES the hold: the
	// run suspends instead, and a suspension writes the state. nil means the handle cannot publish: a run with NO query state is still held (there is nothing to publish), and
	// a run WITH some is refused, so an omission fails closed and never silent.
	PublishState func(ctx context.Context, state map[string]string) error
	// MarkHeld and ClearHeld (cleat#4275) record in the store that this run is held, and clear it. MarkHeld is called at hold admission, after PublishState, and an error REFUSES the
	// hold. ClearHeld is called when a hold ends, before ClaimCheck, and an error suspends the run instead of resuming it. Both fenced on the run's claim by the store. Either nil, or
	// only one of the two set, means the run is held with no marker, which is the safe reading: it is reclaimed at the ordinary window.
	MarkHeld  func(ctx context.Context) error
	ClearHeld func(ctx context.Context) error
	// HoldAdmitted and HoldEnded (cleat#4684) tell the worker when a run stops and starts counting against its executing limit. HoldAdmitted is called once, after the hold is
	// admitted (the run is in the set). HoldEnded is then called EXACTLY once however the hold ends, after the run has left the set and BEFORE its limits restart. With woke=true
	// (parkWoke or parkDeadline) it may block until the worker has an executing slot, and an error sends the run back: it suspends, at the cost of one replay. With woke=false
	// (evicted, drained, cancelled, recheck failed) it does not block and its error is ignored. Set both or neither: a handle with only one of them set calls neither, so a count
	// can never be raised without being lowered. Independent of MarkHeld/ClearHeld, which a worker with the fast path off leaves nil.
	HoldAdmitted func()
	HoldEnded    func(ctx context.Context, woke bool) error
}

// ResidentRun is one run's handle on the set: it is the engine's wakeSource for that run, and carries what Wait does not receive.
type ResidentRun struct {
	set  *ResidentSet
	info ResidentRunInfo
}

// ForRun returns the wake source for one run, or nil when residency is off, which is exactly "no wait parks".
func (s *ResidentSet) ForRun(info ResidentRunInfo) *ResidentRun {
	if !s.Enabled() {
		return nil
	}
	return &ResidentRun{set: s, info: info}
}

// Wait parks the run until the wait is over, the run's context ends, or the set sends it back. A timer ends when it is due. A store-driven wait (a signal or a promise) ends when
// its Recheck finds what it waits for, or at its deadline. The other kinds have no wake source here, and a kind that can be requested but cannot be woken is refused, never parked.
func (r *ResidentRun) Wait(ctx context.Context, req parkRequest) parkOutcome {
	s := r.set
	refuse := func(reason string) parkOutcome {
		if m := s.cfg.Metrics; m != nil {
			m.RecordResidentRefusal(ctx, req.Kind.String(), reason)
			// What the replay after this refusal will least re-read (cleat#5049); once per decision, because every refusal goes through this closure.
			if r.info.EventCount > 0 {
				m.RecordResidentRefusedHistoryEvents(ctx, req.Kind.String(), reason, int64(r.info.EventCount))
			}
		}
		return parkRefused
	}
	// A store-driven wait is woken by a store write, so it is held only if the call supplied the read that finds the write and the set knows how often to run it. Held without one, it would
	// sit until its deadline, which is the latency regression these kinds exist to avoid.
	//
	// Every wakePromise request that reaches admission carries a Recheck: the one literal that does not — the invented-deadline await in AwaitPromise's replay-frontier branch — is
	// consumed only by s.suspendFor and never asks the source (the sweep pins that). So the nil-Recheck half of this gate doubles as the backstop that keeps an invented-deadline
	// request unholdable if it is ever routed here.
	isStoreDriven := req.Kind == wakeSignal || req.Kind == wakePromise
	if !isStoreDriven && req.Kind != wakeTimer {
		return refuse(residentRefusedKind)
	}
	if isStoreDriven && (req.Recheck == nil || s.cfg.RecheckInterval <= 0) {
		return refuse(residentRefusedKind)
	}
	cost, ok := s.cfg.InstanceBytes[r.info.Language]
	if !ok {
		return refuse(residentRefusedLanguage)
	}
	// A core module is charged what it measured at this wait (parkRequest.MemoryBytes) and not its language's table figure; only a core-module wait sets the size, so a
	// component, whatever language it declares, keeps the table (cleat#4426).
	if req.MemoryBytes > 0 {
		cost = req.MemoryBytes + residentStoreAllowance
	}
	// The clock decides, and a wait already due has nothing to park for.
	remaining := time.UnixMilli(req.DeadlineMs).Sub(s.cfg.clock.Now())
	if remaining <= 0 {
		return parkDeadline
	}
	if remaining > s.cfg.window(r.info.EventCount) {
		return refuse(residentRefusedWindow)
	}
	if s.cfg.Pressure != nil && s.cfg.Pressure() > 0 {
		return refuse(residentRefusedPressure)
	}

	// The run's own wall-clock limits (the workflow deadline and the ceiling) are PAUSED for the hold and restarted when it ends, as a suspension and its
	// resume would give the next segment fresh ones (execution_limits.go). A limit that has already ended, or whose timer is firing, cannot be paused and the
	// run is not held: the expiry is on its way, and a hold would end in "execution timed out" where a suspension would not.
	resume, ok := pauseExecutionLimits(ctx)
	if !ok {
		return refuse(residentRefusedDeadline)
	}
	// What is left in ctx.Deadline() now is a deadline that CANNOT be paused (a caller's own context). A wait due within DeadlineMargin of it is refused: the
	// hold would end in the same timeout. Compared as absolute wall-clock instants; one due at or after (deadline - margin) is refused, so only a deadline
	// strictly later than wake + margin leaves the run room to come back as a suspension. The margin is measured (see DeadlineMargin).
	if dl, ok := ctx.Deadline(); ok && !dl.After(time.UnixMilli(req.DeadlineMs).Add(s.cfg.DeadlineMargin)) {
		resume(false)
		return refuse(residentRefusedDeadline)
	}

	slot := &residentSlot{bytes: cost, codeKey: r.info.CodeKey, evict: make(chan struct{})}
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		resume(false)
		return refuse(residentRefusedDraining)
	case len(s.parked) >= s.cfg.MaxRuns:
		s.mu.Unlock()
		resume(false)
		return refuse(residentRefusedCount)
	case s.bytes+cost > s.cfg.MemoryBudgetBytes:
		s.mu.Unlock()
		resume(false)
		return refuse(residentRefusedMemory)
	case s.codeCached != nil && (r.info.CodeKey == "" || !s.codeCached(r.info.CodeKey)):
		// The code was evicted while this run was still executing, so EvictCode had no slot to reach; or the run names no code at all, or code the cache cannot place, and EvictCode could
		// never reach it either. Holding any of them would pin code the cache decided to free, invisibly. A refused hold suspends as with residency off: it costs one replay, not
		// correctness, so refusing is the cheap direction and a silent pin is the expensive one.
		s.mu.Unlock()
		resume(false)
		return refuse(residentRefusedCode)
	}
	if req.Kind == wakeSignal && r.info.WorkflowID != "" {
		slot.workflowID = r.info.WorkflowID
		slot.signalNudge = make(chan struct{})
	}
	s.parked[slot] = struct{}{}
	s.bytes += cost
	s.mu.Unlock()
	// The set's own clock, so a fake one decides the recorded hold duration too (cleat#5049).
	heldAt := s.cfg.clock.Now()
	if m := s.cfg.Metrics; m != nil {
		m.AddResidentRuns(ctx, 1)
		m.AddResidentMemoryCharged(ctx, int64(cost))
	}
	gated := r.info.HoldAdmitted != nil && r.info.HoldEnded != nil
	admitted, endedHold := false, false
	if gated {
		// A safety net, not the path: a panic between here and the HoldEnded call below (a store-driven wait's Recheck is store code) must not leave the worker's held count raised for
		// the rest of the process, which would make it over-claim by one for ever. Installed BEFORE HoldAdmitted and armed only once it has returned, so a panic inside
		// HoldAdmitted cannot lower a count it never raised.
		defer func() {
			if admitted && !endedHold {
				endedHold = true
				_ = r.info.HoldEnded(context.Background(), false)
			}
		}()
		r.info.HoldAdmitted()
		admitted = true
	}

	outcome, ended := parkRefused, residentEndedCancelled
	if isStoreDriven {
		outcome, ended = r.holdForRecheck(ctx, req, slot, remaining)
	} else {
		fired, release := s.cfg.clock.After(remaining)
		defer release()
		select {
		case <-fired:
			outcome, ended = parkDeadline, residentEndedDeadline
		case <-ctx.Done():
		case <-slot.evict:
			ended = residentEndedEvicted
		}
	}

	s.mu.Lock()
	delete(s.parked, slot)
	s.bytes -= cost
	reason := slot.reason
	s.mu.Unlock()
	// The set's gauges and the hold's record come down WITH the set's own counts, before the gate (cleat#4684): a run waiting at the gate is no longer in the set and no longer
	// charged to its budget. Its instance is still live, which is a risk the worker's docs name, not something these gauges say.
	if m := s.cfg.Metrics; m != nil {
		m.AddResidentRuns(ctx, -1)
		m.AddResidentMemoryCharged(ctx, -int64(cost))
		m.RecordResidentPark(ctx, req.Kind.String(), ended)
		m.RecordResidentHoldDuration(ctx, req.Kind.String(), ended, s.cfg.clock.Now().Sub(heldAt))
		if ended == residentEndedEvicted {
			m.RecordResidentEviction(ctx, reason)
			if r.info.EventCount > 0 {
				m.RecordResidentEvictedHistoryEvents(ctx, reason, int64(r.info.EventCount))
			}
		}
	}
	if gated {
		// The wake gate (cleat#4684): a run whose wait ended with a wake blocks here until the worker has an executing slot for it. It is BEFORE resume(true), so the wait for a slot
		// is not charged to the limits that restart there. An error, or a context that ended, sends the run back (parkRefused: it suspends, one replay), never a resume.
		woke := outcome == parkWoke || outcome == parkWokeUpdate || outcome == parkDeadline
		endedHold = true // BEFORE the call: a panic inside HoldEnded must not make the backstop lower the count a second time
		if err := r.info.HoldEnded(ctx, woke); woke && err != nil {
			outcome = parkRefused
		}
	}
	// However the hold ended, the segment it was in is over: restart the limits (and the fence), so that the work after the wake, or the unwind of a run that
	// was sent back, has a segment's worth of time and not what was left when the run was paused.
	resume(true)
	return outcome
}

// Nudge makes every held store-driven wait (signal or promise) recheck the store NOW instead of at its next interval tick. It is a hint and never the correctness path: the interval recheck still finds whatever a
// missed nudge would have, so a nudge that is lost, early or spurious costs at most one extra store read. It carries no payload and names no run, because the NOTIFY that drives it
// carries none (pg_notify with an empty payload): it wakes every held store-driven wait on this worker, and each one asks its own store question and goes back to holding if the
// answer is no. It is shared for free with promise waits: ResolvePromise sends a pgNotify (store_promises.go), and the worker's listener nudges the set (cmd/cleat-worker/main.go).
// A nudge changes nothing else about a hold: a recheck that finds nothing does not return, so it does not restart the run's limits.
//
// Safe on a nil set and on a closed one. See NudgeRun for a same-worker delivery with a known recipient.
func (s *ResidentSet) Nudge() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	close(s.nudge)
	s.nudge = make(chan struct{})
}

// NudgeRun hints that a signal was delivered to workflowID. It wakes only the
// currently held signal waits for that recipient. It is safe on a nil or drained set.
func (s *ResidentSet) NudgeRun(workflowID string) {
	if s == nil || workflowID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	for slot := range s.parked {
		if slot.workflowID == workflowID && slot.reason == "" && slot.signalNudge != nil {
			close(slot.signalNudge)
			slot.signalNudge = make(chan struct{})
		}
	}
}

// nudgeChans snapshots both generations before a read, so a delivery during
// that read closes a channel the hold already has.
func (s *ResidentSet) nudgeChans(slot *residentSlot) (broadcast, targeted <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nudge, slot.signalNudge
}

// holdForRecheck is the hold of a store-driven wait — a signal or a promise. The run is already admitted: it is in the set, its limits are paused, and its charge is taken. It asks the call's Recheck once STRAIGHT
// AWAY and then every RecheckInterval, all inside this one hold, and it ends when the recheck finds a delivery (parkWoke), the deadline passes (parkDeadline), the run's context ends,
// the set sends the run back, or the recheck cannot tell (a refusal, so the run suspends and a later claim reads the store itself).
//
// A wait that ALSO supplies RecheckUpdate — a slice of a resumable WaitForEvent (cleat#4750) — runs it on the same ticks, after Recheck found no signal (a real delivery wins, as it
// does at an expiry). An update found ends the hold with parkWokeUpdate: the call returns its timed-out word and its own loop claims, where check F takes the update. That read is
// recorded under its own kind, recheckKindUpdate, so the signal series keeps its meaning.
//
// The first recheck is the ordering that closes the lost-wakeup window: the call read the store, then asked to be held, and a signal committed between those two is found here and not
// missed until the next tick. It is the same shape as the cache check at admission (a check made after the thing that could make it stale is registered), and it is run before the
// first timer is armed so that a delivery that is already there never waits an interval.
//
// WHAT THIS DOES NOT DO: it does not return a wake that found nothing. A return that is not a refusal restarts the run's limits (Wait's tail), so a periodic woke would restart the
// wall-clock ceiling on every tick. The ticks are rechecks, not returns.
func (r *ResidentRun) holdForRecheck(ctx context.Context, req parkRequest, slot *residentSlot, remaining time.Duration) (parkOutcome, string) {
	s := r.set
	recordRecheck := func(kind string, found bool, err error) {
		if m := s.cfg.Metrics; m != nil {
			result := residentRecheckNone
			switch {
			case err != nil:
				result = residentRecheckError
			case found:
				result = residentRecheckFound
			}
			m.RecordResidentRecheck(ctx, kind, result)
		}
	}
	// recheck runs the signal read and, for a wait that watches updates too, the update read when the signal found nothing. It reports whether the hold is over and why.
	recheck := func() (parkOutcome, string, bool) {
		found, err := req.Recheck(ctx)
		recordRecheck(req.Kind.String(), found, err)
		switch {
		case err != nil:
			return parkRefused, residentEndedRecheckErr, true
		case found:
			return parkWoke, residentEndedWoke, true
		}
		if req.RecheckUpdate == nil {
			return 0, "", false
		}
		found, err = req.RecheckUpdate(ctx)
		recordRecheck(recheckKindUpdate, found, err)
		switch {
		case err != nil:
			return parkRefused, residentEndedRecheckErr, true
		case found:
			return parkWokeUpdate, residentEndedUpdate, true
		}
		return 0, "", false
	}
	if ctx.Err() != nil {
		return parkRefused, residentEndedCancelled
	}
	// Fetch before the first recheck and before each later one.
	nudge, targeted := s.nudgeChans(slot)
	lastCheck := s.cfg.clock.Now()
	if out, why, done := recheck(); done {
		return out, why
	}
	deadline, releaseDeadline := s.cfg.clock.After(remaining)
	defer releaseDeadline()
	// again rechecks now: it refetches the nudge channels first, and reports whether the hold is over.
	again := func() (parkOutcome, string, bool) {
		nudge, targeted = s.nudgeChans(slot)
		lastCheck = s.cfg.clock.Now()
		return recheck()
	}
	// gap is armed when a nudge arrived inside NudgeMinInterval of the last recheck. While it is, neither nudge channel is watched: the recheck that ends the gap reads
	// everything committed before it, so the nudges in between are answered by that one read.
	var gap <-chan time.Time
	releaseGap := func() {}
	defer func() { releaseGap() }()
	for {
		tick, releaseTick := s.cfg.clock.After(s.cfg.RecheckInterval)
		select {
		case <-deadline:
			releaseTick()
			return parkDeadline, residentEndedDeadline
		case <-ctx.Done():
			releaseTick()
			return parkRefused, residentEndedCancelled
		case <-slot.evict:
			releaseTick()
			return parkRefused, residentEndedEvicted
		case <-tick:
			releaseTick()
			releaseGap()
			gap, releaseGap = nil, func() {}
			if out, why, done := again(); done {
				return out, why
			}
			continue
		case <-gap:
			releaseTick()
			gap, releaseGap = nil, func() {}
			if out, why, done := again(); done {
				return out, why
			}
			continue
		case <-nudge:
		case <-targeted:
		}
		releaseTick()
		if wait := s.cfg.NudgeMinInterval - s.cfg.clock.Now().Sub(lastCheck); wait > 0 {
			nudge, targeted = nil, nil
			releaseGap()
			gap, releaseGap = s.cfg.clock.After(wait)
			continue
		}
		if out, why, done := again(); done {
			return out, why
		}
	}
}
