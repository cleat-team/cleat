package kvstore

// A workflow's list prefix is a PREFIX on every dialect: the LIKE pattern's
// wildcards are escaped, the T-SQL bracket class is handled, and the non-empty
// keyset predicate (`key > after`) plus the cursor round-trip work on real SQL.
//
// The unit table test (TestKvstoreLikePrefixPattern) is the only local red for
// the MSSQL `[` rule -- PostgreSQL and MySQL treat `[` literally, so their arms
// here cannot detect it. Whether `[[]` matches a literal `[` under
// ESCAPE '!' on a real SQL Server is UNMEASURED until this test's mssql arm
// runs in CI.

import (
	"fmt"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

func TestAListPrefixIsAPrefixOnEveryDialect(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			p := newDialectTestPlugin(t, d)
			tid := uuid.New()

			// Every seeded key differs from every other beyond letter CASE: the
			// primary key is (tenant_id, key) and no migration declares a
			// collation, so a case-insensitive database default (very likely on
			// MySQL and SQL Server) would make two keys differing only in case a
			// duplicate-key error at seed time -- a fixture failing on exactly
			// the dialects the local run cannot see.
			P := "px-" + uuid.NewString() + "-"
			seeds := []string{
				P + "%z",  // would match any key under P if % were unescaped
				P + "_z",  // likewise for _
				P + "!z",  // the escape character itself
				P + "[A]", // a T-SQL character class if [ were unescaped
				P + "Q",   // decoy for the % rule
				P + "bY",  // decoy for the _ rule (`_` takes b, `%` takes Y)
				P + "AY",  // decoy for the [ rule (PA, then Y)
			}
			// The continuation arm's keys, under their own prefix.
			Q := "pxc-" + uuid.NewString() + "-"
			for i := 0; i < 5; i++ {
				seeds = append(seeds, fmt.Sprintf("%s%02d", Q, i))
			}
			t.Cleanup(func() { cleanupDialectKV(p, tid, seeds) })
			for _, k := range seeds {
				seedDialectKV(t, p, tid, k, "0")
			}

			// Each list uses the wildcard CHARACTER as its prefix, so an
			// unescaped wildcard matches a decoy and the arm reds. (With the full
			// seed key as the prefix the mutant would red through seed
			// cross-matching instead; this shape is the one the decoys describe.)
			cases := []struct {
				prefix string
				want   []string
			}{
				{P + "%", []string{P + "%z"}},
				{P + "_", []string{P + "_z"}},
				{P + "!", []string{P + "!z"}},
				{P + "[A]", []string{P + "[A]"}}, // never P+"AY"
			}
			for _, tc := range cases {
				t.Run("prefix="+tc.prefix, func(t *testing.T) {
					out, err := p.list(callCtx(tid), ListInput{Prefix: tc.prefix})
					if err != nil {
						t.Fatalf("list(prefix %q): %v", tc.prefix, err)
					}
					var got []string
					for _, e := range out.Entries {
						got = append(got, e.Key)
					}
					if len(got) != len(tc.want) {
						t.Fatalf("list(prefix %q) = %v, want %v", tc.prefix, got, tc.want)
					}
					for i := range got {
						if got[i] != tc.want[i] {
							t.Fatalf("list(prefix %q) = %v, want %v", tc.prefix, got, tc.want)
						}
					}
				})
			}

			// The keyset predicate and the cursor on real SQL: a non-empty
			// `after` is only ever exercised by following a page's cursor.
			seen := map[string]int{}
			after := ""
			pages := 0
			for {
				out, err := p.list(callCtx(tid), ListInput{Prefix: Q, Limit: 2, After: after})
				if err != nil {
					t.Fatalf("list page %d: %v", pages+1, err)
				}
				pages++
				if pages == 1 && (len(out.Entries) != 2 || out.Next == "") {
					t.Fatalf("page 1 = %d entries, next=%q; want 2 and a cursor", len(out.Entries), out.Next)
				}
				for _, e := range out.Entries {
					seen[e.Key]++
				}
				if out.Next == "" {
					break
				}
				after = out.Next
				if pages > 10 {
					t.Fatal("the listing did not end after 10 pages")
				}
			}
			if len(seen) != 5 {
				t.Fatalf("the continuation saw %d distinct keys, want 5", len(seen))
			}
			for k, n := range seen {
				if n != 1 {
					t.Fatalf("key %q appeared %d times across pages", k, n)
				}
			}
		})
	}
}
