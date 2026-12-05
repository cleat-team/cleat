package kvstore

// The retention statement on every dialect (task item 7, design row 8a).
//
// The PostgreSQL-only tests in the_dedup_sweep_deletes_only_expired_tokens_test.go
// prove the CROSS-TENANT MARKING, and they have to run on the non-superuser RLS
// connection to do it. They do not, however, execute the sweep's SQL on MySQL
// or SQL Server, so the per-dialect cutoffs in queries.go and the column types
// in migrations.go would be covered by no test at all -- a green PostgreSQL run
// would say nothing about the other two arms.
//
// This test runs the real sweep on each backend in turn, so the interval
// expression, the created_at comparison and the seeded column types are all
// exercised. It makes no claim about row-level policy -- that is what the RLS
// tests above prove -- and it uses the same testutil.TestDB connection the
// dialect-gated write tests use. testutil.TestDB skips a dialect whose DSN is unset (and
// fatals one that is set and unreachable), which is what the skip-ledger
// fragment declares.

import (
	"context"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

func TestTheSweepKeepsTokensByAgeOnEveryDialect(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			p := newDialectTestPlugin(t, d)

			// A day either side of the retention. The margin absorbs any
			// session-zone reinterpretation of the seeded timestamp: the
			// production path uses the column DEFAULT, whose zone cancels
			// against the sweep's NOW(), but a seeded explicit value is
			// formatted by the driver and reread in the session zone.
			tidOld, tidYoung := uuid.New(), uuid.New()
			oldToken := "dialect-sweep-old-" + uuid.NewString()
			youngToken := "dialect-sweep-young-" + uuid.NewString()
			t.Cleanup(func() {
				cleanupDedupTenant(t, p, tidOld)
				cleanupDedupTenant(t, p, tidYoung)
			})
			seedDedupRow(t, p, tidOld, oldToken, time.Now().UTC().Add(-(dedupRetention + 24*time.Hour)))
			seedDedupRow(t, p, tidYoung, youngToken, time.Now().UTC().Add(-(dedupRetention - 24*time.Hour)))

			if _, err := p.sweep(context.Background()); err != nil {
				t.Fatalf("sweep on %s: %v", d, err)
			}

			if n := countDedupTokenRows(t, p, tidOld, oldToken); n != 0 {
				t.Fatalf("on %s a token one day past the %v retention survived the sweep (%d row(s)); "+
					"the sweep's %s arm is not deleting by age", d, dedupRetention, n, d)
			}
			if n := countDedupTokenRows(t, p, tidYoung, youngToken); n != 1 {
				t.Fatalf("on %s a token one day inside the %v retention was swept (%d row(s)); "+
					"the sweep's %s cutoff is too aggressive", d, dedupRetention, n, d)
			}
		})
	}
}
