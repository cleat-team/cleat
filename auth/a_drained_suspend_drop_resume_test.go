package auth_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
)

// cleat#3552 S5c-2b, with S5d's compares: suspend-drained, drop-drained and resume-drained as the store runs
// them, on each dialect, as the RUNTIME role (see a_drained_helpers_test.go). The cases are named by the
// design's letters in the subtest names.
//
// A refusal is only evidence if the state it protects is read back, so each case asserts the flag or the row
// BEFORE it reads the reply's detail, and every refused case has a control that the same call succeeds when
// the one thing wrong is put right.
func TestDrainedRoutesOnRealDatabases(t *testing.T) {
	for _, dialect := range drainedDialects {
		t.Run(string(dialect), func(t *testing.T) {
			f := newDrainedDB(t, dialect)
			ctx := t.Context()

			assertFlag := func(t *testing.T, id uuid.UUID, want bool) {
				t.Helper()
				if got, exists := f.suspended(t, id); !exists || got != want {
					t.Fatalf("tenant %s: exists=%v suspended=%v, want suspended=%v", id, exists, got, want)
				}
			}
			assertIntact := func(t *testing.T, id uuid.UUID) {
				t.Helper()
				f.assertTenant(t, id, 1, 0)
			}

			t.Run("g: suspend-drained", func(t *testing.T) {
				id := uuid.New()
				h := f.liveTenant(t, id)

				// One unsettled run: refused with the count, the flag unchanged.
				run := f.seedRun(t, id)
				_, err := f.suspendDrained(ctx, f.store, id, "", future(), i64(h.DrainFence), h.Incarnation)
				var refused *auth.DropRefusedError
				if !errors.As(err, &refused) || refused.Reason != auth.DropRefusedUnsettledRuns || refused.Unsettled != 1 {
					t.Fatalf("with one unsettled run = %v, want unsettled_runs with a count of 1", err)
				}
				assertFlag(t, id, false)
				_ = run

				// A past not_after on a settled tenant is refused as expired, flag unchanged.
				settled := uuid.New()
				hs := f.liveTenant(t, settled)
				if _, err := f.suspendDrained(ctx, f.store, settled, "", past(), i64(hs.DrainFence), hs.Incarnation); !errors.Is(err, auth.ErrRequestExpired) {
					t.Fatalf("past not_after = %v, want ErrRequestExpired", err)
				}
				assertFlag(t, settled, false)

				// A tenant another principal created is the /suspend miss, and nothing is written.
				if _, err := f.suspendDrained(ctx, f.store, settled, "another-principal", future(), i64(hs.DrainFence), hs.Incarnation); !errors.Is(err, auth.ErrTenantNotFound) {
					t.Fatalf("a tenant it did not create = %v, want ErrTenantNotFound", err)
				}
				assertFlag(t, settled, false)
				// A tenant that does not exist is the same miss.
				if _, err := f.suspendDrained(ctx, f.store, uuid.New(), "", future(), i64(1), 1); !errors.Is(err, auth.ErrTenantNotFound) {
					t.Fatalf("an unknown tenant = %v, want ErrTenantNotFound", err)
				}

				// CONTROL: zero unsettled runs, a future not_after, the current fence: the flag is set, and the
				// fence the reply carries is the row's.
				got, err := f.suspendDrained(ctx, f.store, settled, drainedCreator, future(), i64(hs.DrainFence), hs.Incarnation)
				if err != nil || got.DrainFence != hs.DrainFence || got.Incarnation != hs.Incarnation {
					t.Fatalf("CONTROL: suspend-drained = %+v, %v; want the row's fence %d and incarnation %d", got, err, hs.DrainFence, hs.Incarnation)
				}
				assertFlag(t, settled, true)
				// Repeating it on an already suspended tenant succeeds and moves nothing.
				if again, err := f.suspendDrained(ctx, f.store, settled, "", future(), i64(hs.DrainFence), hs.Incarnation); err != nil || again != got {
					t.Fatalf("a repeat = %+v, %v; want %+v", again, err, got)
				}

				// A dropped tenant is the same miss.
				dropped := uuid.New()
				hd := f.suspendedTenant(t, dropped)
				if _, err := f.store.DropTenant(ctx, auth.DropRequest{TenantID: dropped, Schema: "public", DroppedBy: "checked-fixture"}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.suspendDrained(ctx, f.store, dropped, "", future(), i64(hd.DrainFence), hd.Incarnation); !errors.Is(err, auth.ErrTenantNotFound) {
					t.Fatalf("a dropped tenant = %v, want ErrTenantNotFound", err)
				}
			})

			t.Run("S5d (b): suspend-drained compares the fence", func(t *testing.T) {
				id := uuid.New()
				f.suspendedTenant(t, id)
				// A resume moves the fence; the fence read before it is stale.
				before := f.header(t, id)
				if err := f.store.SetTenantSuspended(ctx, id, false); err != nil {
					t.Fatal(err)
				}
				current := f.header(t, id)
				if current.DrainFence == before.DrainFence {
					t.Fatalf("UNMEASURED: the resume did not move the fence from %d", before.DrainFence)
				}
				if _, err := f.suspendDrained(ctx, f.store, id, "", future(), i64(before.DrainFence), before.Incarnation); !errors.Is(err, auth.ErrFenceMoved) {
					t.Fatalf("a stale fence = %v, want ErrFenceMoved", err)
				}
				assertFlag(t, id, false)
				if _, err := f.suspendDrained(ctx, f.store, id, "", future(), i64(current.DrainFence), current.Incarnation); err != nil {
					t.Fatalf("CONTROL: the current fence = %v", err)
				}
				assertFlag(t, id, true)
			})

			t.Run("m: drop-drained", func(t *testing.T) {
				id := uuid.New()
				h := f.suspendedTenant(t, id)
				// A past not_after: refused, tenant and flag intact.
				if _, err := f.dropDrained(ctx, f.store, id, "", past(), i64(h.DrainFence), h.Incarnation); !errors.Is(err, auth.ErrRequestExpired) {
					t.Fatalf("past not_after = %v, want ErrRequestExpired", err)
				}
				assertIntact(t, id)
				assertFlag(t, id, true)
				// Not suspended and unsettled are refused after the guard checks pass.
				live := uuid.New()
				hl := f.liveTenant(t, live)
				var refused *auth.DropRefusedError
				if _, err := f.dropDrained(ctx, f.store, live, "", future(), i64(hl.DrainFence), hl.Incarnation); !errors.As(err, &refused) || refused.Reason != auth.DropRefusedNotSuspended {
					t.Fatalf("an unsuspended tenant = %v, want not_suspended", err)
				}
				assertIntact(t, live)
				busy := uuid.New()
				hb := f.suspendedTenant(t, busy)
				f.seedRun(t, busy)
				if _, err := f.dropDrained(ctx, f.store, busy, "", future(), i64(hb.DrainFence), hb.Incarnation); !errors.As(err, &refused) || refused.Reason != auth.DropRefusedUnsettledRuns || refused.Unsettled != 1 {
					t.Fatalf("an unsettled run = %v, want unsettled_runs with a count of 1", err)
				}
				assertIntact(t, busy)
				// CONTROL: a suspended, settled tenant with a future not_after is dropped, and the tombstone
				// carries the fence the request named.
				res, err := f.dropDrained(ctx, f.store, id, drainedCreator, future(), i64(h.DrainFence), h.Incarnation)
				if err != nil || res.AlreadyDropped {
					t.Fatalf("CONTROL: drop-drained = %+v, %v", res, err)
				}
				f.assertTenant(t, id, 0, 1)
				var fence int64
				if err := f.owner.QueryRowContext(ctx, "SELECT drain_fence FROM admin.tenant_tombstones WHERE dropped_tenant_id = "+f.placeholder(), id.String()).Scan(&fence); err != nil || fence != h.DrainFence {
					t.Fatalf("tombstone fence = %d, %v; want %d", fence, err, h.DrainFence)
				}
			})

			t.Run("S5d (f) and (g): drop-drained compares the fence", func(t *testing.T) {
				id := uuid.New()
				h := f.suspendedTenant(t, id)
				// (f) stale fence: tenant intact, no tombstone.
				if _, err := f.dropDrained(ctx, f.store, id, "", future(), i64(h.DrainFence-1), h.Incarnation); !errors.Is(err, auth.ErrFenceMoved) {
					t.Fatalf("a stale fence = %v, want ErrFenceMoved", err)
				}
				assertIntact(t, id)
				// (g) suspend, read the fence, resume, plain suspend again: the first fence is stale though the
				// tenant looks exactly as it did.
				first := f.header(t, id)
				if err := f.store.SetTenantSuspended(ctx, id, false); err != nil {
					t.Fatal(err)
				}
				if err := f.store.SetTenantSuspended(ctx, id, true); err != nil {
					t.Fatal(err)
				}
				if _, err := f.dropDrained(ctx, f.store, id, "", future(), i64(first.DrainFence), first.Incarnation); !errors.Is(err, auth.ErrFenceMoved) {
					t.Fatalf("a fence from before a resume = %v, want ErrFenceMoved", err)
				}
				assertIntact(t, id)
				assertFlag(t, id, true)
				now := f.header(t, id)
				if _, err := f.dropDrained(ctx, f.store, id, "", future(), i64(now.DrainFence), now.Incarnation); err != nil {
					t.Fatalf("CONTROL: the current fence = %v", err)
				}
			})

			t.Run("S5d (h): no fence is fence_required, after the deadline and before the compares", func(t *testing.T) {
				id := uuid.New()
				h := f.suspendedTenant(t, id)
				if _, err := f.dropDrained(ctx, f.store, id, "", future(), nil, h.Incarnation); !errors.Is(err, auth.ErrFenceRequired) {
					t.Fatalf("drop-drained without a fence = %v, want ErrFenceRequired", err)
				}
				assertIntact(t, id)
				if _, err := f.dropDrained(ctx, f.store, id, "", past(), nil, h.Incarnation); !errors.Is(err, auth.ErrRequestExpired) {
					t.Fatalf("no fence and a past not_after = %v, want ErrRequestExpired", err)
				}
				if _, err := f.dropDrained(ctx, f.store, id, "", past(), i64(h.DrainFence-1), h.Incarnation); !errors.Is(err, auth.ErrRequestExpired) {
					t.Fatalf("a stale fence and a past not_after = %v, want ErrRequestExpired", err)
				}
				assertIntact(t, id)

				live := uuid.New()
				hl := f.liveTenant(t, live)
				if _, err := f.suspendDrained(ctx, f.store, live, "", future(), nil, hl.Incarnation); !errors.Is(err, auth.ErrFenceRequired) {
					t.Fatalf("suspend-drained without a fence = %v, want ErrFenceRequired", err)
				}
				assertFlag(t, live, false)
				if _, err := f.suspendDrained(ctx, f.store, live, "", past(), nil, hl.Incarnation); !errors.Is(err, auth.ErrRequestExpired) {
					t.Fatalf("no fence and a past not_after = %v, want ErrRequestExpired", err)
				}
				if _, err := f.suspendDrained(ctx, f.store, live, "", past(), i64(hl.DrainFence-1), hl.Incarnation); !errors.Is(err, auth.ErrRequestExpired) {
					t.Fatalf("a stale fence and a past not_after = %v, want ErrRequestExpired", err)
				}
				assertFlag(t, live, false)
			})

			t.Run("o2: a reused id", func(t *testing.T) {
				// suspend-drained and drop-drained with the first incarnation's number against the second.
				for _, route := range []string{"suspend-drained", "drop-drained"} {
					t.Run(route, func(t *testing.T) {
						id := uuid.New()
						// suspend-drained is shown against an UNSUSPENDED replacement so the flag staying false is
						// the evidence; drop-drained needs the replacement suspended to reach its own step 6.
						first, second := f.recreated(t, id, route == "drop-drained")
						call := func(notAfter time.Time, fence *int64, inc int64) error {
							if route == "drop-drained" {
								_, err := f.dropDrained(ctx, f.store, id, "", notAfter, fence, inc)
								return err
							}
							_, err := f.suspendDrained(ctx, f.store, id, "", notAfter, fence, inc)
							return err
						}
						check := func(err error, what string) {
							t.Helper()
							// The new tenant and its flag are read BEFORE the reply is examined.
							f.assertTenant(t, id, 1, 0)
							assertFlag(t, id, route == "drop-drained")
							_ = err
							_ = what
						}
						err := call(future(), i64(second.DrainFence), first.Incarnation)
						check(err, "fenced with the second's fence")
						if !isIncarnationMoved(err, first.Incarnation) {
							t.Fatalf("fenced F2 with I1 = %v, want incarnation_moved", err)
						}
						err = call(future(), nil, first.Incarnation)
						check(err, "unfenced")
						if !errors.Is(err, auth.ErrFenceRequired) {
							t.Fatalf("unfenced with I1 = %v, want fence_required", err)
						}
						// The same request through checkDrained with requireFence false, against the REAL locked row.
						err = auth.CheckDrainedOnLockedRow(ctx, f.store, id, future(), nil, first.Incarnation, false)
						check(err, "requireFence=false")
						if !isIncarnationMoved(err, first.Incarnation) {
							t.Fatalf("unfenced through checkDrained(requireFence=false) = %v, want incarnation_moved", err)
						}
						for name, fence := range map[string]*int64{"no fence": nil, "the second's fence": i64(second.DrainFence), "the first's fence": i64(first.DrainFence)} {
							err = call(past(), fence, first.Incarnation)
							check(err, name)
							if !errors.Is(err, auth.ErrRequestExpired) {
								t.Fatalf("past not_after with %s = %v, want request_expired", name, err)
							}
						}
					})
				}
				t.Run("resume-drained", func(t *testing.T) {
					id := uuid.New()
					first, second := f.recreated(t, id, true)
					_, err := f.store.ResumeDrained(ctx, id, first.Incarnation)
					assertFlag(t, id, true)
					if !isIncarnationMoved(err, first.Incarnation) {
						t.Fatalf("ResumeDrained(I1) = %v, want incarnation_moved", err)
					}
					got, err := f.store.ResumeDrained(ctx, id, second.Incarnation)
					if err != nil || got.DrainFence <= second.DrainFence || got.Incarnation != second.Incarnation {
						t.Fatalf("ResumeDrained(I2) = %+v, %v; want a fence above %d", got, err, second.DrainFence)
					}
					assertFlag(t, id, false)
					if _, err := f.store.ResumeDrained(ctx, uuid.New(), 1); !errors.Is(err, auth.ErrTenantNotFound) {
						t.Fatalf("ResumeDrained of an unknown tenant = %v, want ErrTenantNotFound", err)
					}
				})
			})

			t.Run("S5d (i): a recreated id with fences", func(t *testing.T) {
				id := uuid.New()
				first, second := f.recreated(t, id, true)
				if second.DrainFence == first.DrainFence {
					t.Fatalf("UNMEASURED: the fences are equal, so a per-row counter would pass")
				}
				for _, route := range []string{"suspend-drained", "drop-drained"} {
					call := func(notAfter time.Time, fence *int64, inc int64) error {
						if route == "drop-drained" {
							_, err := f.dropDrained(ctx, f.store, id, "", notAfter, fence, inc)
							return err
						}
						_, err := f.suspendDrained(ctx, f.store, id, "", notAfter, fence, inc)
						return err
					}
					// held (F1, I1): the fence is checked first.
					err := call(future(), i64(first.DrainFence), first.Incarnation)
					f.assertTenant(t, id, 1, 0)
					if !errors.Is(err, auth.ErrFenceMoved) {
						t.Fatalf("%s: held (F1, I1) = %v, want fence_moved (step 5)", route, err)
					}
					// restart (the new tenant's current F2, I1): the incarnation is checked.
					err = call(future(), i64(second.DrainFence), first.Incarnation)
					f.assertTenant(t, id, 1, 0)
					if !isIncarnationMoved(err, first.Incarnation) {
						t.Fatalf("%s: restart (F2, I1) = %v, want incarnation_moved (step 6)", route, err)
					}
					// both past not_after: expired.
					for _, fence := range []*int64{i64(first.DrainFence), i64(second.DrainFence)} {
						err = call(past(), fence, first.Incarnation)
						f.assertTenant(t, id, 1, 0)
						if !errors.Is(err, auth.ErrRequestExpired) {
							t.Fatalf("%s: past not_after = %v, want request_expired", route, err)
						}
					}
					assertFlag(t, id, true)
				}
			})

			t.Run("o3: the no-row arm", func(t *testing.T) {
				id := uuid.New()
				first, second := f.recreated(t, id, true)
				// The replacement is dropped too, by a request that names ITS fence and incarnation.
				if _, err := f.dropDrained(ctx, f.store, id, "", future(), i64(second.DrainFence), second.Incarnation); err != nil {
					t.Fatal(err)
				}
				f.assertTenant(t, id, 0, 1)
				// The first drop-drained, resent: not already_dropped, though the id has a tombstone.
				res, err := f.dropDrained(ctx, f.store, id, "", future(), i64(first.DrainFence), first.Incarnation)
				if !isIncarnationMoved(err, first.Incarnation) || res.AlreadyDropped {
					t.Fatalf("a first-incarnation drop resent after the replacement was dropped = %+v, %v; want incarnation_moved", res, err)
				}
			})

			t.Run("S5d (j): a lost drop reply", func(t *testing.T) {
				id := uuid.New()
				h := f.suspendedTenant(t, id)
				first, err := f.dropDrained(ctx, f.store, id, drainedCreator, future(), i64(h.DrainFence), h.Incarnation)
				if err != nil || first.AlreadyDropped {
					t.Fatalf("the first drop = %+v, %v", first, err)
				}
				var tombstones int64
				countTombstones := func() int64 {
					if err := f.owner.QueryRowContext(ctx, "SELECT COUNT(*) FROM admin.tenant_tombstones WHERE dropped_tenant_id = "+f.placeholder(), id.String()).Scan(&tombstones); err != nil {
						t.Fatal(err)
					}
					return tombstones
				}
				if countTombstones() != 1 {
					t.Fatalf("UNMEASURED: %d tombstones after the first drop", tombstones)
				}
				// The identical request again, even past its not_after: 200 already_dropped with the first reply's tombstone.
				for _, notAfter := range []time.Time{future(), past()} {
					again, err := f.dropDrained(ctx, f.store, id, drainedCreator, notAfter, i64(h.DrainFence), h.Incarnation)
					if err != nil || !again.AlreadyDropped {
						t.Fatalf("the identical request (not_after %s) = %+v, %v; want already_dropped", notAfter.Format(time.RFC3339), again, err)
					}
					if again.Tombstone.DroppedBy != first.Tombstone.DroppedBy || !again.Tombstone.DroppedAt.Equal(first.Tombstone.DroppedAt) ||
						again.Tombstone.Incarnation == nil || *again.Tombstone.Incarnation != h.Incarnation {
						t.Fatalf("the repeat's tombstone = %+v, the first's = %+v", again.Tombstone, first.Tombstone)
					}
					if countTombstones() != 1 {
						t.Fatalf("a repeat wrote: %d tombstones", tombstones)
					}
				}
				// Another fence: fence_moved. No fence: fence_required. Another principal's key: the miss.
				if _, err := f.dropDrained(ctx, f.store, id, drainedCreator, future(), i64(h.DrainFence+1), h.Incarnation); !errors.Is(err, auth.ErrFenceMoved) {
					t.Fatalf("another fence = %v, want fence_moved", err)
				}
				if _, err := f.dropDrained(ctx, f.store, id, drainedCreator, future(), nil, h.Incarnation); !errors.Is(err, auth.ErrFenceRequired) {
					t.Fatalf("no fence = %v, want fence_required", err)
				}
				if _, err := f.dropDrained(ctx, f.store, id, "another-principal", future(), i64(h.DrainFence), h.Incarnation); !errors.Is(err, auth.ErrTenantNotFound) {
					t.Fatalf("another principal = %v, want ErrTenantNotFound", err)
				}
				// A tombstone written by a plain drop has the fence too (S5c-2a), so it is answerable; one with a
				// NULL fence is not: NULL cannot be the fence of this request.
				if _, err := f.owner.ExecContext(ctx, "UPDATE admin.tenant_tombstones SET drain_fence = NULL WHERE dropped_tenant_id = "+f.placeholder(), id.String()); err != nil {
					t.Fatalf("UNMEASURED: null the tombstone's fence: %v", err)
				}
				if _, err := f.dropDrained(ctx, f.store, id, drainedCreator, future(), i64(h.DrainFence), h.Incarnation); !errors.Is(err, auth.ErrFenceMoved) {
					t.Fatalf("a tombstone with no fence = %v, want fence_moved", err)
				}
			})

			t.Run("a drained drop needs a positive incarnation and a not_after for a fence", func(t *testing.T) {
				id := uuid.New()
				f.suspendedTenant(t, id)
				na := future()
				if _, err := f.store.DropTenant(ctx, auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "x", NotAfter: &na}); err == nil {
					t.Fatal("a drained drop with no incarnation was accepted")
				}
				if _, err := f.store.DropTenant(ctx, auth.DropRequest{TenantID: id, Schema: "public", DroppedBy: "x", Fence: i64(1)}); err == nil {
					t.Fatal("a fence without a not_after was accepted")
				}
				assertIntact(t, id)
			})
		})
	}
}
