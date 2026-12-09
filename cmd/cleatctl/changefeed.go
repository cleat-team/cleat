package main

// cleat#4553, slice 3b. `cleatctl change-feed`: the change feed's retention setter and its epoch reset, over admin.change_feed_set_retention and admin.change_feed_reset_epoch
// (migration 017), and on MySQL over change_feed_set_retention and change_feed_reset_epoch (migration 021), and on SQL Server over admin.change_feed_set_retention and admin.change_feed_reset_epoch (migration 032).
//
// ON SQL SERVER there is one database for every tenant (the DSN's database=), so the procedures act on all of them and --schema has no meaning: it is refused.
//
// ON MYSQL THE DEFAULT TARGET IS THE DEFAULT TENANT'S DATABASE, NEVER THE ONE --db NAMES. --db names the BASE database, which carries an inert copy of the feed
// tables (the full chain is applied there too), so both CALLs would succeed there and change nothing the worker reads. The worker reads
// cleat_<default tenant id with underscores>. --schema=NAME overrides it with another database (another tenant's, for one).
//
// The output carries a duration, an epoch, a boolean and table names, never a payload or a credential, so printed_output_is_redacted.go (which governs debug and replay values) does not apply.

import (
	"bufio"
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"
)

type changeFeedArgs struct {
	sub       string        // "set-retention" or "reset-epoch"
	schema    string        // --schema=NAME, default "public" (drop-tenant's form)
	schemaSet bool          // --schema was given: on MySQL it names a database, and without it the default tenant's database is used
	yes       bool          // reset-epoch only
	retention time.Duration // set-retention only, at least one microsecond
	help      bool
}

var retentionDays = regexp.MustCompile(`^([0-9]+)d$`)

// parseRetention accepts a Go duration (168h) or whole days (7d). It refuses zero, a negative value, and anything below the microsecond an interval can hold, with one message.
func parseRetention(s string) (time.Duration, error) {
	var d time.Duration
	if m := retentionDays.FindStringSubmatch(s); m != nil {
		var n int64
		if _, err := fmt.Sscanf(m[1], "%d", &n); err != nil || n > math.MaxInt64/int64(24*time.Hour) {
			return 0, fmt.Errorf("retention %q is too large; write it as 168h or 7d", s)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, fmt.Errorf("retention %q is not a duration; write it as 168h or 7d (the Nd form is whole days: write 1d12h as 36h)", s)
		}
	}
	if d < time.Microsecond {
		return 0, fmt.Errorf("retention must be positive, and at least 1µs; got %q", s)
	}
	return d, nil
}

// parseChangeFeedArgs is pure: it touches no database. It is hand-rolled, not a FlagSet, because the operand of set-retention can begin with '-' (-1h) and a FlagSet would call it an unknown flag.
func parseChangeFeedArgs(args []string) (changeFeedArgs, error) {
	a := changeFeedArgs{schema: "public"}
	var operands []string
	for _, arg := range args {
		switch {
		case arg == "-h" || arg == "--help":
			a.help = true
		case arg == "--yes":
			a.yes = true
		case strings.HasPrefix(arg, "--schema="):
			a.schema = strings.TrimPrefix(arg, "--schema=")
			a.schemaSet = true
			if a.schema == "" {
				return a, fmt.Errorf("--schema needs a value")
			}
		case len(arg) > 1 && arg[0] == '-' && arg[1] >= '0' && arg[1] <= '9':
			operands = append(operands, arg)
		case strings.HasPrefix(arg, "-"):
			return a, fmt.Errorf("unknown flag %q", arg)
		default:
			operands = append(operands, arg)
		}
	}
	if a.help {
		return a, nil
	}
	if len(operands) == 0 {
		return a, fmt.Errorf("a subcommand is required: set-retention or reset-epoch")
	}
	a.sub = operands[0]
	rest := operands[1:]
	switch a.sub {
	case "set-retention":
		if a.yes {
			return a, fmt.Errorf("unknown flag \"--yes\" for set-retention")
		}
		if len(rest) == 0 {
			return a, fmt.Errorf("set-retention needs a duration, such as 168h or 7d")
		}
		if len(rest) > 1 {
			return a, fmt.Errorf("unexpected extra argument %q", rest[1])
		}
		d, err := parseRetention(rest[0])
		if err != nil {
			return a, err
		}
		a.retention = d
	case "reset-epoch":
		if len(rest) > 0 {
			return a, fmt.Errorf("unexpected extra argument %q", rest[0])
		}
	default:
		return a, fmt.Errorf("unknown subcommand %q: want set-retention or reset-epoch", a.sub)
	}
	return a, nil
}

