package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/cleat-team/cleat/engine"
)

// ---------------------------------------------------------------------------
// reseal-payloads: the tables cleat#2312 added, cleat#3241
// ---------------------------------------------------------------------------
//
// cleat#2312 extended --encrypt-sensitive-payloads past event_history to
// workflow_instances, workflow_signals, workflow_promises,
// workflow_update_requests, workflow_schedules and idempotency_keys. The
// sweep above (resealpayloads.go) never learned about them: it is written
// against event_history's own columns and its own two-column primary key,
// so a row already written to one of these tables under a retired key is
// not touched by it. The row stays READABLE -- the previous-key path in
// engine.PayloadEncryption still opens it -- but a rotation meant to retire
// that key fleet-wide cannot complete for these tables through what exists
// today. That is the gap this file closes.
//
// WHY A SEPARATE FILE RATHER THAN FOLDING INTO resealPayloads. These
// tables have HETEROGENEOUS PRIMARY KEYS -- a single bigint column
// (workflow_signals.id), a single text column (workflow_instances.id), two
// text columns (workflow_promises, workflow_update_requests), a uuid+text
// pair that is also the tenant column (workflow_schedules), and a
// bytea+uuid pair where the bytea is also not human-readable
// (idempotency_keys.key_hash). event_history's own two hardcoded
// placeholders ($1, $2) cannot express that, so generalising means building
// the WHERE clause from a variable-length key rather than reusing the
// existing function's shape.
//
// THE GENERALISATION THAT MAKES IT POSSIBLE: cast every primary-key column
// to text, both in the SELECT and in the WHERE equality, and let the
// database do the type-specific comparison. A bigint's ::text is its
// decimal string; a uuid's is its canonical form; a bytea's is Postgres's
// standard \x-prefixed hex -- all three are total, deterministic functions
// of the stored value, so round-tripping a value out through ::text and
// back into an equality predicate against that same cast selects exactly
// the row it came from. This is what lets one function walk every one of these tables
// without a type switch anywhere in it.
//
// resealValue (resealpayloads.go) needed NONE of this: it classifies a
// stored STRING by its own shape -- quoted (a jsonb column's JSON string
// literal) or bare (a text column's base64) -- not by the column's declared
// type. That is already documented there as deliberate ("the form is
// self-describing"), and it is the reason this file can share it unchanged:
// a function that does not ask what a column's SQL type is cannot be wrong
// about it.
//
// WHY tenant_id IS SOMETIMES A PRIMARY-KEY COLUMN AND SOMETIMES NOT.
// workflow_schedules' key is (tenant_id, name) and idempotency_keys' is
// (key_hash, tenant_id); both already select tenant_id for key matching, so
// a second, separate tenant_id read would be redundant, not wrong, but it
// would make the pending-row bookkeeping below carry two copies of the same
// value under two different names. tableSpec.pkCols is searched for
// "tenant_id" once per table precisely so the one value already fetched for
// the key is reused for the GCM additional authenticated data too -- the
// same tenant value drives both regardless of which path provided it.
//
// NOT A MIGRATION, for the same reason resealpayloads.go's own doc comment
// gives: the payload key is worker configuration read from a file, and
// nothing under migrations/ can hold it.
//
// RLS: every table here carries `FORCE ROW LEVEL SECURITY`
// (migrations/postgres/001_schema.sql), the same as event_history, so the
// same requirement applies -- --db must name a role RLS does not apply to.
// resealTable reads tenant_id (or a pk column that doubles as it) off every
// row rather than iterating a tenant list, for the exact reason
// resealPayloads's own doc comment gives: a tenant missing from a list
// contributes no rows, no errors and no findings, and the sweep reports
// clean while leaving unbound or unrotated ciphertext behind.

