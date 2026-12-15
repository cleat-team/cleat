package main

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/cleat-team/cleat/engine"
)

// dbDialect is the database a connection string names.
type dbDialect int

const (
	dialectPostgres dbDialect = iota + 1
	dialectMySQL
	dialectMSSQL
)

func (d dbDialect) String() string {
	switch d {
	case dialectPostgres:
		return "postgres"
	case dialectMySQL:
		return "mysql"
	case dialectMSSQL:
		return "mssql"
	}
	return "unset"
}

// driverName is the database/sql driver each dialect opens.
func (d dbDialect) driverName() string {
	if d == dialectMSSQL {
		return "sqlserver"
	}
	return d.String()
}

func (d dbDialect) engineDialect() engine.Dialect {
	switch d {
	case dialectMySQL:
		return engine.DialectMySQL
	case dialectMSSQL:
		return engine.DialectMSSQL
	}
	return engine.DialectPostgres
}

// humanName is the dialect as an operator writes it.
func (d dbDialect) humanName() string {
	switch d {
	case dialectMySQL:
		return "MySQL"
	case dialectMSSQL:
		return "SQL Server"
	}
	return "PostgreSQL"
}

// dialectOpenHook, when set, is told every dialect openDialectDB opens. Tests set it to assert
// which database a string reached, and that a refused string reached none. Nil in production.
var dialectOpenHook func(d dbDialect)

// openDialectDB is the ONLY function in this package that calls sql.Open. db_open_guard_test.go
// enforces that over the whole package tree, so a new call site cannot skip the dialect decision.
//
// sql.Open does not dial: database/sql connects lazily, so opening a string records its dialect
// and nothing more.
func openDialectDB(d dbDialect, connStr string) (*sql.DB, error) {
	if dialectOpenHook != nil {
		dialectOpenHook(d)
	}
	return sql.Open(d.driverName(), connStr)
}

// openPostgresDB opens PostgreSQL for every DB-touching subcommand except `deploy`: versions,
// rollback, schedule, lock and plugin install/list/update/uninstall. Those commands have only ever
// talked to PostgreSQL, so a MySQL or SQL Server string is refused here before it reaches lib/pq,
// which would report something about SSL or a missing "=" that says nothing about dialect.
// `cleat deploy` chooses its dialect itself (resolveDirectTarget) and opens through openDialectDB.
//
// Measured 2026-08-09, before this guard: a MySQL string reached lib/pq and produced
// `missing "=" after "root:pass@tcp(127.0.0.1:3306)/cleat" in connection info string`; a SQL Server
// URL produced `pq: SSL is not enabled on the server`, because lib/pq fell through to a default
// host and port.
func openPostgresDB(connStr string) (*sql.DB, error) {
	s := strings.TrimSpace(connStr)
	c := classifyDSN(s)
	if h, ok := detectNonPostgresDialect(s); ok {
		return nil, fmt.Errorf(
			"this connection string looks like %s, but this cleat CLI command (versions/rollback/schedule/lock/plugin) only supports PostgreSQL today. "+
				"`cleat deploy` accepts %s strings directly, and the cleat engine also supports %s (see tiers.yaml); deploy-workflow --driver %s also deploys to it. "+
				"Point --db / CLEAT_DATABASE_URL at a PostgreSQL connection string instead",
			h.name, h.name, h.name, h.deployWorkflowFlag)
	}
	if c.Refused != "" {
		return nil, fmt.Errorf("%s. The cleat CLI's other commands (versions/rollback/schedule/lock/plugin) only support PostgreSQL: point --db / CLEAT_DATABASE_URL at a postgres:// URL", c.Refused)
	}
	return openDialectDB(dialectPostgres, s)
}

// dialectHint names a non-Postgres dialect a connection string appears to target, and the
// cmd/deploy-workflow --driver value that can reach it.
type dialectHint struct {
	name               string // human-readable, e.g. "SQL Server"
	deployWorkflowFlag string // cmd/deploy-workflow's --driver value
}

// detectNonPostgresDialect reports whether connStr names MySQL or SQL Server. It is a thin wrapper
// over classifyDSN, which holds the rules; an ambiguous or unsupported-scheme string reports no
// dialect (it is refused, not guessed).
func detectNonPostgresDialect(connStr string) (dialectHint, bool) {
	c := classifyDSN(strings.TrimSpace(connStr))
	if c.Refused != "" {
		// An unsupported scheme still names its dialect for the hint.
		lower := strings.ToLower(strings.TrimSpace(connStr))
		switch {
		case strings.HasPrefix(lower, "mysql://"):
			return dialectHint{name: "MySQL", deployWorkflowFlag: "mysql"}, true
		case c.SchemeRefusal:
			return dialectHint{name: "SQL Server", deployWorkflowFlag: "mssql"}, true
		}
		return dialectHint{}, false
	}
	switch c.Dialect {
	case dialectMySQL:
		return dialectHint{name: "MySQL", deployWorkflowFlag: "mysql"}, true
	case dialectMSSQL:
		return dialectHint{name: "SQL Server", deployWorkflowFlag: "mssql"}, true
	}
	return dialectHint{}, false
}
