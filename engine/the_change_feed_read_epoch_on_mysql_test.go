package engine

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// T7: the epoch probe under a login with the application role's grant shape (deploy/mysql/900-app-role.sh: per-object grants, no global privilege).
// The harness is called in the PARENT, before any subtest, so only the parent can skip.
func TestTheMySQLEpochProbeUnderTheApplicationRolesGrantShape(t *testing.T) {
	h := newReadFixture(t, "r1")
	base, _ := mysqlChangeFeedDSN(t)
	baseCfg, err := mysql.ParseDSN(base)
	if err != nil {
		t.Fatalf("parse the DSN: %v", err)
	}
	metaEpoch := h.epoch()
	var serverUUID string
	if err := h.db.QueryRow(`SELECT @@server_uuid`).Scan(&serverUUID); err != nil {
		t.Fatalf("read @@server_uuid as the DSN's user: %v", err)
	}
	var version string
	_ = h.db.QueryRow(`SELECT VERSION()`).Scan(&version)
	t.Logf("MySQL %s", version)

	// grantShape creates a login of this subtest's own and grants it one of the two shapes the script writes.
	grantShape := func(t *testing.T, shape string) (user, pass string) {
		t.Helper()
		user = "c4553r_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
		pass = "Pw1_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		mustDo := func(stmt string) {
			t.Helper()
			if _, err := h.db.Exec(stmt); err != nil {
				t.Fatalf("setup: %s: %v (CREATE USER and GRANT need a privileged DSN; CI's is root)", stmt, err)
			}
		}
		mustDo(fmt.Sprintf("CREATE USER '%s'@'%%' IDENTIFIED BY '%s'", user, pass))
		t.Cleanup(func() { _, _ = h.db.Exec(fmt.Sprintf("DROP USER IF EXISTS '%s'@'%%'", user)) })
		db := h.dbName
		switch shape {
		case "tenant database":
			mustDo(fmt.Sprintf("GRANT ALL PRIVILEGES ON `%s`.* TO '%s'@'%%'", db, user))
		case "main database":
			rows, err := h.db.Query(`SELECT table_name FROM information_schema.tables WHERE table_schema = ? AND table_type = 'BASE TABLE'`, db)
			if err != nil {
				t.Fatalf("setup: list tables: %v", err)
			}
			var tables []string
			for rows.Next() {
				var n string
				if err := rows.Scan(&n); err != nil {
					t.Fatalf("setup: %v", err)
				}
				tables = append(tables, n)
			}
			rows.Close()
			for _, n := range tables {
				mustDo(fmt.Sprintf("GRANT SELECT ON `%s`.`%s` TO '%s'@'%%'", db, n, user))
				if n != "deployment_secrets" {
					mustDo(fmt.Sprintf("GRANT INSERT, UPDATE, DELETE ON `%s`.`%s` TO '%s'@'%%'", db, n, user))
				}
			}
			prs, err := h.db.Query(`SELECT routine_name FROM information_schema.routines WHERE routine_schema = ? AND routine_type = 'PROCEDURE'`, db)
			if err != nil {
				t.Fatalf("setup: list procedures: %v", err)
			}
			var procs []string
			for prs.Next() {
				var n string
				if err := prs.Scan(&n); err != nil {
					t.Fatalf("setup: %v", err)
				}
				procs = append(procs, n)
			}
			prs.Close()
			for _, n := range procs {
				mustDo(fmt.Sprintf("GRANT EXECUTE ON PROCEDURE `%s`.`%s` TO '%s'@'%%'", db, n, user))
			}
		}
		// Setup check: no global privilege beyond USAGE.
		grants, err := h.db.Query(fmt.Sprintf("SHOW GRANTS FOR '%s'@'%%'", user))
		if err != nil {
			t.Fatalf("setup: SHOW GRANTS: %v", err)
		}
		defer grants.Close()
		for grants.Next() {
			var g string
			if err := grants.Scan(&g); err != nil {
				t.Fatalf("setup: %v", err)
			}
			if strings.Contains(g, " ON *.* ") && !strings.HasPrefix(g, "GRANT USAGE ON *.*") {
				t.Fatalf("setup: the login holds a global privilege (%s), so it does not have the application role's grant shape", g)
			}
		}
		return user, pass
	}
	openAs := func(t *testing.T, user, pass string) *sql.DB {
		t.Helper()
		cfg := baseCfg.Clone()
		cfg.User, cfg.Passwd, cfg.DBName = user, pass, h.dbName
		db, err := sql.Open("mysql", cfg.FormatDSN())
		if err != nil {
			t.Fatalf("open as %s: %v", user, err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}

	for _, shape := range []string{"main database", "tenant database"} {
		t.Run(shape, func(t *testing.T) {
			user, pass := grantShape(t, shape)

			t.Run("allowed", func(t *testing.T) {
				var buf syncBuf
				st := NewMySQLStore(openAs(t, user, pass)).WithLogger(slog.New(slog.NewTextHandler(&buf, nil)))
				c := latestMy(t, st)
				if want := effectiveEpoch(metaEpoch, serverUUID); c.Epoch != want || c.Epoch == metaEpoch {
					t.Fatalf("epoch %q, want the hash of the feed UUID and @@server_uuid %q (and not the bare feed UUID %q)", c.Epoch, want, metaEpoch)
				}
				if !strings.Contains(buf.String(), "probe: allowed") {
					t.Fatalf("no 'allowed' log line: %q", buf.String())
				}
			})

			for _, tc := range []struct {
				code uint16
				stmt string
			}{
				{1142, "SELECT CAST(COUNT(*) AS CHAR) FROM mysql.user"},
				{1227, "SET GLOBAL max_connections = @@GLOBAL.max_connections"},
			} {
				t.Run(fmt.Sprintf("refused %d", tc.code), func(t *testing.T) {
					pool := openAs(t, user, pass) // its own pool: the refused line is logged once per pool
					var got string
					err := pool.QueryRow(tc.stmt).Scan(&got)
					var me *mysql.MySQLError
					if !asMySQLErr(err, &me) || me.Number != tc.code {
						t.Fatalf("setup: the substituted statement gave %v, want MySQL error %d for this login", err, tc.code)
					}
					var buf syncBuf
					st := NewMySQLStore(pool).WithLogger(slog.New(slog.NewTextHandler(&buf, nil)))
					p, err := st.ReadChanges(context.Background(), ChangeFeedRead{DefName: readDef, Latest: true, mysqlIdentitySQL: tc.stmt})
					if err != nil {
						t.Fatalf("a refused probe must fall back, not fail: %v", err)
					}
					if p.Next.Epoch != metaEpoch {
						t.Fatalf("epoch %q, want exactly the feed's own UUID %q", p.Next.Epoch, metaEpoch)
					}
					if _, err := st.ReadChanges(context.Background(), ChangeFeedRead{DefName: readDef, Latest: true, mysqlIdentitySQL: tc.stmt}); err != nil {
						t.Fatalf("second read: %v", err)
					}
					log := buf.String()
					if n := strings.Count(log, "probe: refused"); n != 1 || !strings.Contains(log, fmt.Sprintf("MySQL error %d", tc.code)) {
						t.Fatalf("want one refused line naming error %d, got %d in %q", tc.code, n, log)
					}
				})
			}
		})
	}
}

func asMySQLErr(err error, target **mysql.MySQLError) bool {
	for err != nil {
		if me, ok := err.(*mysql.MySQLError); ok {
			*target = me
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