// tableSpec names one of the tables, its primary key (in column order,
// as created by migrations/postgres/001_schema.sql's own ADD CONSTRAINT
// lines), and the columns #2312 may have sealed.
type tableSpec struct {
	name   string
	pkCols []string
	cols   []string

	// pkTypes, when set, names the SQL type of each primary-key column (same length as pkCols), and the WHERE then compares in that type (`"xid" = $1::xid8`) instead of
	// through `"xid"::text = $1`. Empty for every table but one, which keeps today's ::text comparison byte for byte. The reason is the index: an expression over the column
	// cannot use the primary key's index, so each resealed row of a table with a composite key of non-text columns would cost a sequential scan of that table. workflow_changes
	// is the one that matters, because it holds every change for the retention window (cleat#4553). The type names come from the spec literal, never from input.
	pkTypes []string

	// sealPlaintext names columns in cols whose PLAINTEXT values this sweep seals,
	// instead of counting them as "not ciphertext" and leaving them. Empty for
	// every column but one, on purpose: for the rest, a plaintext value is
	// history from before encryption was turned on, which the mixed-history rule
	// leaves alone. workflow_payloads.compaction_state is different -- see its
	// entry.
	sealPlaintext []string
}

// pkPredicate is the WHERE term that matches primary-key column i against placeholder $n.
func (s tableSpec) pkPredicate(i, n int) string {
	if len(s.pkTypes) > 0 {
		return quoteIdent(s.pkCols[i]) + " = $" + strconv.Itoa(n) + "::" + s.pkTypes[i]
	}
	return quoteIdent(s.pkCols[i]) + "::text = $" + strconv.Itoa(n)
}

func (s tableSpec) sealsPlaintext(col string) bool {
	for _, c := range s.sealPlaintext {
		if c == col {
			return true
		}
	}
	return false
}

