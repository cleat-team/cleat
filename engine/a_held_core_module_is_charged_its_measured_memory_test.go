package engine

import (
	"context"
	"testing"
)

// cleat#4426: a core module is charged the linear memory it measured at its wait (parkRequest.MemoryBytes) plus residentStoreAllowance, and anything that carries
// no size is charged the language's table figure. Every charge below is written as size + residentStoreAllowance, never as a literal, so a change to the allowance
// does not churn these.

func heldChargeOf(t *testing.T, lang string, memoryBytes uint64) (charged uint64) {
	t.Helper()
	clock := newFakeResidentClock(residentT)
	m := newReplayMetrics(t)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m }))
	info := ResidentRunInfo{Language: lang, ClaimCheck: func(context.Context) error { return nil }}
	req := timerReq(residentT + 5000)
	req.MemoryBytes = memoryBytes
	out := park(set.ForRun(info), context.Background(), req)
	awaitArmed(t, clock)
	charged = chargedBytes(set)
	if g := residentCounter(t, m, "cleat_resident_memory_charged_bytes"); uint64(g) != charged {
		t.Errorf("the gauge reads %d while the set charges %d", g, charged)
	}
	clock.fireAll()
	mustOutcome(t, out, parkDeadline, lang)
	if got := chargedBytes(set); got != 0 {
		t.Errorf("%d bytes still charged after the hold ended", got)
	}
	return charged
}

func TestAHeldCoreModuleIsChargedItsMeasuredSizePlusTheAllowance(t *testing.T) {
	const size = 3 << 20
	if got, want := heldChargeOf(t, "go", size), uint64(size+residentStoreAllowance); got != want {
		t.Fatalf("a Go core module measured at 3 MiB was charged %d, want %d (size + allowance, not the table's %d)", got, want, defaultResidentInstanceBytes["go"])
	}
}

func TestARunWithNoMeasuredSizeIsChargedTheTableFigureForEveryLanguage(t *testing.T) {
	for _, lang := range []string{"go", "python", "csharp"} {
		t.Run(lang, func(t *testing.T) {
			// For go this is a component that declares Go: it carries no size and must keep the 24 MiB table figure.
			if got, want := heldChargeOf(t, lang, 0), defaultResidentInstanceBytes[lang]; got != want {
				t.Fatalf("%s with no measured size was charged %d, want the table figure %d", lang, got, want)
			}
		})
	}
}

// A size means the size, whatever the label. Only a core-module wrapper can produce a size, so this is a core module that declares Python. A language gate added
// later makes this fail: see the design note in resident.go (the label is the guest's own claim, the bytes decide what it is).
func TestASizeIsChargedWhateverLanguageTheRunDeclares(t *testing.T) {
	const size = 3 << 20
	if got, want := heldChargeOf(t, "python", size), uint64(size+residentStoreAllowance); got != want {
		t.Fatalf("a core module declaring python, measured at 3 MiB, was charged %d, want %d", got, want)
	}
}

func TestTheBudgetIsDecidedOnTheMeasuredCostBothWays(t *testing.T) {
	try := func(t *testing.T, budget, size uint64) (held bool, memRefusals int) {
		clock := newFakeResidentClock(residentT)
		m := newReplayMetrics(t)
		set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) {
			c.Metrics = m
			c.MemoryBudgetBytes = budget
		}))
		req := timerReq(residentT + 5000)
		req.MemoryBytes = size
		out := park(set.ForRun(ResidentRunInfo{Language: "go", ClaimCheck: func(context.Context) error { return nil }}), context.Background(), req)
		select {
		case <-clock.armed:
			held = true
			clock.fireAll()
			mustOutcome(t, out, parkDeadline, "held")
		case got := <-out:
			if got != parkRefused {
				t.Fatalf("a refused wait ended with %d", got)
			}
		}
		return held, residentCounter(t, m, "cleat_resident_refusals_total", `reason="memory"`)
	}
	t.Run("a small guest is admitted where the table would refuse it", func(t *testing.T) {
		held, _ := try(t, 2<<20+residentStoreAllowance, 2<<20)
		if !held {
			t.Fatalf("a Go guest measured at 2 MiB was refused under a budget of its own charge; the table's %d would have refused it, the measurement must not", defaultResidentInstanceBytes["go"])
		}
	})
	t.Run("a big guest is refused where the table would admit it", func(t *testing.T) {
		held, n := try(t, 25<<20, 30<<20)
		if held || n != 1 {
			t.Fatalf("a Go guest measured at 30 MiB under a 25 MiB budget: held=%v memory refusals=%d, want refused once", held, n)
		}
	})
}

func TestParkOrSuspendCarriesTheSizeFromTheHostCallContext(t *testing.T) {
	run := func(ctx, execCtx context.Context) uint64 {
		rec := &scriptedWake{answer: always(parkRefused)}
		s := parkSession(rec)
		s.execCtx = execCtx
		s.parkOrSuspend(ctx, goodReq())
		if len(rec.reqs) != 1 {
			t.Fatalf("the wake source was asked %d times, want 1 (the run was not eligible to park)", len(rec.reqs))
		}
		return rec.reqs[0].MemoryBytes
	}
	if got := run(contextWithGuestMemoryBytes(context.Background(), 7<<20), context.Background()); got != 7<<20 {
		t.Errorf("a host-call ctx carrying 7 MiB reached the wake source as %d", got)
	}
	if got := run(context.Background(), context.Background()); got != 0 {
		t.Errorf("a plain ctx reached the wake source as %d, want 0", got)
	}
	// The execution ctx is the one the wait blocks on, and it must not be where the size is read from.
	if got := run(context.Background(), contextWithGuestMemoryBytes(context.Background(), 7<<20)); got != 0 {
		t.Errorf("a size on the execution ctx only reached the wake source as %d, want 0: it must be read from the host call's ctx", got)
	}
}
