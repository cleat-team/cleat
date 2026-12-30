package main

import (
	"context"
	"database/sql"
	"time"

	"github.com/cleat-team/cleat/engine"
	sc "github.com/cleat-team/cleat/internal/schedulecoverage"
	"github.com/cleat-team/cleat/plugin"
)

// coverageTopologyReason is why a registry-aware sharded or split worker is never eligible:
// the boot marks its databases (r4), and a marked lineage can never hold positive coverage.
// It is the true reason; the nil gate's "not registry-aware" would be wrong for it.
const coverageTopologyReason = "a sharded or split topology cannot hold positive coverage (r4)"

// coverageReadoutBound is the readout's whole budget: Admit 3 s + read 2 s + Redeem 3 s +
// read 2 s, so the bound is never shorter than its parts. It is a chosen bound. Release runs
// after it, on its own bound.
const coverageReadoutBound = 10 * time.Second

// newScheduleCoverageGate builds the gate of a co-located worker: its admission client (the
// per-lineage ADMISSION token, not the enrollment token) and the runtime coverage predicate
// read through the engine's own pool, as the runtime role. dialect is the schedulecoverage
// package's name for it.
func newScheduleCoverageGate(controllerURL, token, alias string, db *sql.DB, dialect string) (*sc.Gate, error) {
	client, err := sc.NewAdmissionClient(controllerURL, token)
	if err != nil {
		return nil, err
	}
	read := func(ctx context.Context, p sc.Permit) error {
		return engine.ReadScheduleCoverage(ctx, db, dialect, engine.ScheduleCoverageBinding{
			Deployment: p.Deployment, Lineage: p.Lineage, Incarnation: p.Incarnation, Generation: p.Generation})
	}
	return sc.NewGate(client, alias, read), nil
}

// scheduleCoverageAcquirer binds the gate to the one function both schedule listings call before they read
// (cleat#3552 S5e-4). A nil gate gives a NIL func, not a func over a nil gate: the listing then makes no call, holds
// nothing and never marks, with no per-request allocation on a worker that has no controller. A WithheldGate (sharded
// or split) still gets a func, whose Acquire is ineligible with no network call. *sc.Eligibility satisfies
// plugin.ScheduleCoverage as it is.
func scheduleCoverageAcquirer(g *sc.Gate) func(context.Context) plugin.ScheduleCoverage {
	if g == nil {
		return nil
	}
	return func(ctx context.Context) plugin.ScheduleCoverage { return g.Acquire(ctx) }
}

// logScheduleCoverageEligibility is the boot readout. It was the gate's only production caller until S5e-4
// (2026-12-28); the two schedule listings are callers now, and this readout still changes nothing: no header, no
// admission of any guarded mutation, no effect on startup. Nothing it logs is a credential.
func logScheduleCoverageEligibility(ctx context.Context, g *sc.Gate, info func(msg string, args ...any)) {
	if info == nil || g == nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, coverageReadoutBound)
	defer cancel()
	e := g.Acquire(rctx)
	defer e.Release(rctx)
	if e.Eligible() && e.Recheck(rctx) {
		p, _ := e.Permit()
		info("schedule coverage eligible", "deployment_id", p.Deployment.String(), "lineage_id", p.Lineage.String(),
			"incarnation_id", p.Incarnation.String(), "generation_id", p.Generation.String())
		return
	}
	info("schedule coverage withheld", "reason", e.Reason())
}
