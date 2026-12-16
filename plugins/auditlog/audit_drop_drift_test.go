package auditlog

import (
	"strings"
	"testing"

	"github.com/cleat-team/cleat/internal/tenantdrop"
	"github.com/cleat-team/cleat/plugin"
)

func TestTheDropLocksTheHeadTheWriterLocks(t *testing.T) {
	for _, dialect := range []plugin.Dialect{plugin.DialectPostgres, plugin.DialectMSSQL} {
		t.Run(string(dialect), func(t *testing.T) {
			ensure, lock := tenantdrop.AuditHeadStatements(string(dialect), "drift_fixture")
			normalize := func(s string) string {
				s = strings.NewReplacer(`"drift_fixture"."audit_chain_heads"`, "audit_chain_heads",
					"[drift_fixture].[audit_chain_heads]", "audit_chain_heads",
					"@p1", "$1", "@p2", "$2", "@p3", "$3").Replace(s)
				return strings.Join(strings.Fields(s), " ")
			}
			wantEnsure, wantLock := normalize(ensureHeadSQL(dialect)), normalize(lockHeadSQL(dialect))
			if dialect == plugin.DialectPostgres {
				wantEnsure = replaceWriterAnchor(t, wantEnsure, "VALUES ($1, 0, $2, $3)", "VALUES ($1, 0, $2, $3), ($1, 0, $2, $4)")
				wantLock = replaceWriterAnchor(t, wantLock, "SELECT seq, hash", "SELECT stream, seq, hash")
				wantLock = replaceWriterAnchor(t, wantLock, "stream = $2", "stream IN ($2, $3)")
			}
			if got := normalize(ensure); got != wantEnsure {
				t.Errorf("%s ensure drift:\n drop: %s\n writer: %s", dialect, got, wantEnsure)
			}
			if got := normalize(lock); got != wantLock {
				t.Errorf("%s lock drift:\n drop: %s\n writer: %s", dialect, got, wantLock)
			}
		})
	}
}

func replaceWriterAnchor(t *testing.T, statement, old, new string) string {
	t.Helper()
	if strings.Count(statement, old) != 1 {
		t.Fatalf("expected one writer anchor %q in %q", old, statement)
	}
	return strings.Replace(statement, old, new, 1)
}
