package auth_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/internal/tenantdrop"
	droptest "github.com/cleat-team/cleat/internal/tenantdrop/testutil"
	"github.com/google/uuid"
)

type disposalReservation struct {
	id          uuid.UUID
	droppedAt   time.Time
	incarnation sql.NullInt64
}

type disposalPair struct {
	events, heads tenantdrop.AuditRelation
}

type disposalCheckpoint struct {
	Type      string
	Stream    string
	HeadSeq   int64  `json:"head_seq"`
	HeadHash  string `json:"head_hash"`
	FloorSeq  int64  `json:"floor_seq"`
	FloorHash string `json:"floor_hash"`
	Events    int64
}

type errDisposalReservation struct{ Arm string }

func (e *errDisposalReservation) Error() string { return "disposal_reservation: " + e.Arm }

type errDisposalContent struct{ Phase, Detail string }

func (e *errDisposalContent) Error() string { return "disposal_content: " + e.Phase + ": " + e.Detail }

type errDisposalIdentity struct {
	relation tenantdrop.AuditRelation
	reached  sql.NullInt64
	binding  *tenantdrop.ErrAuditMoved
}

func (e *errDisposalIdentity) Error() string {
	return fmt.Sprintf("disposal_identity: %s.%s expected %d, reached %v, binding %v",
		e.relation.Schema, e.relation.Table, e.relation.ID, e.reached, e.binding)
}

const disposalReference = "../plugins/auditlog/testdata/audit_chain_reference.py"

func disposalCommand(t *testing.T, py, phase string, stdin []byte, args ...string) error {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), py, append([]string{"-I", disposalReference}, args...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == 1 || exit.ExitCode() == 2) {
		return &errDisposalContent{Phase: phase, Detail: strings.TrimSpace(string(out))}
	}
	return err
}

type disposalFile struct {
	path       string
	checkpoint disposalCheckpoint
}

func verifyDisposalFiles(t *testing.T, py, dir string, data []byte) (map[string]disposalFile, error) {
	t.Helper()
	files := make(map[string]disposalFile)
	var chain []byte
	for line := range bytes.Lines(data) {
		chain = append(chain, line...)
		if !bytes.HasSuffix(line, []byte("\n")) {
			chain = append(chain, '\n')
		}
		var checkpoint disposalCheckpoint
		if err := json.Unmarshal(line, &checkpoint); err != nil {
			return nil, &errDisposalContent{Phase: "verify", Detail: err.Error()}
		}
		if checkpoint.Type != "checkpoint" {
			continue
		}
		if err := disposalCommand(t, py, "verify", chain, "verify-export", "--require-full", "--expect-unchained", "0"); err != nil {
			return nil, err
		}
		if _, exists := files[checkpoint.Stream]; exists || (checkpoint.Stream != "access" && checkpoint.Stream != "domain") {
			return nil, &errDisposalContent{Phase: "verify", Detail: "unexpected checkpoint stream " + checkpoint.Stream}
		}
		path := filepath.Join(dir, checkpoint.Stream+".jsonl")
		if err := os.WriteFile(path, chain, 0600); err != nil {
			return nil, err
		}
		files[checkpoint.Stream] = disposalFile{path: path, checkpoint: checkpoint}
		chain = nil
	}
	if len(chain) != 0 || len(files) != 2 {
		return nil, &errDisposalContent{Phase: "verify", Detail: "expected complete access and domain exports"}
	}
	return files, nil
}

