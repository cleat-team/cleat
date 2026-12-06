package main

import (
	"context"
	"fmt"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// READ: windows above this policy limit keep forever. Checking the day count
// before AddDate also protects the existing flag path from arithmetic overflow.
// MySQL timestamp(6) starts at 1970-01-01 00:00:01 UTC; 20,000 days back from
// this release is later. PostgreSQL timestamptz spans 4713 BC to 294276 AD;
// SQL Server datetimeoffset spans years 1 to 9999. MySQL binds this policy.
const maxRetentionDays = 20000

type retentionArmWindow struct {
	Cutoff      *time.Time `json:"cutoff,omitempty"`
	On          bool       `json:"on"`
	Days        int        `json:"days,omitempty"`
	Source      string     `json:"source"`
	Forever     bool       `json:"forever,omitempty"`
	Unread      string     `json:"unread,omitempty"`
	RefusedDays int        `json:"refused_days,omitempty"`
}

func (a retentionArmWindow) cutoff(at time.Time) time.Time { return at.UTC().AddDate(0, 0, -a.Days) }

type retentionWindows struct {
	Events     retentionArmWindow `json:"events"`
	Completed  retentionArmWindow `json:"completed"`
	DeadLetter retentionArmWindow `json:"dead_lettered"`
}
type retentionFlags struct{ Events, Completed, DeadLetter int }
type retentionBoundsResult struct {
	Bounds engine.TenantPolicyBounds
	Known  bool
}

func resolveRetentionArm(flag, floor, ceiling int, tenant engine.RetentionWindow, unread string) retentionArmWindow {
	a := retentionArmWindow{Source: "off", Forever: tenant.Forever, Unread: unread}
	if unread != "" {
		floor, ceiling, tenant = 0, 0, engine.RetentionWindow{}
		a.Forever = false
	}
	capDays, capSource := ceiling, "ceiling"
	if capDays <= 0 {
		capDays, capSource = flag, "flag"
	}
	v := flag
	if tenant.Forever {
		if capDays <= 0 {
			return a
		}
		v, a.Source = capDays, capSource
	} else if tenant.Days > 0 {
		v, a.Source = tenant.Days, "tenant"
		if capDays > 0 && v > capDays {
			v, a.Source = capDays, capSource
		}
	} else {
		if v <= 0 {
			return a
		}
		a.Source = "flag"
		if ceiling > 0 && v > ceiling {
			v, a.Source = ceiling, "ceiling"
		}
	}
	if v < floor {
		v, a.Source = floor, "floor"
	}
	a.On, a.Days, a.Forever = v > 0, v, false
	if v > maxRetentionDays {
		a.On, a.Days, a.Source, a.RefusedDays = false, 0, "max", v
	}
	return a
}

func retentionWindowsFor(ctx context.Context, st engine.WorkflowStore, f retentionFlags, br retentionBoundsResult) (retentionWindows, error) {
	var p engine.TenantPolicy
	var err error
	unread := ""
	reader, hasReader := st.(engine.TenantPolicyReader)
	if !br.Known {
		br.Bounds = engine.TenantPolicyBounds{}
		if hasReader {
			unread = "bounds"
		}
	} else if hasReader {
		p, err = reader.GetTenantPolicy(ctx)
		if err != nil {
			unread = "policy"
		}
	}
	b := br.Bounds
	return retentionWindows{
		resolveRetentionArm(f.Events, b.EventsFloorDays, b.EventsCeilingDays, p.RetentionEvents, unread),
		resolveRetentionArm(f.Completed, b.CompletedFloorDays, b.CompletedCeilingDays, p.RetentionCompleted, unread),
		resolveRetentionArm(f.DeadLetter, b.DeadLetterFloorDays, b.DeadLetterCeilingDays, p.RetentionDeadLetter, unread),
	}, err
}

func (w *Worker) readRetentionBounds(f retentionFlags) retentionBoundsResult {
	var br retentionBoundsResult
	if r, ok := w.store.(engine.TenantPolicyBoundsReader); ok {
		b, err := r.GetTenantPolicyBounds(w.ctx)
		if err != nil {
			w.logger.WarnContext(w.ctx, "retention: operator bounds could not be read; using flags", "error", err)
		} else {
			br = retentionBoundsResult{b, true}
		}
	} else {
		w.logger.InfoContext(w.ctx, "retention: store has no bounds reader; using flags")
	}
	if br.Known {
		b := br.Bounds
		for _, a := range []struct {
			name                 string
			flag, floor, ceiling int
		}{
			{"events", f.Events, b.EventsFloorDays, b.EventsCeilingDays},
			{"completed", f.Completed, b.CompletedFloorDays, b.CompletedCeilingDays},
			{"dead_lettered", f.DeadLetter, b.DeadLetterFloorDays, b.DeadLetterCeilingDays},
		} {
			if (a.floor > 0 && a.ceiling > 0 && a.floor > a.ceiling) ||
				(a.flag > 0 && (a.floor > a.flag || (a.ceiling > 0 && a.flag > a.ceiling))) {
				w.logger.WarnContext(w.ctx, "retention: flag outside operator bounds or floor exceeds ceiling; longer floor wins; settings read failures use flags unclamped", "arm", a.name, "flag_days", a.flag, "floor_days", a.floor, "ceiling_days", a.ceiling)
			}
		}
	}
	return br
}

func (w *Worker) tenantRetentionWindows(ctx context.Context, st engine.WorkflowStore, f retentionFlags, br retentionBoundsResult, tenantIDs ...string) retentionWindows {
	tenantID := w.storeTenantID
	if len(tenantIDs) > 0 {
		tenantID = tenantIDs[0]
	}
	logger := w.logger.With("tenant_id", tenantID)
	windows, err := retentionWindowsFor(ctx, st, f, br)
	if err != nil {
		logger.WarnContext(ctx, "retention: tenant policy could not be read; using flags unclamped", "error", err)
	}
	for _, a := range []struct {
		name   string
		window retentionArmWindow
	}{{"events", windows.Events}, {"completed", windows.Completed}, {"dead_lettered", windows.DeadLetter}} {
		if a.window.Source == "max" {
			logger.WarnContext(ctx, "retention: window exceeds maximum; keeping forever", "arm", a.name, "days", a.window.RefusedDays, "maximum_days", maxRetentionDays)
		}
	}
	return windows
}

func retentionOffReason(name, flag string, a retentionArmWindow) string {
	switch {
	case a.Source == "max":
		return fmt.Sprintf("%s (window %d days exceeds maximum %d; keeping forever)", name, a.RefusedDays, maxRetentionDays)
	case a.Unread == "bounds":
		return name + " (the operator's bounds could not be read, so this worker uses the flags)"
	case a.Unread == "policy":
		return name + " (the tenant's settings could not be read, so this worker uses the flags)"
	case a.Forever:
		return name + " (the tenant requested keep forever and no ceiling is in force)"
	default:
		return name + " (" + flag + " is 0; the tenant has set no value)"
	}
}

// READ: Reports carry the actual cutoff; duration overrides have no integral day count.
func retentionManualWindows(a retentionWindows, window time.Duration, at time.Time) retentionWindows {
	for _, p := range []*retentionArmWindow{&a.Events, &a.Completed, &a.DeadLetter} {
		if p.On {
			cutoff := p.cutoff(at)
			if window > 0 {
				cutoff = at.Add(-window)
				p.Source = "override"
				p.Days = 0
			}
			p.Cutoff = &cutoff
		}
	}
	return a
}

// retentionArm runs an arm behind its record. READ: a failed write returns before
// deletion; unsupported stores retain the existing sweep and log once per pass.
func (w *Worker) retentionArm(ctx context.Context, st engine.WorkflowStore, arm string, cutoff, sweptAt time.Time, logged *bool, run func() (int64, *int64, error)) error {
	recorder, ok := st.(engine.RetentionSweepRecorder)
	if ok {
		if err := recorder.RecordRetentionSweep(ctx, engine.RetentionSweepRecord{Arm: arm, Cutoff: cutoff, SweptAt: sweptAt}); err != nil {
			w.logger.ErrorContext(ctx, "retention: could not record the sweep; not deleting", "worker_id", w.id, "arm", arm, "error", err)
			return err
		}
	} else if !*logged {
		*logged = true
		w.logger.WarnContext(ctx, "retention: store has no sweep recorder", "worker_id", w.id)
	}
	deleted, cleared, err := run()
	if ok && err == nil {
		if countErr := recorder.RecordRetentionSweepCounts(ctx, engine.RetentionSweepCounts{Arm: arm, SweptAt: sweptAt, Deleted: deleted, Cleared: cleared}); countErr != nil {
			w.logger.WarnContext(ctx, "retention: could not record sweep counts", "arm", arm, "error", countErr)
		}
	}
	return err
}
