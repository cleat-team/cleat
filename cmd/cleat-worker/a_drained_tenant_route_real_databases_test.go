package main

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#3552 S5c-2b over HTTP on real databases, as the login the worker runs as (cleat_app on PostgreSQL,
// the cleat_app login in cleat_app_role on SQL Server): the three drained routes and recovery-key's
// incarnation, through the real handler and the real store. What the store's own races do is auth's tests';
// this is what a CLIENT sees.
//
// Every refusal is read back against the database BEFORE its body is examined: the flag, the row, the keys.
func TestTheDrainedRoutesOverHTTPAsTheAppLogin(t *testing.T) {
	for _, dialect := range []string{auth.DialectPostgres, auth.DialectMSSQL} {
		t.Run(dialect, func(t *testing.T) {
			owner := testutil.TestDB(t, testutil.Dialect(dialect))
			ctx := context.Background()
			var appDSN, driver, ph1 string
			switch dialect {
			case auth.DialectPostgres:
				appDSN, driver, ph1 = pgAppRoleDSN(t, owner, testutil.PostgresTestDSN()), "postgres", "$1"
			default:
				appDSN, driver, ph1 = mssqlAppRoleDSN(t, owner, os.Getenv("CLEAT_TEST_MSSQL")), "sqlserver", "@p1"
			}
			app, err := sql.Open(driver, appDSN)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { app.Close() })
			ts, err := auth.NewTenantStoreForDialect(app, dialect)
			if err != nil {
				t.Fatal(err)
			}
			f, _ := buildProvisionHTTP(t, nil)
			f.api.provisioner = ts
			f.api.schema = "public"
			orgName := "s5c2b-" + uuid.NewString()
			t.Cleanup(func() { _, _ = owner.Exec(`DELETE FROM admin.orgs WHERE name = `+ph1, orgName) })

			// Tenants are made by the principal the provision key carries, so the key's creator rule is real.
			var made []uuid.UUID
			newTenant := func(suspend bool) (uuid.UUID, auth.DropPlanHeader) {
				t.Helper()
				id := uuid.New()
				if _, err := ts.ProvisionTenant(ctx, auth.ProvisionRequest{TenantID: id, OrgName: orgName, Creator: "clew-service"}); err != nil {
					t.Fatalf("provision: %v", err)
				}
				made = append(made, id)
				if suspend {
					if err := ts.SetTenantSuspended(ctx, id, true); err != nil {
						t.Fatal(err)
					}
				}
				h, err := ts.DropPlanHeader(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return id, h
			}
			t.Cleanup(func() {
				for _, id := range made {
					_, _ = owner.Exec(`UPDATE admin.tenants SET suspended = `+map[string]string{auth.DialectPostgres: "true", auth.DialectMSSQL: "1"}[dialect]+` WHERE tenant_id = `+ph1, id.String())
					_, _ = ts.DropTenant(ctx, auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "cleanup"})
					_, _ = owner.Exec(`DELETE FROM admin.tenant_tombstones WHERE dropped_tenant_id = `+ph1, id.String())
					_, _ = owner.Exec(`DELETE FROM admin.tenant_api_keys WHERE tenant_id = `+ph1, id.String())
					_, _ = owner.Exec(`DELETE FROM admin.tenants WHERE tenant_id = `+ph1, id.String())
				}
			})
			flag := func(id uuid.UUID) (suspended, exists bool) {
				t.Helper()
				err := owner.QueryRowContext(ctx, `SELECT suspended FROM admin.tenants WHERE tenant_id = `+ph1, id.String()).Scan(&suspended)
				if err == sql.ErrNoRows {
					return false, false
				}
				if err != nil {
					t.Fatal(err)
				}
				return suspended, true
			}
			count := func(table, col string, id uuid.UUID) int {
				t.Helper()
				var n int
				if err := owner.QueryRowContext(ctx, `SELECT count(*) FROM `+table+` WHERE `+col+` = `+ph1, id.String()).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			do := func(id uuid.UUID, tail, key, body string, header ...string) (int, map[string]any) {
				t.Helper()
				req := drainedDoTo(f.chainFixture, id, tail, key, body, header...)
				return req.Code, drainedObject(t, req)
			}
			soon := time.Now().Add(time.Hour)
			confirm := func(id uuid.UUID) []string {
				return []string{"X-Confirm", id.String(), "X-Audit-Loss", "accepted"}
			}

			t.Run("g: suspend-drained", func(t *testing.T) {
				id, h := newTenant(false)
				// A past not_after: expired, the flag unchanged.
				code, body := do(id, "suspend-drained", f.adminKey, drainedBody(time.Now().Add(-time.Hour), i64p(h.DrainFence), h.Incarnation))
				if s, _ := flag(id); s {
					t.Fatalf("an expired suspend-drained set the flag")
				}
				if code != 409 || body["detail"] != "request_expired" || body["guarded"] != true {
					t.Fatalf("expired = %d %v", code, body)
				}
				// Another principal's key: the /suspend miss, nothing written.
				other, ho := newTenant(false)
				if _, err := owner.Exec(`UPDATE admin.tenants SET created_by = `+ph1+` WHERE tenant_id = `+map[string]string{auth.DialectPostgres: "$2", auth.DialectMSSQL: "@p2"}[dialect], "someone-else", other.String()); err != nil {
					t.Fatalf("UNMEASURED: re-attribute the tenant: %v", err)
				}
				code, body = do(other, "suspend-drained", f.provisionKey, drainedBody(soon, i64p(ho.DrainFence), ho.Incarnation))
				if s, _ := flag(other); s {
					t.Fatalf("a provision key suspended a tenant its principal did not create")
				}
				if code != 404 || body["error"] != "not found" || body["guarded"] != true {
					t.Fatalf("a tenant it did not create = %d %v", code, body)
				}
				// CONTROL: the creator's own key, settled tenant, current fence: 200, flag set.
				code, body = do(id, "suspend-drained", f.provisionKey, drainedBody(soon, i64p(h.DrainFence), h.Incarnation))
				if s, _ := flag(id); !s {
					t.Fatalf("CONTROL: the flag is not set after %d %v", code, body)
				}
				if code != 200 || body["suspended"] != true || body["fence"] != float64(h.DrainFence) || body["incarnation"] != float64(h.Incarnation) || body["guarded"] != true {
					t.Fatalf("CONTROL: suspend-drained = %d %v", code, body)
				}
				// A tenant that does not exist is the same 404.
				if code, body = do(uuid.New(), "suspend-drained", f.adminKey, drainedBody(soon, i64p(1), 1)); code != 404 || body["guarded"] != true {
					t.Fatalf("an unknown tenant = %d %v", code, body)
				}
			})

			t.Run("m: drop-drained, and resume-drained as the back-out", func(t *testing.T) {
				id, h := newTenant(true)
				// Expired: the tenant and its flag intact.
				code, body := do(id, "drop-drained", f.adminKey, drainedBody(time.Now().Add(-time.Hour), i64p(h.DrainFence), h.Incarnation), confirm(id)...)
				if s, exists := flag(id); !exists || !s || count("admin.tenant_tombstones", "dropped_tenant_id", id) != 0 {
					t.Fatalf("an expired drop-drained changed the tenant (suspended=%v exists=%v)", s, exists)
				}
				if code != 409 || body["detail"] != "request_expired" || body["guarded"] != true {
					t.Fatalf("expired drop-drained = %d %v", code, body)
				}
				// A stale fence: fence_moved, the tenant intact.
				code, body = do(id, "drop-drained", f.adminKey, drainedBody(soon, i64p(h.DrainFence-1), h.Incarnation), confirm(id)...)
				if _, exists := flag(id); !exists {
					t.Fatalf("a drop-drained with a stale fence dropped the tenant")
				}
				if code != 409 || body["detail"] != "fence_moved" {
					t.Fatalf("a stale fence = %d %v", code, body)
				}
				// The back-out: resume-drained with the incarnation resumes, and the fence moves.
				code, body = do(id, "resume-drained", f.adminKey, `{"incarnation":`+i64s(h.Incarnation)+`}`)
				if s, _ := flag(id); s || code != 200 || body["suspended"] != false || body["guarded"] != true {
					t.Fatalf("resume-drained = %d %v (suspended=%v)", code, body, s)
				}
				if body["fence"] == float64(h.DrainFence) {
					t.Fatalf("resume-drained did not move the fence from %d", h.DrainFence)
				}
				// The fence the resume moved the tenant to is the one the next suspend-drained carries.
				fence := int64(body["fence"].(float64))
				if code, body = do(id, "suspend-drained", f.adminKey, drainedBody(soon, i64p(fence), h.Incarnation)); code != 200 {
					t.Fatalf("suspend-drained after the back-out = %d %v", code, body)
				}
				// CONTROL: the drop, with the current fence, drops it; a repeat is already_dropped.
				code, body = do(id, "drop-drained", f.provisionKey, drainedBody(soon, i64p(fence), h.Incarnation), confirm(id)...)
				if _, exists := flag(id); exists || count("admin.tenant_tombstones", "dropped_tenant_id", id) != 1 {
					t.Fatalf("CONTROL: the tenant still exists or has no tombstone after %d %v", code, body)
				}
				if code != 200 || body["dropped"] != true || body["already_dropped"] != false || body["guarded"] != true {
					t.Fatalf("CONTROL: drop-drained = %d %v", code, body)
				}
				code, body = do(id, "drop-drained", f.provisionKey, drainedBody(soon, i64p(fence), h.Incarnation), confirm(id)...)
				if code != 200 || body["already_dropped"] != true || body["guarded"] != true {
					t.Fatalf("a repeat = %d %v", code, body)
				}
				// Another fence on the repeat, and a different incarnation: refusals, never already_dropped.
				if code, body = do(id, "drop-drained", f.provisionKey, drainedBody(soon, i64p(fence+1), h.Incarnation), confirm(id)...); code != 409 || body["detail"] != "fence_moved" {
					t.Fatalf("a repeat with another fence = %d %v", code, body)
				}
				if code, body = do(id, "drop-drained", f.provisionKey, drainedBody(soon, i64p(fence), h.Incarnation+1), confirm(id)...); code != 409 || body["detail"] != "incarnation_moved" {
					t.Fatalf("a repeat with another incarnation = %d %v", code, body)
				}
				// drop-drained of a tenant that never existed, with no tombstone: drop-checked's 404 body.
				if code, body = do(uuid.New(), "drop-drained", f.adminKey, drainedBody(soon, i64p(1), 1), confirm(uuid.New())...); code != 400 {
					t.Fatalf("a mismatched X-Confirm = %d %v, want 400", code, body)
				}
				ghost := uuid.New()
				if code, body = do(ghost, "drop-drained", f.adminKey, drainedBody(soon, i64p(1), 1), confirm(ghost)...); code != 404 || body["reason"] != "tenant_not_found" || body["guarded"] != true {
					t.Fatalf("an unknown tenant = %d %v", code, body)
				}
			})

			t.Run("o4: a held resume-drained that meets a replacement", func(t *testing.T) {
				// T (I1) is dropped and its id recreated, and the replacement is suspended. A resume-drained that
				// names I1 -- the one a client holds from before -- must not lift the replacement's suspension.
				id, h := newTenant(true)
				if _, err := ts.DropTenant(ctx, auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "o4"}); err != nil {
					t.Fatal(err)
				}
				if _, err := ts.DeleteTombstone(ctx, id); err != nil {
					t.Fatal(err)
				}
				if _, err := ts.ProvisionTenant(ctx, auth.ProvisionRequest{TenantID: id, OrgName: orgName, Creator: "clew-service"}); err != nil {
					t.Fatal(err)
				}
				if err := ts.SetTenantSuspended(ctx, id, true); err != nil {
					t.Fatal(err)
				}
				replacement, err := ts.DropPlanHeader(ctx, id)
				if err != nil || replacement.Incarnation == h.Incarnation {
					t.Fatalf("UNMEASURED: the id was not recreated: %+v, %v", replacement, err)
				}
				code, body := do(id, "resume-drained", f.adminKey, `{"incarnation":`+i64s(h.Incarnation)+`}`)
				if s, exists := flag(id); !exists || !s {
					t.Fatalf("a resume-drained for the first incarnation lifted the replacement's suspension (exists=%v suspended=%v)", exists, s)
				}
				if code != 409 || body["detail"] != "incarnation_moved" || body["guarded"] != true {
					t.Fatalf("resume-drained(I1) on the replacement = %d %v", code, body)
				}
			})

			t.Run("o5: recovery-key's incarnation", func(t *testing.T) {
				id, h := newTenant(false)
				// A tenant that is locked out: its provisional key has lapsed.
				past := map[string]string{auth.DialectPostgres: `now() - interval '1 hour'`, auth.DialectMSSQL: `DATEADD(hour, -1, SYSUTCDATETIME())`}[dialect]
				if _, err := owner.Exec(`UPDATE admin.tenant_api_keys SET expires_at = `+past+` WHERE tenant_id = `+ph1, id.String()); err != nil {
					t.Fatalf("UNMEASURED: lapse the keys: %v", err)
				}
				keys := count("admin.tenant_api_keys", "tenant_id", id)
				recover := func(body string) (int, map[string]any) {
					t.Helper()
					return do(id, "recovery-key", f.adminKey, body, "X-Confirm", id.String())
				}
				// Another incarnation: 409, nothing minted, the key rows unchanged.
				code, body := recover(`{"reason":"o5 drill","incarnation":` + i64s(h.Incarnation+1) + `}`)
				if got := count("admin.tenant_api_keys", "tenant_id", id); got != keys {
					t.Fatalf("a refused recovery-key left %d key rows, had %d", got, keys)
				}
				if code != 409 || body["detail"] != "incarnation_moved" || body["secret"] != nil {
					t.Fatalf("recovery-key with another incarnation = %d %v", code, body)
				}
				// CONTROL: its own incarnation mints.
				code, body = recover(`{"reason":"o5 drill","incarnation":` + i64s(h.Incarnation) + `}`)
				if code != http.StatusCreated || body["secret"] == nil || count("admin.tenant_api_keys", "tenant_id", id) != keys+1 {
					t.Fatalf("CONTROL: recovery-key with its incarnation = %d (keys %d, had %d)", code, count("admin.tenant_api_keys", "tenant_id", id), keys)
				}
				// Without the field: today's behaviour, on another locked-out tenant.
				id2, _ := newTenant(false)
				if _, err := owner.Exec(`UPDATE admin.tenant_api_keys SET expires_at = `+past+` WHERE tenant_id = `+ph1, id2.String()); err != nil {
					t.Fatal(err)
				}
				if code, body = do(id2, "recovery-key", f.adminKey, `{"reason":"o5 drill"}`, "X-Confirm", id2.String()); code != http.StatusCreated {
					t.Fatalf("recovery-key without the field = %d %v", code, body)
				}
			})
		})
	}
}

func i64s(n int64) string { return strconv.FormatInt(n, 10) }
