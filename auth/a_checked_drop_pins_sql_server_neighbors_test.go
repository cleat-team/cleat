package auth_test

import (
	"context"
	"database/sql"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugins/auditlog"
)

func checkSQLServerAuditPinNeighbors(t *testing.T, f *checkedDropDB, other, schema string, otherWriter, writer *auditlog.Plugin, writerDB *sql.DB) {
	for _, mode := range []string{"populated", "empty", "rowless neighbor"} {
		t.Run(mode, func(t *testing.T) {
			// Make the UUID bytes outside SQL Server's low-order comparison byte
			// identical. The actual engine sort below still checks key order.
			idsIn := [4]uuid.UUID{}
			seed := uuid.New()
			for i := range idsIn {
				idsIn[i] = seed
				idsIn[i][15] = byte(32 + i*32)
			}
			rows, err := f.owner.QueryContext(t.Context(), `SELECT CONVERT(varchar(36), tenant_id) FROM (VALUES
				(CAST(@p1 AS uniqueidentifier)), (CAST(@p2 AS uniqueidentifier)),
				(CAST(@p3 AS uniqueidentifier)), (CAST(@p4 AS uniqueidentifier))) a(tenant_id) ORDER BY tenant_id`,
				idsIn[0].String(), idsIn[1].String(), idsIn[2].String(), idsIn[3].String())
			if err != nil {
				t.Fatal(err)
			}
			var ids []uuid.UUID
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					_ = rows.Close()
					t.Fatal(err)
				}
				ids = append(ids, uuid.MustParse(id))
			}
			if err := rows.Close(); err != nil || len(ids) != 4 {
				t.Fatalf("SQL Server uniqueidentifier ordering: %v, %v", ids, err)
			}
			p, q, target, u := ids[0], ids[1], ids[2], ids[3]
			inc := f.provision(t, target)
			f.provision(t, p)
			f.provision(t, q)
			f.provision(t, u)
			t.Cleanup(func() {
				auth.SetDropHooks(f.store, nil, nil, nil, nil, nil)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				for _, id := range ids {
					if _, err := f.store.DropTenant(ctx, auth.DropRequest{TenantID: id, DroppedBy: "checked-fixture"}); err != nil {
						t.Errorf("remove SQL Server pin fixture tenant: %v", err)
					}
				}
			})

			for _, id := range []uuid.UUID{p, u} {
				recordDropAccess(writer, id, "/checked/neighbor-original")
				waitDropEvents(t, f, schema, id, 1)
				checkedDropExec(t, f.owner, "INSERT INTO "+schema+".audit_chain_heads (tenant_id, seq, hash, stream) VALUES (@p1, 0, REPLICATE('0', 64), 'domain')", id.String())
			}
			for _, stream := range []string{"access", "domain"} {
				checkedDropExec(t, f.owner, "INSERT INTO "+schema+".audit_chain_heads (tenant_id, seq, hash, stream) VALUES (@p1, 0, REPLICATE('0', 64), @p2)", q.String(), stream)
			}
			want := []uuid.UUID{p, u}
			if mode == "empty" {
				recordDropAccess(otherWriter, target, "/checked/other")
				waitDropEvents(t, f, other, target, 1)
			} else {
				recordDropAccess(writer, target, "/checked/target")
				waitDropEvents(t, f, schema, target, 1)
				checkedDropExec(t, f.owner, "INSERT INTO "+schema+".audit_chain_heads (tenant_id, seq, hash, stream) VALUES (@p1, 0, REPLICATE('0', 64), 'domain')", target.String())
				want = []uuid.UUID{p, target, u}
			}
			rows, err = f.owner.QueryContext(t.Context(), "SELECT CONVERT(varchar(36), tenant_id) FROM (SELECT DISTINCT tenant_id FROM "+schema+
				".audit_events WHERE tenant_id BETWEEN CAST(@p1 AS uniqueidentifier) AND CAST(@p2 AS uniqueidentifier)) n ORDER BY tenant_id",
				p.String(), u.String())
			if err != nil {
				t.Fatal(err)
			}
			var neighbors []uuid.UUID
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					_ = rows.Close()
					t.Fatal(err)
				}
				neighbors = append(neighbors, uuid.MustParse(id))
			}
			if err := rows.Close(); err != nil || !slices.Equal(neighbors, want) {
				t.Fatalf("unexpected events-index neighbors %v, want %v: %v", neighbors, want, err)
			}
			expected := f.expect(t, target, map[string]*sql.DB{other: f.runtime, schema: writerDB})
			newContender := func(label string) (*auditlog.Plugin, string) {
				t.Helper()
				dsn, err := url.Parse(f.runtimeDSN)
				if err != nil {
					t.Fatal(err)
				}
				dsn.User = url.UserPassword(dsn.User.Username()+"_"+schema, "Checked_Second_Fixture_43!")
				tag := "cleat-pin-" + label + "-" + uuid.NewString()
				query := dsn.Query()
				query.Set("app name", tag)
				dsn.RawQuery = query.Encode()
				db, err := sql.Open("sqlserver", dsn.String())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				p, _ := f.auditWriter(t, db)
				return p, tag
			}
			pw, _ := newContender("P")
			uw, utag := newContender("U")
			qw, qtag := newContender("Q")
			auth.SetDropHooks(f.store, nil, nil, func() {
				recordDropAccess(pw, p, "/checked/P")
				recordDropAccess(uw, u, "/checked/U")
				waitDropEvents(t, f, schema, p, 2)
				if mode == "empty" {
					waitSQLServerDropContender(t, f.owner, utag, schema, u, "/checked/U")
				} else {
					waitDropEvents(t, f, schema, u, 2)
				}
				if mode == "rowless neighbor" {
					recordDropAccess(qw, q, "/checked/Q")
					waitSQLServerDropContender(t, f.owner, qtag, schema, q, "/checked/Q")
				}
			}, nil, nil)
			req := auth.DropRequest{TenantID: target, DroppedBy: "checked-fixture", Incarnation: &inc, AuditExpectation: &expected}
			res, err := f.store.DropTenant(t.Context(), req)
			auth.SetDropHooks(f.store, nil, nil, nil, nil, nil)
			if err != nil || res.AuditExpectation != "matched" {
				t.Fatalf("SQL Server pin case %s: %+v, %v", mode, res, err)
			}
			waitDropEvents(t, f, schema, u, 2)
			if mode == "rowless neighbor" {
				waitDropEvents(t, f, schema, q, 1)
			}
			t.Logf("%s pin case used GUID order %s < %s < %s < %s", mode, p, q, target, u)
		})
	}
}

func waitSQLServerDropContender(t *testing.T, owner *sql.DB, tag, schema string, id uuid.UUID, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		var blocked int
		if err := owner.QueryRowContext(ctx, `SELECT count(*) FROM sys.dm_exec_requests r
			JOIN sys.dm_exec_sessions s ON s.session_id = r.session_id
			WHERE s.program_name = @p1 AND r.wait_type LIKE 'LCK[_]%' AND r.blocking_session_id <> 0`, tag).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked == 1 {
			return
		}
		var appended int
		if err := owner.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+schema+".audit_events WITH (READPAST, READCOMMITTEDLOCK) WHERE tenant_id = @p1 AND path = @p2", id.String(), path).Scan(&appended); err != nil {
			t.Fatal(err)
		}
		if appended != 0 {
			t.Errorf("contender %s appended before the SQL Server pin was released", tag)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("contender %s never waited for the SQL Server pin", tag)
}
