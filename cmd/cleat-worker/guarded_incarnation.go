package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// tenantIncarnationHeader names the incarnation of the tenant the authenticating key resolved to
// (cleat#3552 S5e).
const tenantIncarnationHeader = "X-Cleat-Tenant-Incarnation"

// setTenantIncarnationHeader writes X-Cleat-Tenant-Incarnation from the request's context, and does nothing
// when the context carries no incarnation (MySQL, an engine store as the key resolver, or an operator
// credential).
//
// The value is the one the key's own resolution statement returned, put on the context by the auth
// middleware. It is NEVER a later read of admin.tenants: a request that authenticated as incarnation I1
// must keep naming I1 even when the tenant was dropped and recreated as I2 while the request was in flight,
// and a read made at reply time would name I2 and let the caller believe it wrote to the tenant it meant.
//
// GET /api/keys calls it, and the guarded schedule routes and cancel-guarded call it on every reply.
func setTenantIncarnationHeader(w http.ResponseWriter, r *http.Request) {
	if n, ok := auth.TenantIncarnationFromContext(r.Context()); ok {
		w.Header().Set(tenantIncarnationHeader, strconv.FormatInt(n, 10))
	}
}

// guardIncarnation is the prelude every guarded route runs after its body has decoded (cleat#3552 S5e). `requested` is the incarnation the BODY names; the
// one the request AUTHENTICATED as, Ia, is on the context. It answers, and reports false, in this order and before any store call or transaction:
//
//   - no Ia on the context (a MySQL worker, an engine store as the key resolver, an operator credential, an older resolver): 403 `incarnation_unauthenticated`.
//     A caller that cannot say which tenant it authenticated as cannot be guarded, and it must not be given the unguarded write;
//   - Ia is not `requested`: 409 `incarnation_moved`. This is the case where the caller's own body names a tenant its key was not issued by, and it needs no database read.
//
// It returns Ia. THE STORE IS HANDED Ia, NOT THE BODY: the locked compare is Il against the incarnation the request authenticated as, so a body that happens to match the
// tenant now holding the id cannot launder a request whose key belonged to the tenant before it (the early check refuses that body, and the locked compare is what refuses a
// request whose key and body agree and the tenant moved after authentication).
func (s *apiServer) guardIncarnation(w http.ResponseWriter, r *http.Request, requested int64) (int64, bool) {
	ia, ok := auth.TenantIncarnationFromContext(r.Context())
	if !ok {
		s.writeJSON(w, http.StatusForbidden, GuardedErrorWire{Error: "the request's key does not name its tenant's incarnation, so a guarded write cannot be made", Detail: "incarnation_unauthenticated", Guarded: true})
		return 0, false
	}
	if ia != requested {
		s.writeJSON(w, http.StatusConflict, GuardedErrorWire{Error: "the request's incarnation is not the one its key authenticated as", Detail: "incarnation_moved", Guarded: true})
		return 0, false
	}
	return ia, true
}

// guardedLockIdentity names a database for the co-location verdict: the server (PostgreSQL: the cluster's system identifier; SQL Server: its name) and the database on it
// (PostgreSQL: the database OID; SQL Server: DB_ID()). Two handles are the same database only when both fields are equal.
type guardedLockIdentity struct {
	server   string
	database string
}

// guardedVerdictInputs is what guardedLockVerdicts decides from. Driver is the `--driver` flag's value (`postgres`, `mysql`, `mssql`), not a Go driver name.
type guardedVerdictInputs struct {
	Sharded  bool
	Driver   string
	Store    engine.WorkflowStore
	DB       *sql.DB // the engine database: where auth.TenantStore, and so admin.tenants, lives
	PluginDB *sql.DB // the plugin runtime pool; nil when --max-plugin-connections is 0, and the plugin then uses DB itself
	Log      *slog.Logger
}

