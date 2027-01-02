package main

// cleat#3760: `--migrate-only` refuses a STOP-FIRST migration while workers are live.
//
// Some releases cannot run beside the previous release's workers: a migration that
// drops or renames something the old binary reads (cleat#3758 was one). That is a
// property of the migration, so the migration says so -- one line in its leading
// comment block, "-- cleat-stop-first: <reason>" (migration/runner.go parseStopFirst)
// -- and this preflight asks, BEFORE anything is migrated, whether any worker has
// heartbeated recently. Every deployment shape runs `--migrate-only` before the new
// workers (the Helm hook, k8s/migrate-job.yaml, the compose `migrate` service, the
// systemd ExecStartPre), so the guard lives in the binary rather than in each.
//
// It is a point-in-time check, not a fence: it reads the registry once and then
// migrates. A worker started in between is not refused (docs/operations/upgrading.md
// says so). It exists to catch the fleet that was not stopped.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/migration"
)

// maxLiveWorkerWindow bounds --live-worker-window. ListLive binds the window, in
// whole seconds, into a DATEADD on SQL Server, whose number argument is a 32-bit
// int; a day is far inside that and longer than any legal heartbeat gap (a worker
// refuses to start with a lease at or above engine.SecretKeyLiveWindow).
const maxLiveWorkerWindow = 24 * time.Hour

// maxListedLiveWorkers caps the workers a refusal names; a fleet of hundreds
// would otherwise bury the next step.
const maxListedLiveWorkers = 10

// stopFirstDocsAnchor is the heading of the section the refusal points at.
const stopFirstDocsAnchor = "docs/operations/upgrading.md#stop-first-migrations-are-refused-while-workers-are-live"

// schemaVerifier is what the preflight needs of a migration.Runner. Verify is
// read-only: it creates no table, takes no lock and applies nothing.
type schemaVerifier interface {
	Verify(ctx context.Context) (migration.SchemaState, error)
}

// namedVerifier is one database the migration is about to change: the admin
// database first, then other shards, then on MySQL the tenant database.
type namedVerifier struct {
	name string // "" for the admin database; "shard s2"; "tenant database"
	v    schemaVerifier
}

// liveWorkerLister is engine.WorkerRegistry.ListLive.
type liveWorkerLister interface {
	ListLive(ctx context.Context, maxAge time.Duration) ([]engine.WorkerRegistration, error)
}

type pendingStopFirst struct {
	where string
	migration.StopFirstMigration
}

// stopFirstPreflight returns nil when the migration may proceed and an error, whose
// text is the whole explanation and next step, when it may not. The first runner is
// the admin database. It reads the worker registry only when a stop-first migration
// is pending and the override is off, so an additive release behaves exactly as it
// did before this check existed.
func stopFirstPreflight(ctx context.Context, runners []namedVerifier, reg liveWorkerLister,
	window time.Duration, allow bool, info, warn func(string, ...any)) error {
	if window <= 0 || window > maxLiveWorkerWindow {
		return fmt.Errorf("--live-worker-window=%s is out of range: it must be above 0 and at most %s", window, maxLiveWorkerWindow)
	}

	var pending []pendingStopFirst
	adminNeverMigrated := false
	for i, nv := range runners {
		st, err := nv.v.Verify(ctx)
		if err != nil {
			return fmt.Errorf("read the migration state%s before checking for live workers: %w", whereSuffix(nv.name), err)
		}
		neverMigrated := st.TrackingTableMissing || st.LatestApplied == 0
		if i == 0 && neverMigrated {
			adminNeverMigrated = true
		}
		if i > 0 && neverMigrated {
			// A shard (or the MySQL tenant database) that has never been migrated
			// holds nothing a previous release's worker could read, so the history
			// of marked files it is about to apply is not a hazard to a live worker.
			// Without this, a brand-new shard added to a running fleet would report
			// every marked file ever shipped as pending and refuse the whole run.
			if len(st.PendingStopFirst) > 0 {
				info("the database has never been migrated, so no previous-release worker can depend on it; its stop-first migration(s) are not counted"+whereSuffix(nv.name),
					"migrations", stopFirstNames(st.PendingStopFirst))
			}
			continue
		}
		for _, m := range st.PendingStopFirst {
			pending = append(pending, pendingStopFirst{where: nv.name, StopFirstMigration: m})
		}
	}
	if len(pending) == 0 {
		return nil
	}

	names := make([]string, len(pending))
	for i, p := range pending {
		names[i] = p.Name
	}
	if allow {
		warn(fmt.Sprintf("--allow-live-workers: not checking for live workers before %d stop-first migration(s)", len(pending)),
			"migrations", names)
		return nil
	}
	if adminNeverMigrated {
		info("the database has never been migrated, so no worker can have registered; stop-first migration(s) pending, migrating",
			"migrations", names)
		return nil
	}

	live, err := reg.ListLive(ctx, window)
	if err != nil {
		return fmt.Errorf("stop-first migration(s) are pending (%s) and the worker registry could not be read, so whether workers are live is unknown: %w\n"+
			"Fix the registry read and run --migrate-only again. If you know every worker is stopped, pass --allow-live-workers.",
			strings.Join(names, ", "), err)
	}
	if len(live) == 0 {
		info(fmt.Sprintf("stop-first migration(s) pending; no worker has heartbeated within --live-worker-window=%s; migrating", window),
			"migrations", names)
		return nil
	}
	return fmt.Errorf("%s", refusalMessage(pending, live, window))
}

func stopFirstNames(ms []migration.StopFirstMigration) []string {
	names := make([]string, len(ms))
	for i, m := range ms {
		names[i] = m.Name
	}
	return names
}

func whereSuffix(where string) string {
	if where == "" {
		return ""
	}
	return " (" + where + ")"
}

// refusalMessage names the workers, the migrations, the window and the next step.
// last_heartbeat_at is printed as stored, never as an age: a MySQL DATETIME
// carries no zone, so an age computed here could be hours wrong.
func refusalMessage(pending []pendingStopFirst, live []engine.WorkerRegistration, window time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d stop-first migration(s) are pending and %d worker(s) have heartbeated within --live-worker-window=%s.\n",
		len(pending), len(live), window)
	b.WriteString("Pending stop-first migration(s) -- the previous release's workers cannot run against them:\n")
	for _, p := range pending {
		fmt.Fprintf(&b, "  %s%s: %s\n", p.Name, whereSuffix(p.where), p.Reason)
	}
	b.WriteString("Live worker(s) (worker_id hostname pid address last_heartbeat_at):\n")
	for i, w := range live {
		if i == maxListedLiveWorkers {
			fmt.Fprintf(&b, "  and %d more\n", len(live)-maxListedLiveWorkers)
			break
		}
		addr := w.Address
		if addr == "" {
			addr = "-"
		}
		fmt.Fprintf(&b, "  %s %s %d %s %s\n", w.WorkerID, w.Hostname, w.PID, addr, w.LastHeartbeatAt.Format(time.RFC3339))
	}
	fmt.Fprintf(&b, "Nothing was changed. Stop every worker (%s), then run --migrate-only again. "+
		"A cleanly stopped worker removes its row at once; a crashed worker's row stops counting %s after its last heartbeat. "+
		"If you know these workers are gone, pass --allow-live-workers.", stopFirstDocsAnchor, window)
	return b.String()
}
