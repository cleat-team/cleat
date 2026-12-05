package kvstore

// Task item 9: the cross-tenant known-positive FOR A WRITE (design row 10).
// Tenant B's put and delete neither change nor delete tenant A's row, and B's
// token is neither written over nor read as A's.
//
// On MySQL the `WHERE tenant_id` predicate is the only scoping layer; on
// PostgreSQL and SQL Server the ordinary test role is a superuser (or the table
// owner, which FORCE binds only for policy, not for the WHERE-less statement),
// so these assertions are about the STATEMENT's predicate. The rows are real
// and the assertion is on what the function returns and what the other tenant's
// row still holds.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

func TestAWriteDoesNotCrossTenants(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			p := newDialectTestPlugin(t, d)
			tidA, tidB := uuid.New(), uuid.New()
			wf := "wf-" + uuid.NewString()
			run := "run-" + uuid.NewString()
			suffix := uuid.NewString()
			keyShared := "x-shared-" + suffix
			keyAOnly := "x-aonly-" + suffix
			keyBOnly := "x-bonly-" + suffix
			t.Cleanup(func() {
				cleanupDialectKV(p, tidA, []string{keyShared, keyAOnly})
				cleanupDialectKV(p, tidB, []string{keyShared, keyBOnly})
				cleanupDedupTenant(t, p, tidA)
				cleanupDedupTenant(t, p, tidB)
			})

			seedDialectKV(t, p, tidA, keyShared, `{"who":"A"}`)
			seedDialectKV(t, p, tidA, keyAOnly, `{"who":"A-only"}`)

			t.Run("B's put does not change A's row", func(t *testing.T) {
				out, err := p.put(dedupCtx(tidB, wf, run, 1),
					PutInput{Key: keyShared, Value: json.RawMessage(`{"who":"B"}`)})
				if err != nil {
					t.Fatalf("put as B: %v", err)
				}
				if !out.Written || !out.Created || out.Version != 1 {
					t.Fatalf("put as B = %+v, want B's own created v1", out)
				}
				gotA, err := p.get(callCtx(tidA), GetInput{Key: keyShared})
				if err != nil {
					t.Fatalf("get as A: %v", err)
				}
				if !gotA.Found || gotA.Version != 1 || !strings.Contains(string(gotA.Value), `"A"`) {
					t.Fatalf("A's row = version %d value %s; B's put reached it", gotA.Version, gotA.Value)
				}
				gotB, err := p.get(callCtx(tidB), GetInput{Key: keyShared})
				if err != nil {
					t.Fatalf("get as B: %v", err)
				}
				if !gotB.Found || !strings.Contains(string(gotB.Value), `"B"`) {
					t.Fatalf("B's own row = %+v, want it written", gotB)
				}
			})

			t.Run("B's delete of a key only A has answers deleted:false", func(t *testing.T) {
				out, err := p.delete(dedupCtx(tidB, wf, run, 2), DeleteInput{Key: keyAOnly})
				if err != nil {
					t.Fatalf("delete as B: %v", err)
				}
				if out.Deleted {
					t.Fatalf("B's delete of A's key answered deleted:true")
				}
				gotA, err := p.get(callCtx(tidA), GetInput{Key: keyAOnly})
				if err != nil {
					t.Fatalf("get as A: %v", err)
				}
				if !gotA.Found {
					t.Fatalf("A's row was deleted by tenant B")
				}
			})

			t.Run("B's token update leaves A's row byte-for-byte unchanged", func(t *testing.T) {
				// The SAME token for two tenants: valid, because (tenant_id,
				// token) is the primary key. B's put inserts (B, tokenB) and
				// then runs the token UPDATE; if that UPDATE loses its
				// tenant_id predicate it rewrites A's row too, because the
				// token matches there.
				tokenB := writeToken(tidB, "put", wf, run, 3)
				const sentinelA = `{"sentinel":"A"}`
				if _, err := p.db.Exec(plugin.ForTenant(context.Background(), tidA),
					`INSERT INTO kv_dedup (tenant_id, token, result) VALUES ($1, $2, $3)`,
					tidA, tokenB, plugin.JSONColumn{Raw: []byte(sentinelA)}); err != nil {
					t.Fatalf("seeding A's token row: %v", err)
				}
				beforeResult, beforeCreated := readTokenRow(t, p, tidA, tokenB)
				// The BEFORE read is the comparison basis: PostgreSQL's JSONB
				// reformats ({ "sentinel": "A" } gets a space), so comparing the
				// read value against the Go literal would fail on formatting
				// rather than on a cross-tenant write.
				var seeded map[string]string
				if err := json.Unmarshal(beforeResult, &seeded); err != nil || seeded["sentinel"] != "A" {
					t.Fatalf("A's seeded token result is %s, want a sentinel-A object: %v", beforeResult, err)
				}

				out, err := p.put(dedupCtx(tidB, wf, run, 3),
					PutInput{Key: keyBOnly, Value: json.RawMessage(`{"who":"B"}`)})
				if err != nil {
					t.Fatalf("put as B: %v", err)
				}
				// B's put must SUCCEED, or the arm below passes because B failed
				// early rather than because A was protected.
				if !out.Written || out.Version != 1 {
					t.Fatalf("put as B = %+v, want a written v1", out)
				}
				if got, err := p.get(callCtx(tidB), GetInput{Key: keyBOnly}); err != nil {
					t.Fatalf("get B's key: %v", err)
				} else if !got.Found {
					t.Fatalf("B's own key was not written, so this arm proves nothing")
				}

				afterResult, afterCreated := readTokenRow(t, p, tidA, tokenB)
				if string(afterResult) != string(beforeResult) {
					t.Fatalf("A's token result changed from %s to %s; B's UPDATE reached A's row",
						beforeResult, afterResult)
				}
				if !afterCreated.Equal(beforeCreated) {
					t.Fatalf("A's token created_at moved from %s to %s; B's UPDATE reached A's row",
						beforeCreated, afterCreated)
				}

				// And B's own row exists with the result B's put returned. If
				// the two sides computed different tokens, this reds instead of
				// letting the arm above pass on a token that never matched.
				bRaw, _ := readTokenRow(t, p, tidB, tokenB)
				var gotB PutOutput
				if err := json.Unmarshal(bRaw, &gotB); err != nil {
					t.Fatalf("B's stored token result %s is not a PutOutput: %v", bRaw, err)
				}
				if gotB != out {
					t.Fatalf("B's stored result = %+v, the answer was %+v", gotB, out)
				}
			})

			t.Run("B's replay read cannot see A's token", func(t *testing.T) {
				// ONE seeded row, so a tenant-less SELECT is deterministic: it
				// would return exactly this row. With two rows the same mutant
				// would return QueryRow's arbitrary first row.
				tokenB := writeToken(tidB, "put", wf, run, 4)
				if _, err := p.db.Exec(plugin.ForTenant(context.Background(), tidA),
					`INSERT INTO kv_dedup (tenant_id, token, result) VALUES ($1, $2, $3)`,
					tidA, tokenB, plugin.JSONColumn{Raw: []byte(`{"sentinel":"A2"}`)}); err != nil {
					t.Fatalf("seeding A's token row: %v", err)
				}
				var out PutOutput
				err := p.replayStoredResult(plugin.ForTenant(context.Background(), tidB), tidB, tokenB, &out)
				if err == nil {
					t.Fatalf("B replayed A's token as %+v; want ErrNoRows", out)
				}
				// A bare err != nil would be satisfied by a closed pool or a bad
				// connection. Name the case.
				if !strings.Contains(err.Error(), "vanished") {
					t.Fatalf("error = %v, want the swept-token case naming the vanished row", err)
				}
			})
		})
	}
}

// readTokenRow reads one tenant's token result and its created_at.
func readTokenRow(t *testing.T, p *Plugin, tid uuid.UUID, token string) (json.RawMessage, time.Time) {
	t.Helper()
	var (
		res     plugin.JSONColumn
		created time.Time
	)
	err := p.db.QueryRow(plugin.ForTenant(context.Background(), tid),
		`SELECT result, created_at FROM kv_dedup WHERE tenant_id = $1 AND token = $2`,
		tid, token).Scan(&res, &created)
	if err != nil {
		t.Fatalf("reading token %s for %s: %v", token, tid, err)
	}
	return res.Raw, created
}
