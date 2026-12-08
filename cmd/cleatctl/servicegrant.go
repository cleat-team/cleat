package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// runServiceGrant manages a tenant's service grants.
//
// cleat#4515 S4. A service declared in the worker's --services-file with
// grants: required is callable only by a tenant the operator has granted it.
// Without a way to write the grant table, that policy would be a table nobody
// could populate except by hand-written SQL -- the state tenant_settings was in
// for months (cleat#1187), and the reason this ships with the enforcement.
//
//	cleatctl service-grant list   <tenant-uuid>
//	cleatctl service-grant add    <tenant-uuid> <service> [service...]
//	cleatctl service-grant remove <tenant-uuid> <service> [service...]
//
// It CANNOT know which services a worker declares: it writes rows the worker
// matches by name, and a name no worker declares grants nothing. A grant takes
// effect on the next call on every worker; a revoke reaches every worker within
// its grant cache TTL (30s by default).
func runServiceGrant(ctx context.Context, db *sql.DB, d dialect, args []string) {
	if len(args) < 2 {
		usageServiceGrant()
		os.Exit(2)
	}
	sub, tenantArg := args[0], args[1]
	tenant, err := uuid.Parse(tenantArg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "not a tenant UUID: %q\n", tenantArg)
		os.Exit(2)
	}
	services := args[2:]

	switch sub {
	case "list":
		granted, err := serviceGrantList(ctx, db, d, tenant.String())
		if err != nil {
			fmt.Fprintf(os.Stderr, "reading the service grants: %v\n", err)
			os.Exit(1)
		}
		if len(granted) == 0 {
			// "No service declared grants: required", not "no services": an
			// open service needs no grant and is still callable.
			fmt.Printf("tenant %s is granted no service declared grants: required.\n", tenant)
			return
		}
		fmt.Printf("tenant %s is granted %d service(s):\n", tenant, len(granted))
		for _, s := range granted {
			fmt.Printf("  %s\n", s)
		}
	case "add":
		if len(services) == 0 {
			fmt.Fprintln(os.Stderr, "add needs at least one service")
			os.Exit(2)
		}
		for _, s := range services {
			if err := validateServiceGrantName(s); err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(2)
			}
			if err := serviceGrantAdd(ctx, db, d, tenant.String(), s); err != nil {
				fmt.Fprintf(os.Stderr, "adding %q: %v\n", s, err)
				os.Exit(1)
			}
			fmt.Printf("added %s\n", s)
		}
		fmt.Println("A grant takes effect on the next call on every worker.")
	case "remove":
		if len(services) == 0 {
			fmt.Fprintln(os.Stderr, "remove needs at least one service")
			os.Exit(2)
		}
		for _, s := range services {
			n, err := serviceGrantRemove(ctx, db, d, tenant.String(), s)
			if err != nil {
				fmt.Fprintf(os.Stderr, "removing %q: %v\n", s, err)
				os.Exit(1)
			}
			if n == 0 {
				fmt.Printf("%s was not granted\n", s)
				continue
			}
			fmt.Printf("removed %s\n", s)
		}
		fmt.Println("A revoke reaches every worker within its grant cache TTL (30s by default).")
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q; want list, add or remove\n", sub)
		os.Exit(2)
	}
}

func usageServiceGrant() {
	fmt.Fprintln(os.Stderr, "usage: cleatctl service-grant <list|add|remove> <tenant-uuid> [service...]")
	fmt.Fprintln(os.Stderr, "  A grant names a service the worker declares in --services-file with grants: required.")
	fmt.Fprintln(os.Stderr, "  This command cannot know which services a worker declares; a name no worker declares grants nothing.")
}

// validateServiceGrantName applies the WORKER's service-name rule, not the
// ABI's: the declaration map is an exact Go map whose loader refuses a dot
// (validateServiceName), and a workflow names a service without one. A row
// whose name the worker could never match is the defect this refusal prevents.
func validateServiceGrantName(s string) error {
	if s == "" {
		return fmt.Errorf("empty service name")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return fmt.Errorf("service name %q contains %q; a service name may contain only [a-zA-Z0-9_-] (a dot is the separator between a service and its operation, not part of the name)", s, string(c))
		}
	}
	return nil
}

// The statements, as plugin.Query values with a per-dialect arm -- the same
// shape and the same three constraints as egressallow.go: TestEveryInlineStatementParsesOnPostgres
// PREPAREs the Default arm against the real PostgreSQL schema, MySQL's arm is
// hand-written with ? because it has no schema, and every value is BOUND.
var (
	serviceGrantListSQL = plugin.Query{
		Default: `SELECT service FROM admin.tenant_service_grants WHERE tenant_id = $1 ORDER BY service`,
		MySQL:   `SELECT service FROM tenant_service_grants WHERE tenant_id = ? ORDER BY service`,
	}
	serviceGrantInsertSQL = plugin.Query{
		Default: `INSERT INTO admin.tenant_service_grants (tenant_id, service) VALUES ($1, $2)`,
		MySQL:   `INSERT INTO tenant_service_grants (tenant_id, service) VALUES (?, ?)`,
	}
	serviceGrantDeleteSQL = plugin.Query{
		Default: `DELETE FROM admin.tenant_service_grants WHERE tenant_id = $1 AND service = $2`,
		MySQL:   `DELETE FROM tenant_service_grants WHERE tenant_id = ? AND service = ?`,
	}
)

func serviceGrantStmt(q plugin.Query, d dialect, args ...any) (string, []any, error) {
	return plugin.RebindArgs(q.For(d.query), d.query, args)
}

func serviceGrantList(ctx context.Context, db *sql.DB, d dialect, tenant string) ([]string, error) {
	stmt, stmtArgs, err := serviceGrantStmt(serviceGrantListSQL, d, tenant)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, stmt, stmtArgs...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func serviceGrantAdd(ctx context.Context, db *sql.DB, d dialect, tenant, service string) error {
	// Remove-then-insert rather than an upsert: the three dialects spell ON
	// CONFLICT / ON DUPLICATE KEY / MERGE three different ways, and a row whose
	// only other column is a timestamp has nothing to merge.
	if _, err := serviceGrantRemove(ctx, db, d, tenant, service); err != nil {
		return err
	}
	stmt, stmtArgs, err := serviceGrantStmt(serviceGrantInsertSQL, d, tenant, service)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, stmt, stmtArgs...)
	return err
}

func serviceGrantRemove(ctx context.Context, db *sql.DB, d dialect, tenant, service string) (int64, error) {
	stmt, stmtArgs, err := serviceGrantStmt(serviceGrantDeleteSQL, d, tenant, service)
	if err != nil {
		return 0, err
	}
	res, err := db.ExecContext(ctx, stmt, stmtArgs...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
