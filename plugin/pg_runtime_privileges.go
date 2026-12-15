package plugin

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// RuntimePrivilegeFinding is one forbidden privilege, with what is needed to
// say who can remove it. Every field is a catalog name or a fixed word; no
// connection data.
type RuntimePrivilegeFinding struct {
	Role        string // the actor: App, or a role App can SET ROLE to
	Privilege   string // INSERT, UPDATE, DELETE, TRUNCATE, TRIGGER or CREATE
	Kind        string // "relation", "schema" or "database"
	Object      string // "public.plugin_migrations", "admin", "<db>"
	Direct      bool   // Role == App and an ACL entry (table or any column) names App as grantee
	Public      bool   // an ACL entry for that privilege names PUBLIC (grantee 0)
	ObjectOwner string // relowner / nspowner / datdba, as a role name
	App         string // the runtime role the check was made for; names the actor in the inherited and SET-able remedies
}

// Remedy says who can remove the privilege, because that differs per finding.
func (f RuntimePrivilegeFinding) Remedy() string {
	if f.ObjectOwner == f.Role {
		return fmt.Sprintf("%s owns %s %s; transfer it to the plugin migration owner", f.Role, f.Kind, f.Object)
	}
	var parts []string
	if f.Direct {
		if f.Kind == "database" {
			parts = append(parts, fmt.Sprintf("revoke it as the database owner %s: REVOKE CREATE ON DATABASE %s FROM %s (--migrate-only revokes it only when its owner is, or can act as, %s)",
				f.ObjectOwner, quotePGIdent(f.Object), quotePGIdent(f.Role), f.ObjectOwner))
		} else {
			parts = append(parts, "revoked by --migrate-only with --plugin-migrate-db")
		}
	}
	if f.Public {
		parts = append(parts, fmt.Sprintf("granted to PUBLIC; revoke it from PUBLIC as its grantor (the object owner is %s)", f.ObjectOwner))
	}
	if len(parts) > 0 {
		return strings.Join(parts, "; and ")
	}
	if f.Role == f.App {
		return fmt.Sprintf("reaches %s through an inherited role; revoke that membership or the role's grant", f.App)
	}
	return fmt.Sprintf("held by %s, which %s can SET ROLE to; revoke it from %s or revoke %s from %s", f.Role, f.App, f.Role, f.Role, f.App)
}

// RuntimePrivilegeError lists the forbidden privileges found, at most 20.
type RuntimePrivilegeError struct {
	App      string
	Findings []RuntimePrivilegeFinding
}

func (e *RuntimePrivilegeError) Error() string {
	items := make([]string, 0, len(e.Findings))
	for _, f := range e.Findings {
		what := f.Kind + " " + f.Object
		if f.Kind == "relation" {
			what = f.Object
		}
		items = append(items, fmt.Sprintf("%s can %s %s (%s)", f.Role, f.Privilege, what, f.Remedy()))
	}
	return fmt.Sprintf("runtime role %s keeps privileges the plugin database forbids it: %s", e.App, strings.Join(items, "; "))
}