func lockDisposalReservation(t *testing.T, tx *sql.Tx, db *checkedDropDB, res disposalReservation) error {
	ctx := t.Context()
	where := " WHERE dropped_tenant_id = " + db.placeholder()
	lock := "SELECT dropped_at FROM admin.tenant_tombstones" + where + " FOR UPDATE"
	column := `SELECT count(*) FROM information_schema.columns
 WHERE table_schema = 'admin' AND table_name = 'tenant_tombstones' AND column_name = 'incarnation'`
	if db.dialect == "mssql" {
		lock = "SELECT dropped_at FROM admin.tenant_tombstones WITH (UPDLOCK, HOLDLOCK)" + where
		column = "SELECT CASE WHEN COL_LENGTH(N'admin.tenant_tombstones', N'incarnation') IS NULL THEN 0 ELSE 1 END"
	}
	reservation := tenantdrop.AuditRelation{Schema: "admin", Table: "tenant_tombstones"}
	if db.dialect == "postgres" {
		const oid = `SELECT 'admin.tenant_tombstones'::regclass::oid::bigint`
		if err := tx.QueryRowContext(ctx, oid).Scan(&reservation.ID); err != nil {
			return err
		}
	}
	var droppedAt time.Time
	err := tenantdrop.RunBound(ctx, tx, string(db.dialect), reservation, "RowShareLock", lock, func(rows *sql.Rows) error {
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return sql.ErrNoRows
		}
		return rows.Scan(&droppedAt)
	}, res.id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return &errDisposalReservation{Arm: "dropped_at"}
	}
	if err != nil {
		return disposalIdentity(err)
	}
	if db.dialect == "mssql" {
		droppedAt = droppedAt.Truncate(time.Microsecond)
	}
	if !droppedAt.Equal(res.droppedAt) {
		return &errDisposalReservation{Arm: "dropped_at"}
	}

	var present int
	if err := tx.QueryRowContext(ctx, column).Scan(&present); err != nil {
		return err
	}
	if present == 0 {
		if res.incarnation.Valid {
			return &errDisposalReservation{Arm: "no_column"}
		}
		return nil
	}
	var incarnation sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT incarnation FROM admin.tenant_tombstones"+where, res.id.String()).Scan(&incarnation); err != nil {
		return err
	}
	if incarnation != res.incarnation {
		return &errDisposalReservation{Arm: "incarnation"}
	}
	return nil
}

func disposalIdentity(err error) error {
	var moved *tenantdrop.ErrAuditMoved
	if errors.As(err, &moved) {
		return &errDisposalIdentity{relation: moved.Expected, binding: moved}
	}
	return err
}

func checkDisposalObjects(t *testing.T, tx *sql.Tx, pair disposalPair) error {
	for _, rel := range []tenantdrop.AuditRelation{pair.events, pair.heads} {
		name := tenantdrop.BracketQuote(rel.Schema) + "." + tenantdrop.BracketQuote(rel.Table)
		var id sql.NullInt64
		if err := tx.QueryRowContext(t.Context(), "SELECT OBJECT_ID(@p1, N'U')", name).Scan(&id); err != nil {
			return err
		}
		if !id.Valid || id.Int64 != rel.ID {
			return &errDisposalIdentity{relation: rel, reached: id}
		}
	}
	return nil
}