// guardedLockVerdicts decides, once at startup, whether each guarded schedule route can take the tenant's admin.tenants row lock in the database its write goes to (cleat#3552
// S5e). main.go assigns the two results to the apiServer fields and to plugin.Environment.GuardedWriteLockColocated with no other logic.
//
// THE QUESTION IS DATABASE IDENTITY. Never handle equality (a second *sql.DB on the same DSN is the same database, and the default configuration is exactly that), and never the
// presence of the function (a --plugin-db database can hold a copy of the function and a matching tenant row and still not be the database the tenant drop locks).
//
//   - core: not sharded (a tenant's row lives on one shard and its schedules on another), a dialect with a tenant table (PostgreSQL, SQL Server: not MySQL), and a store that
//     implements engine.GuardedScheduleStore. The core store and auth.TenantStore share DB.
//   - plugin: the dialect test first, as the core verdict makes it, then the handle the plugin actually gets (getPluginDB: PluginDB when non-nil, otherwise DB). With no separate
//     pool that is DB itself, co-located by construction. Otherwise both pools are probed and the two identities must be equal. A probe that fails is false, logged with its
//     code only.
func guardedLockVerdicts(ctx context.Context, in guardedVerdictInputs) (core, plugin bool) {
	log := in.Log
	if log == nil {
		log = slog.Default()
	}
	hasTenantTable := in.Driver == "postgres" || in.Driver == "mssql"
	if !hasTenantTable {
		log.InfoContext(ctx, "guarded schedule writes: not served, this dialect has no tenant row to lock", "driver", in.Driver)
		return false, false
	}
	core = in.coreColocated()
	if core {
		log.InfoContext(ctx, "guarded schedule writes: the core route is served")
	} else {
		log.InfoContext(ctx, "guarded schedule writes: the core route answers 501 incarnation_lock_unavailable", "sharded", in.Sharded)
	}
	plugin = in.pluginColocated(ctx, log)
	if plugin {
		log.InfoContext(ctx, "guarded schedule writes: the plugin route is served")
	}
	return core, plugin
}

func (in guardedVerdictInputs) coreColocated() bool {
	if in.Sharded {
		return false
	}
	_, ok := in.Store.(engine.GuardedScheduleStore)
	return ok
}

func (in guardedVerdictInputs) pluginColocated(ctx context.Context, log *slog.Logger) bool {
	if in.PluginDB == nil {
		return true
	}
	if in.DB == nil {
		return false
	}
	probe := probeGuardedLockIdentity
	if in.Driver == "mssql" {
		probe = probeMSSQLGuardedLockIdentity
	}
	engineID, err := probe(ctx, in.DB, "the engine database")
	if err != nil {
		log.WarnContext(ctx, "guarded schedule writes: the plugin route answers 501 incarnation_lock_unavailable until a restart re-probes", "reason", "the engine database's identity could not be read", "error", err)
		return false
	}
	pluginID, err := probe(ctx, in.PluginDB, "the plugin database")
	if err != nil {
		log.WarnContext(ctx, "guarded schedule writes: the plugin route answers 501 incarnation_lock_unavailable until a restart re-probes", "reason", "the plugin database's identity could not be read", "error", err)
		return false
	}
	if engineID != pluginID {
		log.InfoContext(ctx, "guarded schedule writes: the plugin pool is another database, so the plugin route answers 501 incarnation_lock_unavailable")
		return false
	}
	return true
}

// probeGuardedLockIdentity is the PostgreSQL identity: the cluster's system identifier and the database's OID, as --plugin-db's own check reads them.
func probeGuardedLockIdentity(ctx context.Context, db *sql.DB, label string) (guardedLockIdentity, error) {
	id, err := probeDatabaseIdentity(ctx, db, label)
	if err != nil {
		return guardedLockIdentity{}, err
	}
	return guardedLockIdentity{server: id.systemIdentifier, database: id.databaseOID}, nil
}

// probeMSSQLGuardedLockIdentity is the SQL Server identity: the server's name and DB_ID(). The error carries the error NUMBER only, because driver text can carry the DSN.
func probeMSSQLGuardedLockIdentity(ctx context.Context, db *sql.DB, label string) (guardedLockIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var id guardedLockIdentity
	var dbID sql.NullInt64
	err := db.QueryRowContext(ctx, `SELECT CAST(SERVERPROPERTY('ServerName') AS nvarchar(256)), CAST(DB_ID() AS bigint)`).Scan(&id.server, &dbID)
	if err != nil || !dbID.Valid || id.server == "" {
		var ms interface{ SQLErrorNumber() int32 }
		if errors.As(err, &ms) {
			return guardedLockIdentity{}, fmt.Errorf("%s: could not read the database identity (SQL Server error %d)", label, ms.SQLErrorNumber())
		}
		return guardedLockIdentity{}, fmt.Errorf("%s: could not read the database identity", label)
	}
	id.database = strconv.FormatInt(dbID.Int64, 10)
	return id, nil
}
