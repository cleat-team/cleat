package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/cleat-team/cleat/plugin"
)

const policyBoundsUsage = `Usage: cleatctl set-policy-bounds [--show] [bound flags]
  --audit-read-floor all|writes_only
  --events-floor-days N       --events-ceiling-days N
  --completed-floor-days N    --completed-ceiling-days N
  --dead-letter-floor-days N  --dead-letter-ceiling-days N
  --clear-events-floor       --clear-events-ceiling
  --clear-completed-floor    --clear-completed-ceiling
  --clear-dead-letter-floor  --clear-dead-letter-ceiling
  --schema NAME (PostgreSQL only; default public)
READ (migrations' tenant_policy_set_bounds): bounds must be positive; use --clear-* to remove one.
The read floor cannot be cleared; use writes_only for the lowest floor.
READ (this command): no worker reads these values yet; S4 and S6 add the readers.
This command never rewrites a tenant's stored policy: raising the floor above a tenant's
value takes effect through the combine at read time (design section 5.2).
READ (this command): this is a read-modify-write without a concurrency precondition;
two concurrent operators can overwrite each other's changes.
`

var policyBoundsReadSQL = plugin.Query{
	Default: `SELECT audit_read_floor, retention_events_floor_days, retention_events_ceiling_days,
 retention_completed_floor_days, retention_completed_ceiling_days,
 retention_dead_letter_floor_days, retention_dead_letter_ceiling_days FROM tenant_policy_bounds WHERE id`,
	MySQL: `SELECT audit_read_floor, retention_events_floor_days, retention_events_ceiling_days,
 retention_completed_floor_days, retention_completed_ceiling_days,
 retention_dead_letter_floor_days, retention_dead_letter_ceiling_days FROM tenant_policy_bounds WHERE id = 1`,
	MSSQL: `SELECT audit_read_floor, retention_events_floor_days, retention_events_ceiling_days,
 retention_completed_floor_days, retention_completed_ceiling_days,
 retention_dead_letter_floor_days, retention_dead_letter_ceiling_days FROM dbo.tenant_policy_bounds WHERE id = 1`,
}
var policyBoundsWriteSQL = plugin.Query{
	Default: `SELECT admin.tenant_policy_set_bounds($1, $2, $3, $4, $5, $6, $7, $8)`,
	MySQL:   `UPDATE tenant_policy_bounds SET audit_read_floor = ?, retention_events_floor_days = ?, retention_events_ceiling_days = ?, retention_completed_floor_days = ?, retention_completed_ceiling_days = ?, retention_dead_letter_floor_days = ?, retention_dead_letter_ceiling_days = ?, updated_at = CURRENT_TIMESTAMP(6) WHERE id = 1`,
	MSSQL:   `EXEC admin.tenant_policy_set_bounds @p1, @p2, @p3, @p4, @p5, @p6, @p7`,
}

type policyBoundsRow struct {
	ReadFloor         string `json:"audit_read_floor"`
	EventsFloor       *int   `json:"retention_events_floor_days"`
	EventsCeiling     *int   `json:"retention_events_ceiling_days"`
	CompletedFloor    *int   `json:"retention_completed_floor_days"`
	CompletedCeiling  *int   `json:"retention_completed_ceiling_days"`
	DeadLetterFloor   *int   `json:"retention_dead_letter_floor_days"`
	DeadLetterCeiling *int   `json:"retention_dead_letter_ceiling_days"`
}

type policyBoundsConn interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func readPolicyBounds(ctx context.Context, conn policyBoundsConn, d dialect) (policyBoundsRow, error) {
	var row policyBoundsRow
	err := conn.QueryRowContext(ctx, policyBoundsReadSQL.For(d.query)).Scan(&row.ReadFloor, &row.EventsFloor, &row.EventsCeiling, &row.CompletedFloor, &row.CompletedCeiling, &row.DeadLetterFloor, &row.DeadLetterCeiling)
	if errors.Is(err, sql.ErrNoRows) {
		return row, fmt.Errorf("tenant_policy_bounds has no row; this deployment is not fully migrated")
	}
	return row, err
}