// sensitiveTableSpecs is cleat#2312's own column list, restated here rather
// than imported: engine.EncryptedEventColumns names event_history's columns
// specifically, and there is no equivalent exported list for these
// tables because sensitive_column_encryption.go calls each write site's
// encrypt helper directly rather than looping one. Re-derive by reading
// every encryptJSONColumnForStorage/encryptTextColumnForStorage call site:
//
//	git grep -n 'encrypt\(JSON\|Text\)ColumnForStorage' engine/*.go | grep -v _test
//
// and confirm the write sites end to end. Most of these columns are exercised
// by engine/sensitive_column_encryption_live_test.go's three test names; the
// two caller columns cleat#4514 added are confirmed by
// TestPGCallerIsSealedLikeThePayload (engine/caller_postgres_test.go: a raw
// SELECT caller shows no plaintext subject, and the store's readers return the
// plaintext) and their rotation by
// TestResealSensitiveTablesConvertsEachOfTheSix's two seeded caller values.
//
// workflow_instances is not in the list: since cleat#3245 B5 it holds no
// sensitive column on PostgreSQL, and this command is PostgreSQL only.
// workflow_leases is not in it either, and it carries cancellation_reason
// (cleat#3360 left the engine writing it only there); re-sealing that column is
// cleat#3344's own gap and not this list's to close.
var sensitiveTableSpecs = []tableSpec{
	{
		name:   "workflow_signals",
		pkCols: []string{"id"},
		cols:   []string{"payload", "caller"},
	},
	{
		name:   "workflow_promises",
		pkCols: []string{"workflow_id", "promise_id"},
		cols:   []string{"result", "error_msg"},
	},
	{
		name:   "workflow_update_requests",
		pkCols: []string{"workflow_id", "request_id"},
		cols:   []string{"payload", "result", "error_msg", "caller"},
	},
	{
		name:   "workflow_schedules",
		pkCols: []string{"tenant_id", "name"},
		cols:   []string{"input"},
	},
	{
		name:   "idempotency_keys",
		pkCols: []string{"key_hash", "tenant_id"},
		cols:   []string{"error_msg"},
	},
	{
		// cleat#3344: workflow_payloads carries the same sensitive columns
		// as workflow_instances (migrations/postgres/016_workflow_leases_and_payloads.sql
		// (folded into migrations/postgres/001_schema.sql by #3358),
		// extended by 018) but was missing from this list, so a reseal run
		// reported success while leaving its ciphertext under the retired
		// key. Re-derived, not copied from the issue, via the recipe this
		// var's own doc comment gives: every
		// encryptJSONColumnForStorage/encryptTextColumnForStorage call site
		// that writes workflow_payloads (engine/store_lifecycle.go's
		// writeResultPayload/writeErrorPayload/insertLeaseAndPayloadRows,
		// engine/store_admin.go, engine/store_admin_rereplay.go) seals
		// exactly these six columns. allowed_signals is also a
		// workflow_payloads column (migration 016) but is plain JSON via
		// encodeAllowedSignals, not one of the encrypt helpers, so it is
		// deliberately not listed here.
		//
		// cleat#3774: compaction_state is the seventh. Releases through 0.5.0
		// wrote it in the clear even with the flag on, so unlike every other
		// column here a plaintext value in it is not history from before
		// encryption -- it is the leak itself, written while encryption was on --
		// and sealPlaintext has this sweep seal it in place. It cannot be nulled
		// instead: compaction deletes the events the state summarises from
		// event_history in the transaction that writes it, so for a run that is
		// not finished it is the only copy of that history.
		name:   "workflow_payloads",
		pkCols: []string{"id"},
		cols: []string{
			"input", "result", "error_msg", "error_code", "error_op", "query_state",
			"compaction_state",
		},
		sealPlaintext: []string{"compaction_state"},
	},
	{
		// cleat#4553: the change feed's copy of a run's published state. workflow_changes.state is jsonb and holds the SAME sealed value workflow_payloads.query_state
		// held when the row was written (a JSON string literal wrapping base64 ciphertext), so a rotation that leaves it behind leaves the retired key readable from the
		// feed. A tombstone's state is NULL and is skipped. The key is (xid, seq), typed, so the WHERE uses workflow_changes_pkey: see tableSpec.pkTypes.
		// workflow_change_heads is not here: it holds a keyed hash of the plaintext, never ciphertext.
		name:    "workflow_changes",
		pkCols:  []string{"xid", "seq"},
		pkTypes: []string{"xid8", "bigint"},
		cols:    []string{"state"},
	},
}

