package auth_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
)

// cleat#3552 S5c-2b (o5): MintRecoveryKey's optional incarnation, as the runtime role on each dialect.
//
// A recovery key is a working credential for a tenant's data. A caller that meant tenant T (incarnation I1)
// must not be handed a key for whatever took T's id after T was dropped, and the compare is made under the
// tenant row's lock, so a concurrent drop and recreate cannot slip between the compare and the insert.

// keyless lapses every key of the tenant, so MintRecoveryKey's "no live key" guard passes: ProvisionTenant
// leaves a provisional key behind, and a tenant with one is not locked out.
func (f *checkedDropDB) keyless(t *testing.T, id uuid.UUID) {
	t.Helper()
	past := `now() - interval '1 hour'`
	if f.dialect == plugin.DialectMSSQL {
		past = `DATEADD(hour, -1, SYSUTCDATETIME())`
	}
	if _, err := f.owner.ExecContext(t.Context(), `UPDATE admin.tenant_api_keys SET expires_at = `+past+` WHERE tenant_id = `+f.placeholder(), id.String()); err != nil {
		t.Fatalf("UNMEASURED: lapse the tenant's keys: %v", err)
	}
	keys, err := f.store.ListKeys(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if s := k.Status(f.dbClock(t)); s == "active" || s == "provisional" {
			t.Fatalf("UNMEASURED: key %s still reads %s after it was lapsed", k.KeyID, s)
		}
	}
}

func (f *checkedDropDB) keyRows(t *testing.T, id uuid.UUID) int64 {
	t.Helper()
	return f.count(t, "admin.tenant_api_keys", "tenant_id", id)
}

func TestDrainedRecoveryKeyIncarnation(t *testing.T) {
	for _, dialect := range drainedDialects {
		t.Run(string(dialect), func(t *testing.T) {
			f := newDrainedDB(t, dialect)
			ctx := t.Context()

			t.Run("o5: a recreated id", func(t *testing.T) {
				id := uuid.New()
				first, second := f.recreated(t, id, false) // the replacement is live, not suspended
				f.keyless(t, id)
				rows := f.keyRows(t, id)

				_, err := f.store.MintRecoveryKey(ctx, id, "o5", &first.Incarnation)
				// Read back BEFORE the reply is examined: nothing was minted for the replacement.
				if got := f.keyRows(t, id); got != rows {
					t.Fatalf("a mint for the first incarnation left %d key rows on the replacement, had %d", got, rows)
				}
				if !isIncarnationMoved(err, first.Incarnation) {
					t.Fatalf("MintRecoveryKey(I1) on a recreated I2 = %v, want incarnation_moved", err)
				}
				// The refusal is not the one for a live key or a suspension: it is its own.
				var refused *auth.RecoveryRefusedError
				if errors.As(err, &refused) {
					t.Fatalf("the refusal is %v, a state refusal, not the incarnation's", refused)
				}

				// CONTROL: the replacement's own incarnation mints.
				key, err := f.store.MintRecoveryKey(ctx, id, "o5", &second.Incarnation)
				if err != nil || key.Secret == "" {
					t.Fatalf("CONTROL: MintRecoveryKey(I2) = %+v, %v", key, err)
				}
				if got := f.keyRows(t, id); got != rows+1 {
					t.Fatalf("after the control mint the tenant has %d key rows, want %d", got, rows+1)
				}

				// Without the field: today's behaviour, bound by id alone.
				other := uuid.New()
				f.liveTenant(t, other)
				f.keyless(t, other)
				if key, err := f.store.MintRecoveryKey(ctx, other, "o5", nil); err != nil || key.Secret == "" {
					t.Fatalf("MintRecoveryKey with no incarnation = %+v, %v", key, err)
				}
			})

			t.Run("o5: the compare is made under the row lock", func(t *testing.T) {
				// A mint held after its compare (I1 matched), and a suspend, a drop, a tombstone delete and a
				// recreate queued behind it. They cannot start until the mint commits, so the key it writes is
				// for I1, goes with I1's drop, and the replacement's keys are not it.
				id := uuid.New()
				h := f.liveTenant(t, id)
				f.keyless(t, id)
				g := newGate()
				s := f.hooked(t)
				auth.SetRecoveryHooks(s, g.hook())
				minted := make(chan struct {
					key auth.RecoveryKey
					err error
				}, 1)
				go func() {
					key, err := s.MintRecoveryKey(ctx, id, "o5-held", &h.Incarnation)
					minted <- struct {
						key auth.RecoveryKey
						err error
					}{key, err}
				}()
				g.waitReached(t)
				t.Cleanup(g.open)

				chain := make(chan error, 1)
				go func() {
					if err := f.store.SetTenantSuspended(ctx, id, true); err != nil {
						chain <- err
						return
					}
					if _, err := f.store.DropTenant(ctx, auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "checked-fixture"}); err != nil {
						chain <- err
						return
					}
					if _, err := f.store.DeleteTombstone(ctx, id); err != nil {
						chain <- err
						return
					}
					// The replacement is made without a key, so "its key list is empty" is a fact about the mint.
					ins := `INSERT INTO admin.tenants (tenant_id, name, display_name) VALUES ($1, $2, $2)`
					if f.dialect == plugin.DialectMSSQL {
						ins = `INSERT INTO admin.tenants (tenant_id, name, display_name) VALUES (@p1, @p2, @p2)`
					}
					_, err := f.owner.ExecContext(ctx, ins, id.String(), "replacement-"+id.String()[:8])
					chain <- err
				}()
				f.waitBlocked(t, "the suspend queued behind the held mint")
				select {
				case err := <-chain:
					t.Fatalf("the drop chain ran (%v) while the mint held the tenant row", err)
				default:
				}
				g.open()
				var m struct {
					key auth.RecoveryKey
					err error
				}
				m = within(t, minted, "the held mint")
				if m.err != nil {
					t.Fatalf("the held mint = %v", m.err)
				}
				if err := within(t, chain, "the drop chain"); err != nil {
					t.Fatalf("the drop and recreate chain = %v", err)
				}
				f.assertTenant(t, id, 1, 0)
				replacement := f.header(t, id)
				if replacement.Incarnation == h.Incarnation {
					t.Fatalf("UNMEASURED: the id was not recreated")
				}
				if keys, err := f.store.ListKeys(ctx, id); err != nil || len(keys) != 0 {
					t.Fatalf("the replacement's key list = %+v, %v; want it empty, the key went with I1's drop", keys, err)
				}
				if n := f.count(t, "admin.tenant_api_keys", "key_id", m.key.KeyID); n != 0 {
					t.Fatalf("the key minted for I1 still exists after its drop (%d rows)", n)
				}
			})
		})
	}
}