func printChangeFeedUsage() {
	fmt.Fprint(os.Stderr, `Usage:
  cleatctl change-feed set-retention <duration> [--schema=NAME]
  cleatctl change-feed reset-epoch [--yes] [--schema=NAME]

set-retention  How long the sweeper keeps a change before it deletes it. <duration> is a Go
               duration (168h) or whole days (7d). It takes effect at the next sweep and
               changes neither the switch nor the epoch. A finer value than 1µs is rounded
               by the server, and the printed value is the stored one.
reset-epoch    Give the feed a new epoch and empty its three tables. Every consumer then gets
               410 and resyncs. Run it after a restore or a failover that lost commits.
               It does NOT change the switch: the feed stays on or off as it was.

PostgreSQL, MySQL and SQL Server. On SQL Server --schema is refused: the feed lives in the database the --db DSN names (database=), shared by every tenant, and the
retention is whole days (7d or 168h). On PostgreSQL --schema defaults to public. On MySQL it names a DATABASE and
defaults to the default tenant's database (cleat_<tenant id with underscores), never the one --db
names; the retention is whole days (7d or 168h).
`)
}

const changeFeedMetaQuery = `SELECT enabled, retention::text FROM change_feed_meta`

func runChangeFeed(ctx context.Context, db *sql.DB, d dialect, args []string) {
	a, err := parseChangeFeedArgs(args)
	if a.help && err == nil {
		printChangeFeedUsage()
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		printChangeFeedUsage()
		osExit(1)
		return
	}

	if d.name == "mysql" {
		runChangeFeedMySQL(ctx, db, a, defaultTenantID)
		return
	}
	if d.name == "mssql" {
		runChangeFeedMSSQL(ctx, db, a)
		return
	}

	if a.sub == "reset-epoch" && !a.yes {
		fmt.Printf("This gives the change feed in schema %q a new epoch and empties workflow_changes, workflow_change_heads and workflow_change_marks.\n", a.schema)
		fmt.Println("Every consumer's cursor then answers 410 and the consumer resyncs. The switch is NOT changed: the feed stays on or off as it is.")
		fmt.Print("Type reset-epoch to confirm: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if strings.TrimSpace(line) != "reset-epoch" {
			fmt.Println("confirmation did not match -- cancelled")
			return
		}
	}

	// One connection for everything: set_config(..., false) is session-scoped and *sql.DB is a pool. The statements after it are static (the inline-statement parse test PREPAREs them).
	conn, err := db.Conn(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error opening a connection: %v\n", err)
		osExit(1)
		return
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT set_config('search_path', quote_ident($1), false)`, a.schema); err != nil {
		fmt.Fprintf(os.Stderr, "error selecting schema %q: %v\n", a.schema, err)
		osExit(1)
		return
	}

	switch a.sub {
	case "set-retention":
		days := int64(a.retention / (24 * time.Hour))
		rem := a.retention % (24 * time.Hour)
		var stored string
		if err := conn.QueryRowContext(ctx, `SELECT admin.change_feed_set_retention($1, make_interval(days => $2::int, secs => $3::float8))::text`,
			a.schema, days, rem.Seconds()).Scan(&stored); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			osExit(1)
			return
		}
		fmt.Printf("change feed retention for schema %q is now %s (it takes effect at the next sweep; the switch and the epoch are unchanged)\n", a.schema, stored)
	case "reset-epoch":
		var enBefore, enAfter bool
		var retBefore, retAfter, epoch string
		if err := conn.QueryRowContext(ctx, changeFeedMetaQuery).Scan(&enBefore, &retBefore); err != nil {
			fmt.Fprintf(os.Stderr, "error reading the switch: %v\n", err)
			osExit(1)
			return
		}
		if err := conn.QueryRowContext(ctx, `SELECT admin.change_feed_reset_epoch($1)::text`, a.schema).Scan(&epoch); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			osExit(1)
			return
		}
		if err := conn.QueryRowContext(ctx, changeFeedMetaQuery).Scan(&enAfter, &retAfter); err != nil {
			fmt.Fprintf(os.Stderr, "error reading the switch after the reset: %v\n", err)
			osExit(1)
			return
		}
		fmt.Printf("change feed epoch for schema %q is now %s\n", a.schema, epoch)
		fmt.Println("Emptied: workflow_changes, workflow_change_heads, workflow_change_marks")
		fmt.Printf("Switch: enabled = %v before, %v after (reset-epoch does not change it)\n", enBefore, enAfter)
		fmt.Printf("Retention: %s before, %s after (not touched)\n", retBefore, retAfter)
		if enBefore != enAfter || retBefore != retAfter {
			fmt.Println("WARNING: the switch or the retention changed during this command; something else changed it, not reset-epoch.")
		}
		fmt.Println("Every consumer now gets 410 and must resync: see \"Resync after a 410\" in docs/operations/change-feed.md.")
	}
}

// quoteMySQLIdent backtick-quotes a database name, doubling any backtick inside it.
func quoteMySQLIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// runChangeFeedMySQL is the MySQL arm. tenantID chooses the default database (engine.MySQLTenantDatabaseName) when --schema is not given; runChangeFeed passes the
// default tenant, and tests pass a private one so that they change no shared database.
//
// main has already created the default tenant's database (cmd/cleatctl/main.go: factory.OpenStore runs CREATE DATABASE IF NOT EXISTS and applies no migrations),
// so there is no existence lookup: a database with no change_feed_switch is refused as "not migrated" instead, before any CALL and before the confirmation prompt.
func runChangeFeedMySQL(ctx context.Context, db *sql.DB, a changeFeedArgs, tenantID string) {
	fail := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		osExit(1)
	}
	// The retention is stored in whole days; refuse anything else before any SQL.
	if a.sub == "set-retention" && a.retention%(24*time.Hour) != 0 {
		fail("error: on MySQL the retention is stored in whole days (change_feed_switch.retention_days); write it as 7d or 168h")
		return
	}
	name := engine.MySQLTenantDatabaseName(tenantID)
	if a.schemaSet {
		name = a.schema
	}
	// One connection: USE is session state and *sql.DB is a pool. After it only static statements run.
	conn, err := db.Conn(ctx)
	if err != nil {
		fail("error opening a connection: %v", err)
		return
	}
	// USE is session state that outlives the call, so the connection must not go back to the pool still pointing at another database: a later caller of the
	// same *sql.DB (a test, or a future subcommand) would run in the wrong one. Returning ErrBadConn from Raw makes database/sql discard it.
	defer func() {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		conn.Close()
	}()
	if _, err := conn.ExecContext(ctx, "USE "+quoteMySQLIdent(name)); err != nil {
		fail("error selecting database %q: %v", name, err)
		return
	}
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'change_feed_switch'`).Scan(&n); err != nil {
		fail("error checking database %q: %v", name, err)
		return
	}
	if n == 0 {
		fail("error: database %s has no change_feed_switch: it is not migrated (has a worker started against it?); nothing was changed", name)
		return
	}

	switch a.sub {
	case "set-retention":
		days := int64(a.retention / (24 * time.Hour))
		var stored int
		if err := conn.QueryRowContext(ctx, `CALL change_feed_set_retention(?)`, days).Scan(&stored); err != nil {
			fail("error: %v", err)
			return
		}
		fmt.Printf("change feed retention for database %q is now %d days (it takes effect at the next sweep; the switch and the epoch are unchanged)\n", name, stored)
	case "reset-epoch":
		if !a.yes {
			fmt.Printf("This gives the change feed in database %q a new epoch and empties workflow_changes, workflow_change_heads and workflow_change_marks.\n", name)
			fmt.Println("Every consumer's cursor then answers 410 and the consumer resyncs. The switch is NOT changed: the feed stays on or off as it is.")
			fmt.Print("Type reset-epoch to confirm: ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if strings.TrimSpace(line) != "reset-epoch" {
				fmt.Println("confirmation did not match -- cancelled")
				return
			}
		}
		var enBefore, enAfter bool
		var retBefore, retAfter int
		var epoch string
		if err := conn.QueryRowContext(ctx, `SELECT enabled, retention_days FROM change_feed_switch WHERE id = 1`).Scan(&enBefore, &retBefore); err != nil {
			fail("error reading the switch: %v", err)
			return
		}
		if err := conn.QueryRowContext(ctx, `CALL change_feed_reset_epoch()`).Scan(&epoch); err != nil {
			fail("error: %v", err)
			return
		}
		if err := conn.QueryRowContext(ctx, `SELECT enabled, retention_days FROM change_feed_switch WHERE id = 1`).Scan(&enAfter, &retAfter); err != nil {
			fail("error reading the switch after the reset: %v", err)
			return
		}
		fmt.Printf("change feed epoch for database %q is now %s\n", name, epoch)
		fmt.Println("Emptied: workflow_changes, workflow_change_heads, workflow_change_marks")
		fmt.Printf("Switch: enabled = %v before, %v after (reset-epoch does not change it)\n", enBefore, enAfter)
		fmt.Printf("Retention: %d days before, %d days after (not touched)\n", retBefore, retAfter)
		if enBefore != enAfter || retBefore != retAfter {
			fmt.Println("WARNING: the switch or the retention changed during this command; something else changed it, not reset-epoch.")
		}
		fmt.Println("Every consumer now gets 410 and must resync: see \"Resync after a 410\" in docs/operations/change-feed.md.")
	}
}