// payloadEncryptionEverEnabled reports whether any worker has run against this
// database with --encrypt-sensitive-payloads on (engine.PayloadEncryptionState).
func payloadEncryptionEverEnabled(ctx context.Context, db *sql.DB) (bool, error) {
	var on bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM payload_encryption_ever_enabled)`).Scan(&on)
	return on, err
}

// resealBeforeWrite is called once per table, after its rows have been read and
// before the first write. Production leaves it nil; a test sets it to change a row
// inside the window the compare-and-set closes.
var resealBeforeWrite func(spec tableSpec)

// changedSinceRead reports whether any of the columns in old no longer holds what
// was read, or the row is gone.
func changedSinceRead(ctx context.Context, db *sql.DB, spec tableSpec, pk []string, old map[string]string) (bool, error) {
	cols := make([]string, 0, len(old))
	for c := range old {
		cols = append(cols, c)
	}
	sort.Strings(cols)
	sel := make([]string, len(cols))
	for i, c := range cols {
		sel[i] = quoteIdent(c) + "::text"
	}
	wheres := make([]string, len(spec.pkCols))
	args := make([]any, len(pk))
	for i := range spec.pkCols {
		wheres[i] = spec.pkPredicate(i, i+1)
		args[i] = pk[i]
	}
	//nolint:gosec // G202: identifiers come from the spec literal via quoteIdent; values are bound.
	q := "SELECT " + strings.Join(sel, ", ") + " FROM " + quoteIdent(spec.name) + " WHERE " + strings.Join(wheres, " AND ")
	holders := make([]sql.NullString, len(cols))
	dest := make([]any, len(cols))
	for i := range holders {
		dest[i] = &holders[i]
	}
	if err := db.QueryRowContext(ctx, q, args...).Scan(dest...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return false, err
	}
	for i, c := range cols {
		if !holders[i].Valid || holders[i].String != old[c] {
			return true, nil
		}
	}
	return false, nil
}

// isJSONObject reports whether s is a JSON object: the shape a plaintext
// compaction_state has, and one a sealed value (a JSON string literal) never has.
func isJSONObject(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "{") && json.Valid([]byte(t))
}

// sealLegacyPlaintextJSON seals a plaintext JSON object for a jsonb column in the
// form the engine writes (a JSON string literal wrapping base64 ciphertext, bound
// to the tenant), and verifies it opens to the same text before returning it:
// the plaintext is gone once this is written, so a seal that does not round-trip
// must not be.
func sealLegacyPlaintextJSON(enc *engine.PayloadEncryption, tenant, plain string) (string, error) {
	sealed, err := enc.Encrypt(tenant, []byte(plain))
	if err != nil {
		return "", err
	}
	back, form, err := enc.OpenAndClassify(tenant, sealed)
	if err != nil {
		return "", fmt.Errorf("sealed value does not open: %w", err)
	}
	if form != engine.PayloadFormDerived {
		return "", fmt.Errorf("sealed value is %s, not derived", form)
	}
	if string(back) != plain {
		return "", errors.New("sealed value does not round-trip")
	}
	return `"` + base64.StdEncoding.EncodeToString(sealed) + `"`, nil
}

// resealTable runs resealPayloads's own algorithm against one table named by
// spec, generalised over an arbitrary primary key instead of event_history's
// hardcoded (workflow_id, step).
func resealTable(ctx context.Context, db *sql.DB, enc *engine.PayloadEncryption,
	dryRun bool, out io.Writer, spec tableSpec) (resealStats, error) {

	var st resealStats

	// A plaintext value is sealed only on a database a worker has run with the
	// flag on (the marker cleat#2324 keeps). On one that never has, plaintext in
	// a column like compaction_state is simply how that deployment stores it, and
	// sealing it would leave rows its keyless workers cannot read.
	sealPlain := false
	if len(spec.sealPlaintext) > 0 {
		var err error
		if sealPlain, err = payloadEncryptionEverEnabled(ctx, db); err != nil {
			return st, fmt.Errorf("reading payload_encryption_ever_enabled: %w", err)
		}
	}

	tenantFromPK := -1
	for i, c := range spec.pkCols {
		if c == "tenant_id" {
			tenantFromPK = i
		}
	}

	selectCols := make([]string, 0, len(spec.pkCols)+1+len(spec.cols))
	for _, c := range spec.pkCols {
		selectCols = append(selectCols, quoteIdent(c)+"::text")
	}
	if tenantFromPK < 0 {
		selectCols = append(selectCols, "tenant_id::text")
	}
	selectCols = append(selectCols, quoteIdents(spec.cols)...)

	//nolint:gosec // G202: every identifier here (table name, pk columns, data
	// columns) comes from the sensitiveTableSpecs literal above, and each one is
	// wrapped by quoteIdent. Nothing read from the database or the command line
	// is concatenated into the query text -- same argument as resealpayloads.go's
	// own sel/q construction.
	sel := "SELECT " + strings.Join(selectCols, ", ") + " FROM " + quoteIdent(spec.name) +
		" ORDER BY " + strings.Join(quoteIdents(spec.pkCols), ", ")
	rows, err := db.QueryContext(ctx, sel)
	if err != nil {
		return st, fmt.Errorf("reading %s: %w", spec.name, err)
	}

	type pending struct {
		tenantID string
		pk       []string
		values   map[string]string // the sealed replacement, by column
		old      map[string]string // what the column held when it was read, by column
	}
	var work []pending

	for rows.Next() {
		pkVals := make([]sql.NullString, len(spec.pkCols))
		var tenant sql.NullString
		holders := make([]sql.NullString, len(spec.cols))

		scanTo := make([]any, 0, len(pkVals)+1+len(holders))
		for i := range pkVals {
			scanTo = append(scanTo, &pkVals[i])
		}
		if tenantFromPK < 0 {
			scanTo = append(scanTo, &tenant)
		}
		for i := range holders {
			scanTo = append(scanTo, &holders[i])
		}
		if err := rows.Scan(scanTo...); err != nil {
			rows.Close()
			return st, fmt.Errorf("scan %s: %w", spec.name, err)
		}
		st.Rows++

		pk := make([]string, len(pkVals))
		for i, v := range pkVals {
			pk[i] = v.String // every pk column across these tables is NOT NULL
		}
		tenantID := tenant.String
		if tenantFromPK >= 0 {
			tenantID = pk[tenantFromPK]
		}

		changed := map[string]string{}
		was := map[string]string{}
		for i, col := range spec.cols {
			if !holders[i].Valid || holders[i].String == "" {
				continue
			}
			next, kind, verr := resealValue(enc, tenantID, holders[i].String)
			switch kind {
			case valueConverted:
				st.Older++
				changed[col] = next
				was[col] = holders[i].String
			case valueCurrent:
				st.Current++
			case valueNotCiphertext:
				if sealPlain && spec.sealsPlaintext(col) && isJSONObject(holders[i].String) {
					sealed, serr := sealLegacyPlaintextJSON(enc, tenantID, holders[i].String)
					if serr != nil {
						st.Unreadable++
						fmt.Fprintf(out, "  UNREADABLE %s %s %s: %v\n", spec.name, strings.Join(pk, "/"), col, serr)
						break
					}
					st.Older++ // plaintext is the oldest form there is
					changed[col] = sealed
					was[col] = holders[i].String
					break
				}
				st.NotCipher++
			case valueUnreadable:
				st.Unreadable++
				fmt.Fprintf(out, "  UNREADABLE %s %s %s: %v\n", spec.name, strings.Join(pk, "/"), col, verr)
			}
		}
		if len(changed) > 0 {
			work = append(work, pending{tenantID, pk, changed, was})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return st, fmt.Errorf("iterate %s: %w", spec.name, err)
	}
	rows.Close()

	if dryRun {
		return st, nil
	}

	// THE WINDOW. Everything above is a read of the whole table; what follows is
	// the writes, one row at a time, so a worker can change a row between the two.
	// resealBeforeWrite is where a test forces that, and it is nil in production.
	if resealBeforeWrite != nil {
		resealBeforeWrite(spec)
	}

	for _, w := range work {
		names := make([]string, 0, len(w.values))
		for c := range w.values {
			names = append(names, c)
		}
		sort.Strings(names) // deterministic SQL, so a failure is reproducible

		args := make([]any, 0, len(w.pk)+len(names))
		for _, v := range w.pk {
			args = append(args, v)
		}
		sets := make([]string, 0, len(names))
		for i, c := range names {
			sets = append(sets, fmt.Sprintf("%s = $%d", quoteIdent(c), len(w.pk)+i+1))
			args = append(args, w.values[c])
		}
		wheres := make([]string, len(spec.pkCols))
		for i, c := range spec.pkCols {
			wheres[i] = quoteIdent(c) + "::text = $" + strconv.Itoa(i+1)
		}
		// COMPARE AND SET (cleat#3774, found in review). The replacement is sealed
		// from the value READ above, so writing it keyed on the primary key alone
		// overwrites whatever a worker wrote since. For compaction_state that is a
		// sealed copy of the OLD state laid over a new one while compaction_step
		// stays new, and a run that replays without the events compaction deleted.
		// Each column being replaced must still hold exactly what was read.
		for i, c := range names {
			wheres = append(wheres, fmt.Sprintf("%s::text = $%d", quoteIdent(c), len(w.pk)+len(names)+i+1))
			args = append(args, w.old[c])
		}

		_, writesQueryState := w.values["query_state"]
		reconcileProjection := spec.name == "workflow_payloads" && writesQueryState
		if reconcileProjection {
			args = append(args, w.tenantID)
			wheres = append(wheres, fmt.Sprintf("tenant_id = $%d", len(args)))
		}

		//nolint:gosec // G202: same argument as the SELECT above -- identifiers
		// from the literal spec via quoteIdent, every value bound as a parameter.
		q := "UPDATE " + quoteIdent(spec.name) + " SET " + strings.Join(sets, ", ") +
			" WHERE " + strings.Join(wheres, " AND ")
		var res sql.Result
		var err error
		if reconcileProjection {
			res, err = resealQueryStateRow(ctx, db, w.tenantID, q, args)
		} else {
			res, err = db.ExecContext(ctx, q, args...)
		}
		if err != nil {
			return st, fmt.Errorf("%s row %s: write failed: %w", spec.name, strings.Join(w.pk, "/"), err)
		}
		// Zero rows on an UPDATE of a row just read is one of two things, and they
		// are told apart by reading the row again. If a value is no longer what was
		// read (or the row is gone), a worker changed it first: nothing was
		// overwritten, the value is left for a re-run, and the sweep goes on. If it
		// is exactly what was read, then the row is readable but not writable --
		// same refusal resealPayloads makes, for the same reason: continuing would
		// count a rewrite that did not happen.
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			if changed, cerr := changedSinceRead(ctx, db, spec, w.pk, w.old); cerr != nil {
				return st, fmt.Errorf("%s row %s: write matched no row and the row could not be re-read: %w",
					spec.name, strings.Join(w.pk, "/"), cerr)
			} else if changed {
				st.Raced += len(names)
				fmt.Fprintf(out, "  CHANGED SINCE READ %s %s: left as it is; run the sweep again\n", spec.name, strings.Join(w.pk, "/"))
				continue
			}
			return st, fmt.Errorf("%s row %s matched no row on write: it was "+
				"read but not written, so this connection cannot complete the sweep",
				spec.name, strings.Join(w.pk, "/"))
		}
		st.Rewrote += len(names)
	}

	return st, nil
}

// resealSensitiveTables runs resealTable across every table in
// sensitiveTableSpecs and returns both the per-table breakdown (for the
// report) and the sum (for the exit-status decision, which does not care
// which table a shortfall is in).
func resealSensitiveTables(ctx context.Context, db *sql.DB, enc *engine.PayloadEncryption,
	dryRun bool, out io.Writer) ([]tableResealResult, resealStats, error) {

	results := make([]tableResealResult, 0, len(sensitiveTableSpecs))
	var total resealStats
	for _, spec := range sensitiveTableSpecs {
		st, err := resealTable(ctx, db, enc, dryRun, out, spec)
		results = append(results, tableResealResult{Table: spec.name, Stats: st})
		total.Rows += st.Rows
		total.Older += st.Older
		total.Rewrote += st.Rewrote
		total.Current += st.Current
		total.NotCipher += st.NotCipher
		total.Unreadable += st.Unreadable
		total.Raced += st.Raced
		if err != nil {
			return results, total, fmt.Errorf("%s: %w", spec.name, err)
		}
	}
	return results, total, nil
}

type tableResealResult struct {
	Table string
	Stats resealStats
}

// The projection trigger uses the payload row's tenant under FORCE RLS.
// The cross-tenant reseal scan binds that tenant only for the row being written.
func resealQueryStateRow(ctx context.Context, db *sql.DB, tenantID, query string, args []any) (sql.Result, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('cleat.tenant_id', $1, true)`, tenantID); err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return result, tx.Commit()
}
