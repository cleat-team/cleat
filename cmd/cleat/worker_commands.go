package main

// versions, schedule, rollback and plugin against a worker target (cleat#4937).

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// refuseMisplacedFlagName diagnoses `versions` arguments that are not exactly
// one workflow name. A global flag written after the subcommand, as in
// `cleat versions --worker-url U x`, arrives as several arguments; with exactly
// one argument the name is taken literally, whatever it looks like, so a
// workflow named "--db" or "-nightly" still works. rest is the arguments after
// the subcommand.
func refuseMisplacedFlagName(rest []string) error {
	if len(rest) == 1 {
		return nil
	}
	if len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
		bare := strings.TrimLeft(rest[0], "-")
		if i := strings.Index(bare, "="); i >= 0 {
			bare = bare[:i]
		}
		switch bare {
		case "worker-url", "api-addr", "db", "tenant", "db-credential-provider", "db-credential-path":
			return fmt.Errorf("flags go before the subcommand: cleat [--worker-url <url> | --db <dsn>] versions <workflow-name>")
		}
	}
	return fmt.Errorf("versions takes exactly one workflow name, got %d arguments; flags go before the subcommand: cleat [--worker-url <url> | --db <dsn>] versions <workflow-name>", len(rest))
}

// versionsOverWorker prints the versions of name, newest first, in exactly the
// form the database path prints them.
func versionsOverWorker(ctx context.Context, c *workerClient, name string, stdout io.Writer) error {
	if why := workerAddressable(name); why != "" {
		return fmt.Errorf("cannot list versions of %q over a worker: %s; use --db or CLEAT_DATABASE_URL against the database", name, why)
	}
	var out []struct {
		Version int `json:"version"`
	}
	if err := c.do(ctx, "GET", []string{"api", "versions", "by-name", name}, nil, &out); err != nil {
		return byNameSkew(err)
	}
	if len(out) == 0 {
		fmt.Fprintf(stdout, "No versions found for workflow %q\n", name)
		return nil
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version > out[j].Version })
	for _, v := range out {
		fmt.Fprintf(stdout, "%d\n", v.Version)
	}
	return nil
}

// ---------------------------------------------------------------------------
// schedule
// ---------------------------------------------------------------------------

type scheduleBackend interface {
	Create(ctx context.Context, sch engine.Schedule) error
	List(ctx context.Context) ([]engine.Schedule, error)
	Delete(ctx context.Context, name string) error
	SetEnabled(ctx context.Context, name string, enabled bool) error
}

type storeScheduleBackend struct {
	store engine.WorkflowStore
	db    *sql.DB
}

func (b *storeScheduleBackend) Create(ctx context.Context, sch engine.Schedule) error {
	return b.store.CreateSchedule(ctx, sch)
}
func (b *storeScheduleBackend) List(ctx context.Context) ([]engine.Schedule, error) {
	return b.store.ListSchedules(ctx)
}
func (b *storeScheduleBackend) Delete(ctx context.Context, name string) error {
	return b.store.DeleteSchedule(ctx, name)
}
func (b *storeScheduleBackend) SetEnabled(ctx context.Context, name string, enabled bool) error {
	return b.store.SetScheduleEnabled(ctx, name, enabled)
}
func (b *storeScheduleBackend) Close() error { return b.db.Close() }

type workerScheduleBackend struct{ c *workerClient }

func scheduleRefusal(verb, name string) error {
	return fmt.Errorf("cannot %s schedule %q over a worker: %s; use --db or CLEAT_DATABASE_URL against the database", verb, name, workerAddressable(name))
}

func (b *workerScheduleBackend) Create(ctx context.Context, sch engine.Schedule) error {
	if workerAddressable(sch.Name) != "" {
		// Creating it would make a schedule this CLI cannot enable, disable or delete.
		return scheduleRefusal("create", sch.Name)
	}
	body := map[string]any{
		"name": sch.Name, "cron": sch.CronExpression, "def_name": sch.DefName,
		"entry_point": sch.EntryPoint, "input": sch.Input, "timezone": sch.Timezone,
		"misfire_policy": sch.MisfirePolicy, "catch_up_limit": sch.CatchUpLimit,
		"overlap_policy": sch.OverlapPolicy,
	}
	return b.c.do(ctx, "POST", []string{"api", "schedules"}, body, nil)
}

func (b *workerScheduleBackend) List(ctx context.Context) ([]engine.Schedule, error) {
	var wire []struct {
		Name           string     `json:"name"`
		DefName        string     `json:"def_name"`
		EntryPoint     string     `json:"entry_point"`
		CronExpression string     `json:"cron_expression"`
		DisabledAt     *time.Time `json:"disabled_at"`
		NextRunAt      time.Time  `json:"next_run_at"`
		Timezone       string     `json:"timezone"`
	}
	if err := b.c.do(ctx, "GET", []string{"api", "schedules"}, nil, &wire); err != nil {
		return nil, err
	}
	out := make([]engine.Schedule, 0, len(wire))
	for _, w := range wire {
		out = append(out, engine.Schedule{
			Name: w.Name, DefName: w.DefName, EntryPoint: w.EntryPoint,
			CronExpression: w.CronExpression, DisabledAt: w.DisabledAt,
			NextRunAt: w.NextRunAt, Timezone: w.Timezone,
		})
	}
	return out, nil
}