const runtimePrivilegesSQL = `
WITH app AS (SELECT r.oid FROM pg_catalog.pg_roles r WHERE r.rolname = $1::name),
     actors AS (
       SELECT r.oid, r.rolname FROM pg_catalog.pg_roles r
        WHERE r.rolname = $1::name OR pg_catalog.pg_has_role($1::name, r.oid, 'SET')),
     rels AS (
       SELECT c.oid, c.relacl, c.relowner, n.nspname || '.' || c.relname AS label
         FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
        WHERE (n.nspname = $2::name AND c.relname = 'plugin_migrations')
           OR (n.nspname = 'admin' AND c.relname = 'plugin_tables')),
     schemas AS (
       SELECT n.oid, n.nspacl, n.nspowner, n.nspname::text AS label FROM pg_catalog.pg_namespace n
        WHERE n.nspname IN ('cleat'::name, 'admin'::name, $2::name)),
     db AS (
       SELECT d.oid, d.datacl, d.datdba, d.datname::text AS label FROM pg_catalog.pg_database d
        WHERE d.datname = pg_catalog.current_database()),
     found(actor, rolname, priv, kind, label, acl, colacl_app, colacl_public, owner) AS (
       SELECT a.oid, a.rolname, w.p, 'relation', r.label, r.relacl, false, false, r.relowner
         FROM actors a, rels r,
              (VALUES ('INSERT'), ('UPDATE'), ('DELETE'), ('TRUNCATE'), ('TRIGGER')) AS w(p)
        WHERE pg_catalog.has_table_privilege(a.oid, r.oid, w.p)
       UNION ALL
       SELECT a.oid, a.rolname, c.p, 'relation', r.label, r.relacl,
              EXISTS (SELECT 1 FROM pg_catalog.pg_attribute att, pg_catalog.aclexplode(att.attacl) x
                       WHERE att.attrelid = r.oid AND x.grantee = (SELECT oid FROM app) AND x.privilege_type = c.p),
              EXISTS (SELECT 1 FROM pg_catalog.pg_attribute att, pg_catalog.aclexplode(att.attacl) x
                       WHERE att.attrelid = r.oid AND x.grantee = 0 AND x.privilege_type = c.p),
              r.relowner
         FROM actors a, rels r, (VALUES ('INSERT'), ('UPDATE')) AS c(p)
        WHERE pg_catalog.has_any_column_privilege(a.oid, r.oid, c.p)
       UNION ALL
       SELECT a.oid, a.rolname, 'CREATE', 'schema', s.label, s.nspacl, false, false, s.nspowner
         FROM actors a, schemas s WHERE pg_catalog.has_schema_privilege(a.oid, s.oid, 'CREATE')
       UNION ALL
       SELECT a.oid, a.rolname, 'CREATE', 'database', d.label, d.datacl, false, false, d.datdba
         FROM actors a, db d WHERE pg_catalog.has_database_privilege(a.oid, d.oid, 'CREATE'))
SELECT f.rolname::text, f.priv, f.kind, f.label,
       f.actor = (SELECT oid FROM app) AND (f.colacl_app OR EXISTS (
           SELECT 1 FROM pg_catalog.aclexplode(f.acl) x
            WHERE x.grantee = (SELECT oid FROM app) AND x.privilege_type = f.priv)) AS direct,
       f.colacl_public OR EXISTS (
           SELECT 1 FROM pg_catalog.aclexplode(f.acl) x
            WHERE x.grantee = 0 AND x.privilege_type = f.priv) AS public,
       o.rolname::text AS owner
  FROM found f JOIN pg_catalog.pg_roles o ON o.oid = f.owner
 ORDER BY 1, 2, 3, 4`

// CheckRuntimePrivileges reports, read-only, whether app, or any role app can
// SET ROLE to, can write <schema>.plugin_migrations or admin.plugin_tables
// (table- or column-level), or CREATE in the current database or in the schemas
// cleat, admin or <schema>. Grants are counted however they reach the role:
// directly, to PUBLIC, through an inherited role, or by ownership. Objects that
// do not exist are skipped. Relations and schemas are resolved through pg_class
// and pg_namespace and checked by oid, so the caller needs no USAGE on any
// schema and may be the runtime role itself. app and schema are bound as
// parameters. PostgreSQL only.
func CheckRuntimePrivileges(ctx context.Context, q rowsQuerier, schema, app string) error {
	rows, err := q.QueryContext(ctx, runtimePrivilegesSQL, app, schema)
	if err != nil {
		return err
	}
	defer rows.Close()
	type key struct{ role, priv, kind, object string }
	merged := map[key]*RuntimePrivilegeFinding{}
	var order []key
	for rows.Next() {
		f := RuntimePrivilegeFinding{App: app}
		if err := rows.Scan(&f.Role, &f.Privilege, &f.Kind, &f.Object, &f.Direct, &f.Public, &f.ObjectOwner); err != nil {
			return err
		}
		k := key{f.Role, f.Privilege, f.Kind, f.Object}
		if m, ok := merged[k]; ok {
			m.Direct = m.Direct || f.Direct
			m.Public = m.Public || f.Public
			continue
		}
		merged[k] = &f
		order = append(order, k)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(order) == 0 {
		return nil
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a.role != b.role {
			return a.role < b.role
		}
		if a.priv != b.priv {
			return a.priv < b.priv
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		return a.object < b.object
	})
	if len(order) > 20 {
		order = order[:20]
	}
	e := &RuntimePrivilegeError{App: app}
	for _, k := range order {
		e.Findings = append(e.Findings, *merged[k])
	}
	return e
}

// quotePGIdent quotes a PostgreSQL identifier the way lib/pq's
// QuoteIdentifier does. It is local because this package is linked into WASM
// guests, and lib/pq imports os/user, which does not build for wasip1.
func quotePGIdent(name string) string {
	if i := strings.IndexByte(name, 0); i >= 0 {
		name = name[:i]
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
