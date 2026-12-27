package main

import (
	"context"
	"database/sql"
	"time"

	"github.com/cleat-team/cleat/engine"
	sc "github.com/cleat-team/cleat/internal/schedulecoverage"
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

// logScheduleCoverageEligibility is the boot readout and the only production caller of the
// gate until S5e: acquire, recheck, log, release. It changes nothing: no header, no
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