func (b *workerScheduleBackend) Delete(ctx context.Context, name string) error {
	if workerAddressable(name) != "" {
		return scheduleRefusal("delete", name)
	}
	return b.c.do(ctx, "DELETE", []string{"api", "schedules", name}, nil, nil)
}

func (b *workerScheduleBackend) SetEnabled(ctx context.Context, name string, enabled bool) error {
	verb, action := "disable", "disable"
	if enabled {
		verb, action = "enable", "enable"
	}
	if workerAddressable(name) != "" {
		return scheduleRefusal(verb, name)
	}
	return b.c.do(ctx, "POST", []string{"api", "schedules", name, action}, nil, nil)
}

// scheduleWorkerNotes prints a note for each listed schedule the worker's routes
// cannot enable, disable or delete, which is a name workerAddressable refuses.
func scheduleWorkerNotes(w io.Writer, names []string) {
	for _, name := range names {
		why := workerAddressable(name)
		if why == "" {
			continue
		}
		fmt.Fprintf(w, "note: schedule %q cannot be enabled, disabled or deleted through the worker: %s; use --db\n", name, why)
	}
}

// openScheduleBackend selects the target and opens it, exiting 1 on failure.
func openScheduleBackend() scheduleBackend {
	t := selectCommandTarget()
	switch t.Kind {
	case targetWorker:
		c, err := workerClientFor(t, os.Stderr)
		if err != nil {
			exitErr(err)
		}
		return &workerScheduleBackend{c: c}
	case targetNone:
		fmt.Fprintf(os.Stderr, "Error: %s\n", noTargetMessage)
		os.Exit(1)
	}
	connStr := getDBConnStr()
	if connStr == "" {
		fmt.Fprintf(os.Stderr, "Error: --db flag or CLEAT_DATABASE_URL is required\n")
		os.Exit(1)
	}
	db, err := openPostgresDB(connStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error connecting to database: %v\nCheck that CLEAT_DATABASE_URL is correct and the database is running.\n", err)
		os.Exit(1)
	}
	if err := db.Ping(); err != nil {
		fmt.Fprintf(os.Stderr, "Error pinging database: %v\nCheck that CLEAT_DATABASE_URL is correct and the database is running.\n", err)
		os.Exit(1)
	}
	return &storeScheduleBackend{store: engine.NewPostgresStore(db), db: db}
}

// printScheduleTable is the `schedule list` table, shared by both paths.
//
// NEXT RUN is rendered in the schedule's own zone, and TIMEZONE is shown next
// to it: a next-run time printed in UTC beside a cron expression written for
// America/New_York is correct and does not look like it agrees. The ENABLED
// column stays yes/no; the instant a schedule was retired is in disabled_at,
// which the API returns.
func printScheduleTable(w io.Writer, schedules []engine.Schedule) {
	fmt.Fprintf(w, "%-20s %-20s %-20s %-7s %-20s %s\n", "NAME", "DEFINITION", "CRON", "ENABLED", "TIMEZONE", "NEXT RUN")
	for _, sch := range schedules {
		enabled := "no"
		if !sch.Disabled() {
			enabled = "yes"
		}
		loc, _ := engine.LoadScheduleLocation(sch.Timezone)
		fmt.Fprintf(w, "%-20s %-20s %-20s %-7s %-20s %s\n",
			sch.Name, sch.DefName, sch.CronExpression, enabled, loc,
			sch.NextRunAt.In(loc).Format(time.RFC3339))
	}
}

// ---------------------------------------------------------------------------
// rollback and plugin: no worker route yet
// ---------------------------------------------------------------------------

func refuseRollbackOnWorker(command string) {
	t := selectCommandTarget()
	if t.Kind != targetWorker {
		return
	}
	exitErr(fmt.Errorf("%s is not available against a worker target yet: the worker has no route that pins a version atomically (#%d). Use --db or CLEAT_DATABASE_URL against the database", command, issueRollbackPinRoute))
}

// refusePluginOnWorker is called at the start of install, list (installed),
// update and uninstall, before any index fetch, download or prompt.
func refusePluginOnWorker(sub string) {
	if err := pluginWorkerRefusal(selectCommandTarget(), sub); err != nil {
		exitErr(err)
	}
}

func pluginWorkerRefusal(t cliTarget, sub string) error {
	if t.Kind != targetWorker {
		return nil
	}
	return fmt.Errorf("cleat plugin %s manages the plugin catalogue in the database; a worker target has no route for it yet (#%d). Use --db or CLEAT_DATABASE_URL", sub, issuePluginCatalogue)
}

// refuseExplicitWorkerFlagForLocalPlugin: validate and list --available touch no
// catalogue, so an explicit worker flag has nothing to select. An ambient
// CLEAT_API is not refused; they run unchanged.
func refuseExplicitWorkerFlagForLocalPlugin(sub string) {
	for _, n := range []string{"worker-url", "api-addr"} {
		if explicitGlobalFlags[n] {
			exitErr(fmt.Errorf("--%s does not apply to \"cleat plugin %s\": it reads no worker", n, sub))
		}
	}
}