// runChangeFeedMSSQL is the SQL Server arm. There is no per-tenant database or schema to name: every tenant's pool opens the same connection string, so the procedures
// (admin.change_feed_set_retention, admin.change_feed_reset_epoch, migration 032) act on the database the --db DSN names, for every tenant in it. There is no session state
// to pin, so no db.Conn: every statement is self-contained.
func runChangeFeedMSSQL(ctx context.Context, db *sql.DB, a changeFeedArgs) {
	fail := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		osExit(1)
	}
	if a.schemaSet {
		fail("error: --schema has no meaning on SQL Server: the change feed lives in the database the DSN names (dbo tables, admin procedures), and every tenant shares it; to act on another database, name it with database= in the DSN you pass to --db; nothing was changed")
		return
	}
	if a.sub == "set-retention" && a.retention%(24*time.Hour) != 0 {
		fail("error: on SQL Server the retention is stored in whole days (dbo.change_feed_meta.retention_days); write it as 7d or 168h")
		return
	}
	var name string
	if err := db.QueryRowContext(ctx, `SELECT DB_NAME()`).Scan(&name); err != nil {
		fail("error reading the database name: %v", err)
		return
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys.tables t JOIN sys.schemas s ON s.schema_id = t.schema_id WHERE s.name = 'dbo' AND t.name = 'change_feed_meta'`).Scan(&n); err != nil {
		fail("error checking database %q: %v", name, err)
		return
	}
	if n == 0 {
		fail("error: database %s has no dbo.change_feed_meta: it is not migrated; nothing was changed", name)
		return
	}

	switch a.sub {
	case "set-retention":
		days := int64(a.retention / (24 * time.Hour))
		var stored int
		if err := db.QueryRowContext(ctx, `EXEC admin.change_feed_set_retention @p1`, days).Scan(&stored); err != nil {
			fail("error: %v", err)
			return
		}
		fmt.Printf("change feed retention for database %q is now %d days, for every tenant in it (it takes effect at the next sweep; the switch and the epoch are unchanged)\n", name, stored)
	case "reset-epoch":
		if !a.yes {
			fmt.Printf("This gives the change feed in database %q a new epoch and empties workflow_changes, workflow_change_heads and workflow_change_marks, for EVERY tenant in it.\n", name)
			fmt.Println("Every consumer's cursor then answers 410 and the consumer resyncs. The switch is NOT changed: the feed stays on or off as it is.")
			fmt.Print("Type reset-epoch to confirm: ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if strings.TrimSpace(line) != "reset-epoch" {
				fmt.Println("confirmation did not match -- cancelled")
				return
			}
		}
		var enBefore, enAfter bool
		var retBefore, retAfter int
		var epoch string
		if err := db.QueryRowContext(ctx, `SELECT enabled, retention_days FROM dbo.change_feed_meta WHERE id = 1`).Scan(&enBefore, &retBefore); err != nil {
			fail("error reading the switch: %v", err)
			return
		}
		if err := db.QueryRowContext(ctx, `EXEC admin.change_feed_reset_epoch`).Scan(&epoch); err != nil {
			fail("error: %v", err)
			return
		}
		if err := db.QueryRowContext(ctx, `SELECT enabled, retention_days FROM dbo.change_feed_meta WHERE id = 1`).Scan(&enAfter, &retAfter); err != nil {
			fail("error reading the switch after the reset: %v", err)
			return
		}
		fmt.Printf("change feed epoch for database %q is now %s\n", name, epoch)
		fmt.Println("Emptied: workflow_changes, workflow_change_heads, workflow_change_marks")
		fmt.Printf("Switch: enabled = %v before, %v after (reset-epoch does not change it)\n", enBefore, enAfter)
		fmt.Printf("Retention: %d days before, %d days after (not touched)\n", retBefore, retAfter)
		if enBefore != enAfter || retBefore != retAfter {
			fmt.Println("WARNING: the switch or the retention changed during this command; something else changed it, not reset-epoch.")
		}
		fmt.Println("Every consumer now gets 410 and must resync: see \"Resync after a 410\" in docs/operations/change-feed.md.")
	}
}
