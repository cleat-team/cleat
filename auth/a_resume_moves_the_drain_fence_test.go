package auth_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// TestTenantDrainFenceRuntime covers S5d (c), (c2), (l), (e) and the tombstone, as the runtime role on each
// dialect: every write of suspended = false moves the tenant's drain fence to a larger value and no write of
// true does, the drop plan's header reads the fence and the database's clock, and a drop copies the fence
// onto the tombstone.
func TestTenantDrainFenceRuntime(t *testing.T) {
	for _, dialect := range []plugin.Dialect{plugin.DialectPostgres, plugin.DialectMSSQL} {
		t.Run(string(dialect), func(t *testing.T) {
			f := newCheckedDropDB(t, dialect, func(t *testing.T, db *sql.DB) {
				testutil.SetupFullSchema(t, db, testutil.Dialect(dialect))
			})
			header := func(t *testing.T, id uuid.UUID) auth.DropPlanHeader {
				t.Helper()
				h, err := f.store.DropPlanHeader(t.Context(), id)
				if err != nil || h.DrainFence <= 0 {
					t.Fatalf("drop plan header of %s = %+v, %v", id, h, err)
				}
				return h
			}

			t.Run("a resume moves the fence and a suspend does not", func(t *testing.T) {
				id := uuid.New()
				f.provision(t, id) // provisioned, then suspended
				before := header(t, id)
				if !before.Suspended {
					t.Fatalf("fixture tenant is not suspended: %+v", before)
				}

				got, err := f.store.SetTenantSuspendedReturning(t.Context(), id, false)
				if err != nil || got.DrainFence <= before.DrainFence {
					t.Fatalf("resume answered %+v (%v), want a fence above %d", got, err, before.DrainFence)
				}
				after := header(t, id)
				if after.Suspended || after.DrainFence != got.DrainFence || after.Incarnation != got.Incarnation || after.Incarnation != before.Incarnation {
					t.Fatalf("after resume the header is %+v, the write answered %+v, before %+v", after, got, before)
				}

				// A suspend, by either writer, leaves the fence where the resume put it.
				suspend, err := f.store.SetTenantSuspendedReturning(t.Context(), id, true)
				if err != nil || suspend != got {
					t.Fatalf("suspend answered %+v (%v), want %+v", suspend, err, got)
				}
				if h := header(t, id); !h.Suspended || h.DrainFence != got.DrainFence {
					t.Fatalf("after SetTenantSuspended(true) the header is %+v, want the fence %d", h, got.DrainFence)
				}
				if err := f.store.SetTenantSuspended(t.Context(), id, false); err != nil {
					t.Fatal(err)
				}
				second := header(t, id)
				if second.DrainFence <= got.DrainFence {
					t.Fatalf("a second resume left the fence at %d, want above %d", second.DrainFence, got.DrainFence)
				}
				if err := f.store.SuspendTenantByCreator(t.Context(), id, "checked-fixture"); err != nil {
					t.Fatal(err)
				}
				if h := header(t, id); !h.Suspended || h.DrainFence != second.DrainFence {
					t.Fatalf("after SuspendTenantByCreator the header is %+v, want the fence %d", h, second.DrainFence)
				}
			})

			t.Run("a resume of a tenant that was never suspended moves the fence", func(t *testing.T) {
				id := uuid.New()
				if _, err := f.store.ProvisionTenant(t.Context(), auth.ProvisionRequest{TenantID: id, OrgName: "checked-drop-fixtures", Creator: "checked-fixture"}); err != nil {
					t.Fatal(err)
				}
				before := header(t, id)
				if before.Suspended {
					t.Fatalf("a newly provisioned tenant is suspended: %+v", before)
				}
				got, err := f.store.SetTenantSuspendedReturning(t.Context(), id, false)
				if err != nil || got.DrainFence <= before.DrainFence {
					t.Fatalf("resume of an unsuspended tenant answered %+v (%v), want a fence above %d", got, err, before.DrainFence)
				}
				if h := header(t, id); h.DrainFence != got.DrainFence {
					t.Fatalf("header fence = %d, the write answered %d", h.DrainFence, got.DrainFence)
				}
			})

			t.Run("no row", func(t *testing.T) {
				other := uuid.New()
				f.provision(t, other)
				before := header(t, other)
				for _, suspended := range []bool{true, false} {
					if _, err := f.store.SetTenantSuspendedReturning(t.Context(), uuid.New(), suspended); !errors.Is(err, auth.ErrTenantNotFound) {
						t.Fatalf("SetTenantSuspendedReturning(unknown, %v) = %v, want ErrTenantNotFound", suspended, err)
					}
				}
				if err := f.store.SetTenantSuspended(t.Context(), uuid.New(), false); !errors.Is(err, auth.ErrTenantNotFound) {
					t.Fatalf("SetTenantSuspended(unknown) = %v, want ErrTenantNotFound", err)
				}
				if h := header(t, other); h.DrainFence != before.DrainFence {
					t.Fatalf("an unknown id moved another tenant's fence from %d to %d", before.DrainFence, h.DrainFence)
				}
			})

			t.Run("the header carries the database clock and the fence", func(t *testing.T) {
				id := uuid.New()
				f.provision(t, id)
				clock := "SELECT clock_timestamp()"
				if dialect == plugin.DialectMSSQL {
					clock = "SELECT SYSUTCDATETIME()"
				}
				read := func() time.Time {
					var at time.Time
					if err := f.runtime.QueryRowContext(t.Context(), clock).Scan(&at); err != nil {
						t.Fatal(err)
					}
					return at
				}
				before := read()
				h := header(t, id)
				after := read()
				if h.Now.Before(before) || h.Now.After(after) {
					t.Fatalf("header now %s is not between the database clock reads %s and %s", h.Now, before, after)
				}
				if h.Now.Location() != time.UTC {
					t.Fatalf("header now is in %s, want UTC", h.Now.Location())
				}
				var owned int64
				if err := f.owner.QueryRowContext(t.Context(), "SELECT drain_fence FROM admin.tenants WHERE tenant_id = "+f.placeholder(), id.String()).Scan(&owned); err != nil {
					t.Fatal(err)
				}
				if h.DrainFence != owned {
					t.Fatalf("header fence = %d, the row holds %d", h.DrainFence, owned)
				}
			})

			t.Run("a drop copies the fence onto the tombstone", func(t *testing.T) {
				id := uuid.New()
				f.provision(t, id)
				h := header(t, id)
				if _, err := f.store.DropTenant(t.Context(), auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "checked-fixture"}); err != nil {
					t.Fatal(err)
				}
				var fence sql.NullInt64
				if err := f.owner.QueryRowContext(t.Context(), "SELECT drain_fence FROM admin.tenant_tombstones WHERE dropped_tenant_id = "+f.placeholder(), id.String()).Scan(&fence); err != nil {
					t.Fatal(err)
				}
				if !fence.Valid || fence.Int64 != h.DrainFence {
					t.Fatalf("tombstone drain_fence = %+v, want %d", fence, h.DrainFence)
				}
			})
		})
	}
}