func disposalQualified(dialect string, rel tenantdrop.AuditRelation) string {
	if dialect == "mssql" {
		return tenantdrop.BracketQuote(rel.Schema) + "." + tenantdrop.BracketQuote(rel.Table)
	}
	quote := func(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
	return quote(rel.Schema) + "." + quote(rel.Table)
}

func disposeSchema(t *testing.T, tx *sql.Tx, db *checkedDropDB, tenant string, pair disposalPair, files map[string]disposalFile, py string) error {
	ctx, dialect := t.Context(), string(db.dialect)
	where := " WHERE tenant_id = " + db.placeholder()
	headsTable := disposalQualified(dialect, pair.heads)
	lock := "SELECT stream, seq, hash, floor_seq, floor_hash FROM " + headsTable + where + " FOR UPDATE"
	if dialect == "mssql" {
		lock = "SELECT stream, seq, hash, floor_seq, floor_hash FROM " + headsTable + " WITH (UPDLOCK, HOLDLOCK)" + where
	}
	var heads []disposalCheckpoint
	err := tenantdrop.RunBound(ctx, tx, dialect, pair.heads, "RowShareLock", lock, func(rows *sql.Rows) error {
		for rows.Next() {
			var head disposalCheckpoint
			if err := rows.Scan(&head.Stream, &head.HeadSeq, &head.HeadHash, &head.FloorSeq, &head.FloorHash); err != nil {
				return err
			}
			heads = append(heads, head)
		}
		return rows.Err()
	}, tenant)
	if err != nil {
		return disposalIdentity(err)
	}
	if dialect == "mssql" {
		pin := tenantdrop.AuditEventsPinSQL(pair.events.Schema, pair.events.Table)
		err := tenantdrop.RunBound(ctx, tx, dialect, pair.events, "", pin, func(rows *sql.Rows) error {
			for rows.Next() {
			}
			return rows.Err()
		}, tenant)
		if err != nil {
			return err
		}
		if err := checkDisposalObjects(t, tx, pair); err != nil {
			return err
		}
	}

	seen := make(map[string]bool)
	for _, head := range heads {
		file, ok := files[head.Stream]
		cp := file.checkpoint
		if !ok || seen[head.Stream] || head.HeadSeq != cp.HeadSeq || head.FloorSeq != cp.FloorSeq ||
			strings.TrimSpace(head.HeadHash) != cp.HeadHash || strings.TrimSpace(head.FloorHash) != cp.FloorHash {
			return &errDisposalContent{Phase: "heads", Detail: "checkpoint differs for " + head.Stream}
		}
		seen[head.Stream] = true
	}
	for _, stream := range []string{"access", "domain"} {
		cp := files[stream].checkpoint
		if !seen[stream] && (cp.HeadSeq != 0 || cp.Events != 0) {
			return &errDisposalContent{Phase: "heads", Detail: "missing head for " + stream}
		}
	}
	deleted, err := os.CreateTemp(t.TempDir(), "deleted-*.jsonl")
	if err != nil {
		return err
	}
	err = droptest.DeleteAuditRows(ctx, tx, dialect, pair.events, tenant, deleted)
	if err := errors.Join(disposalIdentity(err), deleted.Close()); err != nil {
		return err
	}
	if err := disposalCommand(t, py, "rows", nil, "compare-deleted", "--tenant", tenant, "--deleted", deleted.Name(),
		"--kept", "access="+files["access"].path, "--kept", "domain="+files["domain"].path); err != nil {
		return err
	}
	if err := tenantdrop.RunBound(ctx, tx, dialect, pair.heads, "RowExclusiveLock", "DELETE FROM "+headsTable+where, nil, tenant); err != nil {
		return disposalIdentity(err)
	}
	if dialect == "mssql" {
		return checkDisposalObjects(t, tx, pair)
	}
	return nil
}

func runDisposal(t *testing.T, db *checkedDropDB, res disposalReservation, rec []disposalPair, exports map[string][]byte, afterReservation ...func()) error {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		return fmt.Errorf("find python3 for the disposal's reference verifier: %w", err)
	}
	rec = slices.Clone(rec)
	slices.SortFunc(rec, func(a, b disposalPair) int { return strings.Compare(a.events.Schema, b.events.Schema) })
	files := make(map[string]map[string]disposalFile)
	for _, pair := range rec {
		schema := pair.events.Schema
		files[schema], err = verifyDisposalFiles(t, py, t.TempDir(), exports[schema])
		if err != nil {
			return err
		}
	}

	// Use an owner connection scoped to the dropped id on both dialects.
	conn, err := db.owner.Conn(t.Context())
	if err != nil {
		return err
	}
	defer conn.Close()
	if db.dialect == "mssql" {
		if _, err := conn.ExecContext(t.Context(), "EXEC sp_set_session_context @key=N'tenant_id', @value=@p1", res.id.String()); err != nil {
			return err
		}
		defer conn.ExecContext(t.Context(), "EXEC sp_set_session_context @key=N'tenant_id', @value=NULL")
	}
	tx, err := conn.BeginTx(t.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if db.dialect == "postgres" {
		if _, err := tx.ExecContext(t.Context(), "SELECT set_config('cleat.tenant_id', $1, true)", res.id.String()); err != nil {
			return err
		}
	}
	if err := lockDisposalReservation(t, tx, db, res); err != nil {
		return err
	}
	for _, hook := range afterReservation {
		hook()
	}
	for _, pair := range rec {
		if err := disposeSchema(t, tx, db, res.id.String(), pair, files[pair.events.Schema], py); err != nil {
			return err
		}
	}
	return tx.Commit()
}