func runSetPolicyBounds(ctx context.Context, db *sql.DB, d dialect, args []string) {
	if err := setPolicyBounds(ctx, db, d, args); err != nil {
		var usage *policyBoundsUsageError
		code := 1
		if errors.As(err, &usage) {
			code = 2
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		osExit(code)
	}
}

type policyBoundsUsageError struct{ message string }

func (e *policyBoundsUsageError) Error() string { return e.message }
func boundsUsageError(format string, args ...any) error {
	return &policyBoundsUsageError{fmt.Sprintf(format, args...)}
}

func setPolicyBounds(ctx context.Context, db *sql.DB, d dialect, args []string) error {
	fs := flag.NewFlagSet("set-policy-bounds", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), policyBoundsUsage) }
	show := fs.Bool("show", false, "print the bounds")
	schema := fs.String("schema", "public", "PostgreSQL schema")
	level := fs.String("audit-read-floor", "", "all or writes_only")
	names := []string{"events-floor", "events-ceiling", "completed-floor", "completed-ceiling", "dead-letter-floor", "dead-letter-ceiling"}
	days := make([]*int, len(names))
	clear := make([]*bool, len(names))
	for i, name := range names {
		days[i] = fs.Int(name+"-days", 0, "positive days")
		clear[i] = fs.Bool("clear-"+name, false, "remove bound")
	}
	operands, err := parseFlagsAnywhere(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return boundsUsageError("%v", err)
	}
	if len(operands) > 0 {
		return boundsUsageError("unexpected argument %q", operands[0])
	}
	seen := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	if seen["schema"] && d != dialectPostgres {
		return boundsUsageError("--schema is PostgreSQL-only; %s has no schema-qualified table here", d.name)
	}
	if *schema == "" {
		*schema = "public"
	}
	changed := seen["audit-read-floor"]
	if changed && *level != "all" && *level != "writes_only" {
		return boundsUsageError("--audit-read-floor must be all or writes_only")
	}
	for i, name := range names {
		if seen[name+"-days"] {
			changed = true
			if *days[i] <= 0 || int64(*days[i]) > 2147483647 {
				return boundsUsageError("--%s-days must be positive 32-bit days; use --clear-%s to remove it", name, name)
			}
			if *clear[i] {
				return boundsUsageError("cannot set and clear %s together", name)
			}
		}
		changed = changed || *clear[i]
	}
	if *show && changed {
		return boundsUsageError("--show cannot be combined with change flags")
	}
	if !*show && !changed {
		return boundsUsageError("nothing to change: name at least one bound, or use --show")
	}
	var conn policyBoundsConn = db
	if d == dialectPostgres {
		pinned, err := db.Conn(ctx)
		if err != nil {
			return err
		}
		defer pinned.Close()
		var oldSearchPath string
		if err := pinned.QueryRowContext(ctx, `SHOW search_path`).Scan(&oldSearchPath); err != nil {
			return err
		}
		defer func() {
			restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if _, err := pinned.ExecContext(restoreCtx, `SELECT set_config('search_path', $1, false)`, oldSearchPath); err != nil {
				_ = pinned.Raw(func(any) error { return driver.ErrBadConn })
			}
		}()
		if _, err := pinned.ExecContext(ctx, `SELECT set_config('search_path', quote_ident($1), false)`, *schema); err != nil {
			return err
		}
		conn = pinned
	}
	row, err := readPolicyBounds(ctx, conn, d)
	if err != nil {
		return err
	}
	if !*show {
		if seen["audit-read-floor"] {
			row.ReadFloor = *level
		}
		fields := []**int{&row.EventsFloor, &row.EventsCeiling, &row.CompletedFloor, &row.CompletedCeiling, &row.DeadLetterFloor, &row.DeadLetterCeiling}
		for i, name := range names {
			if seen[name+"-days"] {
				*fields[i] = days[i]
			}
			if *clear[i] {
				*fields[i] = nil
			}
		}
		for i := 0; i+1 < len(fields); i += 2 {
			floor, ceiling := *fields[i], *fields[i+1]
			if floor != nil && ceiling != nil && *floor > *ceiling {
				return boundsUsageError("%s floor %d is above its ceiling %d", names[i][:len(names[i])-6], *floor, *ceiling)
			}
		}
		value := func(v *int) any {
			if v == nil {
				return nil
			}
			return *v
		}
		args := []any{row.ReadFloor, value(row.EventsFloor), value(row.EventsCeiling), value(row.CompletedFloor), value(row.CompletedCeiling), value(row.DeadLetterFloor), value(row.DeadLetterCeiling)}
		if d == dialectPostgres {
			args = append([]any{*schema}, args...)
		}
		if _, err := conn.ExecContext(ctx, policyBoundsWriteSQL.For(d.query), args...); err != nil {
			return err
		}
		row, err = readPolicyBounds(ctx, conn, d)
		if err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(row, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(raw))
	if changed {
		fmt.Println("READ (policy writers only): no worker reads these values yet; audit read logging waits for S4 and retention waits for S6.")
		fmt.Println("This command never rewrites a tenant's stored policy: raising the floor above a tenant's value takes effect through the combine at read time.")
	}
	return nil
}
