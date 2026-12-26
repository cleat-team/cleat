package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestCheckPluginRuntimeRole drives the production role check with scratch
// roles, so cleat_app and cleat_sweep are never altered.
func TestCheckPluginRuntimeRole(t *testing.T) {
	if testing.Short() {
		t.Skip("needs a live database")
	}
	admin := dbTestAdminDSN(t)
	if admin == "" {
		t.Skip("no PostgreSQL test database configured")
	}
	pg := deployDialect{"postgres", "CLEAT_TEST_POSTGRES", "postgres"}
	tag := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000)
	app, sweep := "cleat4879w_app_"+tag, "cleat4879w_sweep_"+tag

	roleAdmin, err := sql.Open("postgres", admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { roleAdmin.Close() })
	// Role cleanup is registered BEFORE the database, so the database (which
	// holds the grants and ownership) is dropped first; a failed DROP ROLE fails.
	t.Cleanup(func() {
		for _, r := range []string{app, sweep} {
			if _, err := roleAdmin.Exec("DROP ROLE IF EXISTS " + r); err != nil {
				t.Errorf("drop scratch role %s: %v", r, err)
			}
		}
	})
	for _, q := range []string{
		fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD 'pw4879w' NOINHERIT", app),
		fmt.Sprintf("CREATE ROLE %s NOLOGIN", sweep),
	} {
		if _, err := roleAdmin.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_, scratch := deployScratchNamed(t, pg, "cleat_4879w_")
	name := pluginBootDatabaseName(t, scratch)
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(app, "pw4879w")
	u.Path = "/" + name
	exec := func(q string) {
		t.Helper()
		if _, err := scratch.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	roles := runtimeRoles{App: app, Sweep: sweep}
	member := "GRANT " + sweep + " TO " + app + " WITH INHERIT FALSE, SET TRUE"
	unmember := "REVOKE " + sweep + " FROM " + app

	cases := []struct {
		name      string
		setup     string
		undo      string
		migrating bool
		roles     runtimeRoles
		schema    string
		want      string // "" = nil
		noPin     bool   // open the pool WITHOUT the worker's search_path pin
	}{
		{"ok", member, unmember, false, roles, "public", "", false},
		{"not a member", "", "", false, roles, "public", "cannot SET ROLE " + sweep, false},
		{"SET disabled", "GRANT " + sweep + " TO " + app + " WITH INHERIT FALSE, SET FALSE", unmember, false, roles, "public", "cannot SET ROLE " + sweep, false},
		{"inherits the sweep role", "ALTER ROLE " + app + " INHERIT; GRANT " + sweep + " TO " + app + " WITH INHERIT TRUE, SET TRUE",
			unmember + "; ALTER ROLE " + app + " NOINHERIT", false, roles, "public", "has " + sweep + "'s privileges without SET ROLE", false},
		{"sweep role absent, serving", member, unmember, false, runtimeRoles{app, sweep + "_nope"}, "public", "does not exist on the plugin database's cluster", false},
		{"sweep role absent, migrating", member, unmember, true, runtimeRoles{app, sweep + "_nope"}, "public", "", false},
		{"BYPASSRLS", member + "; ALTER ROLE " + app + " BYPASSRLS", unmember + "; ALTER ROLE " + app + " NOBYPASSRLS", false, roles, "public", "has BYPASSRLS", false},
		{"owns the database", member + "; ALTER DATABASE " + name + " OWNER TO " + app, "ALTER DATABASE " + name + " OWNER TO CURRENT_USER; " + unmember, false, roles, "public", "owns the plugin database", false},
		{"owns a schema object", member + "; CREATE SCHEMA p4879w AUTHORIZATION " + app, "DROP SCHEMA p4879w; " + unmember, false, roles, "p4879w", "owns schema p4879w", false},
		// Ownership reached only by SET ROLE (INHERIT FALSE, SET TRUE) is still ownership: the runtime login could assume it and rewrite the table's policies.
		{"SET-only member of a table owner", member + "; CREATE ROLE p4879_setown NOLOGIN; CREATE TABLE public.p4879_setowned (a int); ALTER TABLE public.p4879_setowned OWNER TO p4879_setown; GRANT p4879_setown TO " + app + " WITH INHERIT FALSE, SET TRUE",
			"DROP TABLE public.p4879_setowned; DROP ROLE p4879_setown; " + unmember, false, roles, "public", "owns public.p4879_setowned", false},
		// A role the login can SET to that INHERITs the owner without being able to SET it: both direct predicates are false for the login itself.
		{"mixed chain to a table owner", member + "; CREATE ROLE p4879_mid NOLOGIN; CREATE ROLE p4879_chown NOLOGIN; CREATE TABLE public.p4879_chowned (a int); ALTER TABLE public.p4879_chowned OWNER TO p4879_chown; GRANT p4879_chown TO p4879_mid WITH INHERIT TRUE, SET FALSE; GRANT p4879_mid TO " + app + " WITH INHERIT FALSE, SET TRUE",
			"DROP TABLE public.p4879_chowned; DROP ROLE p4879_mid; DROP ROLE p4879_chown; " + unmember, false, roles, "public", "owns public.p4879_chowned", false},
		// ADMIN OPTION alone on an owner role: the login could grant itself the membership.
		{"ADMIN OPTION on a table owner", member + "; CREATE ROLE p4879_admown NOLOGIN; CREATE TABLE public.p4879_admowned (a int); ALTER TABLE public.p4879_admowned OWNER TO p4879_admown; GRANT p4879_admown TO " + app + " WITH ADMIN TRUE, INHERIT FALSE, SET FALSE",
			"DROP TABLE public.p4879_admowned; DROP ROLE p4879_admown; " + unmember, false, roles, "public", "owns public.p4879_admowned", false},
		// ADMIN OPTION on an intermediate role that reaches an owner: the login cannot SET it yet, but being a member with ADMIN OPTION lets it grant itself SET and act through it.
		{"ADMIN OPTION on an intermediate role", member + "; CREATE ROLE p4879_admmid NOLOGIN; CREATE ROLE p4879_admown2 NOLOGIN; CREATE TABLE public.p4879_admowned2 (a int); ALTER TABLE public.p4879_admowned2 OWNER TO p4879_admown2; GRANT p4879_admown2 TO p4879_admmid WITH INHERIT TRUE, SET FALSE; GRANT p4879_admmid TO " + app + " WITH ADMIN TRUE, INHERIT FALSE, SET FALSE",
			"DROP TABLE public.p4879_admowned2; DROP ROLE p4879_admmid; DROP ROLE p4879_admown2; " + unmember, false, roles, "public", "owns public.p4879_admowned2", false},
		// ADMIN OPTION on the sweep role: an INHERIT FALSE grant plus ADMIN lets the login grant itself INHERIT and activate the sweep policy.
		{"ADMIN OPTION on the sweep role", member + "; REVOKE " + sweep + " FROM " + app + "; GRANT " + sweep + " TO " + app + " WITH INHERIT FALSE, SET TRUE, ADMIN TRUE",
			unmember, false, roles, "public", "ADMIN OPTION on " + sweep, false},
		{"search_path not pinned", member, unmember, false, roles, "public", `search_path is "$user", public`, true},
		// A role-level setting loses to the URL's pin, which is why the worker always appends it.
		{"role search_path loses to the pin", member + "; ALTER ROLE " + app + " SET search_path = elsewhere", unmember + "; ALTER ROLE " + app + " RESET search_path", false, roles, "public", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != "" {
				for _, q := range strings.Split(tc.setup, "; ") {
					exec(q)
				}
			}
			// A fresh pool per case: role settings and attributes are read at connect.
			dsn := pluginDatabaseDSN(u.String(), tc.schema)
			if tc.noPin {
				dsn = u.String()
			}
			p, err := sql.Open("postgres", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			err = checkPluginRuntimeRole(context.Background(), p, tc.schema, tc.roles, tc.migrating)
			if tc.undo != "" {
				for _, q := range strings.Split(tc.undo, "; ") {
					exec(q)
				}
			}
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("want nil, got %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}
