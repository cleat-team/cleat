package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"

	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// WorkflowDef is a row from the workflow_defs table.
// It represents a deployed version of a workflow definition.

// PostgresStore implements WorkflowStore using a PostgreSQL database.
type PostgresStore struct {
	db                *sql.DB
	taskQueues        []string
	tenantID          string
	dialect           Dialect
	idempotencyKeyTTL time.Duration
	notifyChannel     string // PostgreSQL NOTIFY channel; empty = disabled

	// Encryption at rest for sensitive event payloads.
	encryption *PayloadEncryption
	// Every write path on this dialect encrypts, through the one encoding in
	// encodeEventForStorage. This NOTE used to say the batch path stored
	// plaintext because "adding encryption there would double-encrypt events
	// that flow through both paths", which was the reason it stayed plaintext
	// for as long as it did.
	//
	// Double-encrypting requires appendEventsInTx to be handed a record whose
	// fields are ALREADY ciphertext, and no caller does that: flush.go
	// encrypted into locals and never mutated rec, and FinalizeWorkflowSegment,
	// ContinueAsNew, the defer phase, the audit writes and AppendEventHistoryBatch
	// all pass records held in memory in plaintext. What was real, and is what
	// the note was reaching for, is an ORDERING constraint: the payload JSON
	// and the checksum must both be derived from the plaintext record before
	// anything is encrypted. encodeEventForStorage holds that ordering in one
	// place. See cleat#1306.
	encryptSensitivePayloads bool

	// quietDecryptLogs suppresses the per-field "decrypt failed" WARN for a
	// read whose caller returns the failure as an error and reports it itself
	// (readEventHistoryTx). The counter is unaffected. cleat#2311.
	quietDecryptLogs bool

	syncCommitOff bool // SET LOCAL synchronous_commit = off in finalize tx

	logger *slog.Logger

	Metrics *prometheus.Metrics
}

// SetSyncCommitOff sets synchronous_commit = off for finalize transactions.
func (s *PostgresStore) SetSyncCommitOff(v bool) { s.syncCommitOff = v }

// NewPostgresStore creates a PostgresStore scoped to the given task queues.
// The taskQueues slice specifies which task queues this worker pool should poll
// (e.g., "default", "gpu", "high-memory"). Defaults to ["default"].
// The tenantID defaults to the default tenant UUID from the tenant foundation migration.
func NewPostgresStore(db *sql.DB, taskQueues ...string) *PostgresStore {
	tqs := taskQueues
	if len(tqs) == 0 {
		tqs = []string{"default"}
	}
	return &PostgresStore{
		db:                db,
		taskQueues:        tqs,
		tenantID:          "00000000-0000-0000-0000-000000000000",
		dialect:           DialectPostgres,
		idempotencyKeyTTL: 720 * time.Hour,
	}
}

// WithIdempotencyKeyTTL returns a copy of the store with the given idempotency key TTL.
func (s *PostgresStore) WithIdempotencyKeyTTL(ttl time.Duration) *PostgresStore {
	cp := *s
	cp.idempotencyKeyTTL = ttl
	return &cp
}

// WithTenant returns a copy of the store scoped to the given tenant ID.
// This is used in the dispatch loop to set the correct tenant context
// before executing a workflow. The returned store's methods will set
// the RLS session variable via set_config.
func (s *PostgresStore) WithTenant(tenantID string) *PostgresStore {
	cp := *s
	cp.tenantID = tenantID
	return &cp
}

// WithLogger returns a copy of the store with the given structured logger.
func (s *PostgresStore) WithLogger(l *slog.Logger) *PostgresStore {
	cp := *s
	cp.logger = l
	return &cp
}

// log returns the configured logger or the default logger.
func (s *PostgresStore) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// WithEncryption returns a copy of the store with encryption at rest enabled.
func (s *PostgresStore) WithEncryption(enc *PayloadEncryption, enabled bool) *PostgresStore {
	cp := *s
	cp.encryption = enc
	cp.encryptSensitivePayloads = enabled
	return &cp
}

// WithNotifyChannel returns a copy of the store that sends PostgreSQL NOTIFY
// on dispatchable state changes (new workflows, released timers, signals, promises).
func (s *PostgresStore) WithNotifyChannel(channel string) *PostgresStore {
	cp := *s
	cp.notifyChannel = channel
	return &cp
}

// ErrPayloadDecryption reports that a stored payload could not be decrypted
// with the key ring this process holds: a wrong key, a key that was rotated out
// of the ring, or ciphertext that has been damaged. cleat#2311.
//
// It is a fact about the READER, not about the run. A worker that holds the key
// can read the same row, so a caller that is about to act on the history
// (replay) must not fail or complete the run on it -- it should hand the run
// back. Display paths (streaming, the shadow-column check) may still choose to
// show the "[DECRYPTION_FAILED]" placeholder and carry on; they ignore this
// error deliberately, and say so where they do.
var ErrPayloadDecryption = errors.New("payload decryption failed")

// decryptEventRecord decrypts sensitive event record fields (when
// encryption is enabled). It does not redact: a store hands back what was
// stored, because replay acts on it, and redaction is applied where data
// leaves the system (egress.go).
//
// A field that cannot be decrypted is logged and set to "[DECRYPTION_FAILED]"
// so it is clear the data is unreadable rather than silently keeping
// ciphertext, AND the first such failure is returned wrapped in
// ErrPayloadDecryption. The placeholder alone is not a report: before #2311 it
// was the only one, and replay treated it as data -- the run ended FAILED on
// the checksum chain, or, with checksums off, DONE with the placeholder in its
// result. Every field is still processed after a failure so the record is
// fully populated for a caller that ignores the error.
//
// decryptField decrypts an encrypted field value, logging on failure.
// When useBytesDecrypt is true, the value is treated as raw ciphertext
// (Decrypt); otherwise it is treated as a base64-encoded ciphertext
// (DecryptString).
// tc is the tenant's cipher, derived ONCE by the caller. Passed rather than
// derived here because this is called ten times per row, and a derivation costs
// about what a GCM open costs -- see tenantCipher in encryption.go for the
// measurement. Deriving per field would double the crypto on every read.
func (s *PostgresStore) decryptField(tc *tenantCipher, encrypted, fieldName, workflowID string, step int, useBytesDecrypt bool) (string, error) {
	// An empty stored value was never produced by the encryptor, so there is
	// nothing here to decrypt and nothing to report. EncryptString always
	// returns at least a nonce and a GCM tag, so it cannot return "" --
	// TestAnEmptyFieldIsNotADecryptionFailure asserts that, because this
	// guard is only correct while it holds.
	//
	// Without it the read path disagrees with the write path, which skips
	// seven of these ten fields when they are empty (engine/flush.go). The
	// disagreement is not a corner case: a plain call event leaves all seven
	// empty, so every ordinary event in every history came back carrying
	// seven false reports of data loss. See cleat#1377.
	if encrypted == "" {
		return "", nil
	}

	// A value that is not shaped like a sealed one was never sealed, so there
	// is nothing to fail: it is data that was written before encryption was
	// switched on (an operator turning --encrypt-sensitive-payloads on for an
	// existing deployment, which is an ordinary upgrade), or by a writer that
	// did not encrypt it (child_input under cleat#2328, sharded workers before
	// cleat#2308). Returning it as it is keeps the read agreeing with what
	// develop did for them, and it keeps the strict replay load from releasing
	// such a run forever. Only a value that IS sealed-shaped and fails to open
	// is a decryption failure. See sealedShape for what "shaped" means and
	// where it can be wrong.
	if !sealedShape(encrypted, useBytesDecrypt) {
		return encrypted, nil
	}

	var decrypted string
	var err error
	if useBytesDecrypt {
		var b []byte
		b, err = tc.open([]byte(encrypted))
		decrypted = string(b)
	} else {
		var raw []byte
		raw, err = base64.StdEncoding.DecodeString(encrypted)
		if err == nil {
			var b []byte
			b, err = tc.open(raw)
			decrypted = string(b)
		}
	}
	if err != nil {
		if !s.quietDecryptLogs {
			s.log().WarnContext(context.Background(), "decrypt failed", "field", fieldName, "workflow_id", workflowID, "step", step, "error", err)
		}
		if s.Metrics != nil {
			s.Metrics.RecordDecryptionError(context.Background())
		}
		return "[DECRYPTION_FAILED]", fmt.Errorf("%w: %s at step %d of workflow %s: %v", ErrPayloadDecryption, fieldName, step, workflowID, err)
	}
	return decrypted, nil
}

// minSealedLen is the shortest value the encryptor can produce: a 12-byte AES-GCM
// nonce and a 16-byte tag around an empty plaintext. EncryptString of "" is
// still this long (TestAnEmptyFieldIsNotADecryptionFailure asserts it), so
// anything shorter was never sealed.
const minSealedLen = 12 + 16

// sealedShape reports whether a stored field value could be the output of the
// encryptor, as opposed to plaintext that predates it.
//
//   - The eight string fields are stored as base64 of the sealed bytes, so a
//     value is sealed-shaped when it is valid base64 that decodes to at least
//     minSealedLen bytes. JSON, and anything with a space, a brace or a quote,
//     is not valid base64.
//   - Request and Response reach decryptField as the RAW bytes (the read path
//     has already base64-decoded them), so a sealed one is at least
//     minSealedLen bytes of what is, in effect, random data, and a plaintext
//     one is text. A value is sealed-shaped when it is that long and is not
//     valid UTF-8; random bytes of that length are valid UTF-8 with
//     probability about 2^-28, JSON never is invalid.
//
// It can be wrong in one direction only: a plaintext string field whose text
// is itself valid base64 of 28 or more bytes (an opaque token in a signal
// payload, say) is treated as sealed and reported as a decryption failure. That
// fails closed, on a value nobody wrote as JSON, and is the price of not
// having an envelope: engine/encryption.go documents why there is no version
// prefix.
func sealedShape(v string, raw bool) bool {
	if raw {
		return len(v) >= minSealedLen && !utf8.ValidString(v)
	}
	b, err := base64.StdEncoding.DecodeString(v)
	return err == nil && len(b) >= minSealedLen
}

func (s *PostgresStore) decryptEventRecord(rec *EventRecord, workflowID string) error {
	var firstErr error
	if s.encryption != nil && s.encryptSensitivePayloads {
		// ONE DERIVATION FOR THE WHOLE ROW; see decryptField's doc.
		tc, err := s.encryption.forTenant(tenantForAAD(s.tenantID))
		if err != nil {
			s.log().WarnContext(context.Background(), "derive tenant key failed",
				"workflow_id", workflowID, "step", rec.Step, "error", err)
			return fmt.Errorf("%w: deriving the tenant key for step %d of workflow %s: %v", ErrPayloadDecryption, rec.Step, workflowID, err)
		}
		// keep records the first failure and lets the rest of the row be
		// processed, so a caller that ignores the error still gets a record
		// with every unreadable field marked.
		keep := func(v string, err error) string {
			if err != nil && firstErr == nil {
				firstErr = err
			}
			return v
		}
		// Request and Response are base64-decoded by tryDecodeBase64,
		// so they hold raw ciphertext bytes and must be decrypted via Decrypt.
		rec.Request = keep(s.decryptField(tc, rec.Request, "Request", workflowID, rec.Step, true))
		rec.Response = keep(s.decryptField(tc, rec.Response, "Response", workflowID, rec.Step, true))
		// Err, SignalPayload, ChildInput, NewInput, PluginInput, PluginOutput,
		// PromiseResult, PromiseError are stored as base64-encoded ciphertexts
		// (no extra base64 layer), so DecryptString is correct.
		rec.Err = keep(s.decryptField(tc, rec.Err, "Err", workflowID, rec.Step, false))
		rec.SignalPayload = keep(s.decryptField(tc, rec.SignalPayload, "SignalPayload", workflowID, rec.Step, false))
		rec.ChildInput = keep(s.decryptField(tc, rec.ChildInput, "ChildInput", workflowID, rec.Step, false))
		rec.NewInput = keep(s.decryptField(tc, rec.NewInput, "NewInput", workflowID, rec.Step, false))
		rec.PluginInput = keep(s.decryptField(tc, rec.PluginInput, "PluginInput", workflowID, rec.Step, false))
		rec.PluginOutput = keep(s.decryptField(tc, rec.PluginOutput, "PluginOutput", workflowID, rec.Step, false))
		rec.PromiseResult = keep(s.decryptField(tc, rec.PromiseResult, "PromiseResult", workflowID, rec.Step, false))
		rec.PromiseError = keep(s.decryptField(tc, rec.PromiseError, "PromiseError", workflowID, rec.Step, false))
	}

	return firstErr
}

// decryptPayloadJSON decrypts the payload JSONB column if encryption is
// enabled and returns the decrypted (or original) payload string.
//
// A payload that is not a JSON string literal was never sealed -- the sealed
// form is `"<base64>"` (EncryptJSON), and a plaintext payload is an object --
// so it is returned as it is with no error. That is the mixed-history case and
// it is not a failure. A payload that IS in the sealed form and will not open
// is: it is returned unchanged for a caller that ignores the error, and the
// error wraps ErrPayloadDecryption (cleat#2311).
func (s *PostgresStore) decryptPayloadJSON(payloadStr string) (string, error) {
	if s.encryption != nil && s.encryptSensitivePayloads && payloadStr != "" {
		decrypted, err := s.encryption.DecryptJSON(tenantForAAD(s.tenantID), []byte(payloadStr))
		if err == nil {
			return string(decrypted), nil
		}
		if !looksSealed(payloadStr) {
			return payloadStr, nil
		}
		if !s.quietDecryptLogs {
			s.log().WarnContext(context.Background(), "decrypt payload JSON failed", "error", err)
		}
		if s.Metrics != nil {
			s.Metrics.RecordDecryptionError(context.Background())
		}
		return payloadStr, fmt.Errorf("%w: payload column: %v", ErrPayloadDecryption, err)
	}
	return payloadStr, nil
}

// decryptEventRecordForDisplay and decryptPayloadForDisplay are the lenient
// forms, for the read paths whose output is shown rather than acted on --
// streaming and the shadow-column comparison. They keep what those paths did
// before cleat#2311: a field that will not open shows as "[DECRYPTION_FAILED]"
// and the read carries on. The failure is still logged and counted by the
// strict form underneath; only the returned error is dropped, here and
// nowhere else, so that dropping it is a visible choice rather than a bare
// call whose result nobody read.
//
// Replay does NOT use these. See LoadEventHistory.
func (s *PostgresStore) decryptEventRecordForDisplay(rec *EventRecord, workflowID string) {
	_ = s.decryptEventRecord(rec, workflowID)
}

func (s *PostgresStore) decryptPayloadForDisplay(payloadStr string) string {
	out, _ := s.decryptPayloadJSON(payloadStr)
	return out
}

// looksSealed reports whether a payload column value has the shape
// EncryptJSON produces: a JSON string literal.
func looksSealed(payload string) bool {
	return len(payload) >= 2 && payload[0] == '"' && payload[len(payload)-1] == '"'
}

// setRLSOnTx executes SELECT set_config to set the RLS tenant_id
// for the given transaction. This ensures the RLS policy on tenant-scoped
// tables correctly filters rows by the current tenant. Must be called
// after BEGIN and before any tenant-scoped queries.
func (s *PostgresStore) setRLSOnTx(tx *sql.Tx) error {
	if s.tenantID == "" {
		return fmt.Errorf("setRLSOnTx: tenant ID must be set before beginning an RLS-scoped transaction")
	}
	_, err := tx.Exec("SELECT set_config('cleat.tenant_id', $1, true)", s.tenantID)
	return err
}

// beginTxWithRLS begins a transaction and sets the RLS tenant context,
// ensuring all subsequent queries in the transaction are scoped to the
// current tenant. The caller must commit or rollback the returned tx.
func (s *PostgresStore) beginTxWithRLS(ctx context.Context) (*sql.Tx, error) {
	return s.beginTxWithRLSOptions(ctx, nil)
}

func (s *PostgresStore) beginReadCommittedTxWithRLS(ctx context.Context) (*sql.Tx, error) {
	return s.beginTxWithRLSOptions(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func (s *PostgresStore) beginTxWithRLSOptions(ctx context.Context, options *sql.TxOptions) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, options)
	if err != nil {
		return nil, fmt.Errorf("beginTxWithRLS: begin tx: %w", err)
	}
	if err := s.setRLSOnTx(tx); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("set row-level security: %w", err)
	}
	return tx, nil
}

// Heartbeat renews this worker's lease on one workflow instance, fenced on
// (assigned_to, generation), and reports whether the lease still held.
//
// # The decision: wire it, not delete it (B4)
//
// This was the one per-workflow generation-checked heartbeat in the store and
// nothing called it: cmd/cleat-worker's heartbeat loop called only
// BatchHeartbeat, which by its own (now-removed; see cleat#2008) doc comment
// did not check generation because it refreshed every workflow this worker
// held in one statement. A generation-checked function nothing calls is a
// trap for the next reader -- it reads like a safety net that is actually
// just dead code. cleat#2008 replaced that call with HeartbeatBatchFenced,
// which does check generation in the same one round trip, but this method
// stays: it is still what flush.go and store_intent.go call, below.
//
// # Where it is actually used now
//
// Not as the primary fencing mechanism for the two hot paths B4 found
// unfenced. Postgres's per-step flush (engine/flush.go's insertEventSQL) and
// all three dialects' write-ahead-intent statements
// (engine/store_intent.go) fold the (assigned_to, generation) check directly
// into the INSERT/UPDATE's own WHERE clause instead -- see insertEventSQL's
// doc for why: an earlier version of this fix called Heartbeat as a separate
// statement before every write, and a round-trip-counting measurement
// against the real test database found that cost exactly double the round
// trips per event (8 vs 4, tenanted path) for a guarantee that was still
// only an argument about timing, not an atomic fact. Heartbeat's own SQL
// did not need to change for that rewrite; the callers did.
//
// Heartbeat is still called from three places, all of them the case where
// folding the check into the write statement was not available or not worth
// it:
//
//   - flush.go's afterFencedInsert and store_intent.go's
//     intentFenceOrNotPending call it as a *disambiguation* step, and only
//     on the rare path where a fenced write's own statement reported zero
//     rows affected -- distinguishing "the fence failed" from "the row was
//     already terminal / not pending", which are both legitimate zero-row
//     outcomes for different reasons. The common case (a row was actually
//     written) never reaches this call.
//   - engine/flush.go calls it once, upfront, before dispatching to
//     MySQLStore's/MSSQLStore's flushEventForStep (flush_dialect.go). Those
//     two dialects' per-step insert goes through appendEventsInTxOpts, a
//     function also used for genuinely unfenced multi-event batch writes
//     (FinalizeWorkflowSegment, AppendEventHistoryBatch), so folding a fence
//     predicate into its SQL would fence those other callers too; a
//     Heartbeat-before-write check, scoped to the one caller that needs it,
//     was the trade made instead. See flush_dialect.go's perStepEventFlusher
//     doc.
//   - adaptive_flush.go's partitionFencedBatch does not call this method
//     directly -- it runs the equivalent renewal for every distinct claim in
//     a batch in one query -- but exists for the same reason: a single
//     Heartbeat call cannot fence a batch spanning many workflow instances
//     at once.
//
// For the two call sites that still do a Heartbeat-before-write (unlike the
// disambiguation callers, these do incur it on every call, not just the rare
// path): a successful Heartbeat does not just check the lease, it renews it
// -- heartbeat_at = now(), unconditionally, for the row that matched. Since
// ReapStaleInstances only reclaims a workflow whose heartbeat_at predates the
// reap timeout (tens of seconds in every deployment config this repo ships),
// the window that matters is "between the renewal and the timeout elapsing",
// not "between the renewal and the write milliseconds later" -- which is why
// this is safe despite being two statements rather than one, for the two
// places it is still used that way.
func (s *PostgresStore) Heartbeat(ctx context.Context, workflowID, workerID string, generation int64) (bool, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return false, fmt.Errorf("heartbeat: begin: %w", err)
	}
	defer tx.Rollback()

	// cleat#3245 B2 moved heartbeat_at to workflow_leases, and B3b moved the
	// fence there too: this one UPDATE is the whole heartbeat. It takes the
	// lease row's lock, and a reclaim mirrors its generation bump onto that
	// row in its own transaction, so the two serialize on it. A reclaim that
	// commits first leaves the predicate matching nothing -- an UPDATE that
	// waited on the row re-checks its WHERE against the row's new version --
	// and one that comes second waits for this commit. The workflow_instances
	// row is neither read nor locked.
	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases
		SET heartbeat_at = now()
		WHERE id = $1 AND assigned_to = $2 AND generation = $3
	`, workflowID, workerID, generation)
	if err != nil {
		return false, fmt.Errorf("heartbeat: lease: %w", err)
	}
	// The lease row is the only copy of heartbeat_at, so a renewal that
	// matched no lease row renewed nothing the reaper reads. Report it as a
	// lost fence rather than let the caller believe it still holds the run.
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("heartbeat: lease rows affected: %w", err)
	}

	return n > 0, tx.Commit()
}

// HeartbeatBatchFenced heartbeats every given (workflowID, generation) pair
// in one round trip, fenced per pair. See the interface doc for the design;
// cleat#2008 replaced BatchHeartbeat with this at the worker's one call site
// rather than running both.
func (s *PostgresStore) HeartbeatBatchFenced(ctx context.Context, workerID string, runs []GenerationKey) ([]string, error) {
	if len(runs) == 0 {
		return nil, nil
	}
	byID := make(map[string]int64, len(runs))
	ids := make([]string, 0, len(runs))
	for _, r := range runs {
		byID[r.WorkflowID] = r.Generation
		ids = append(ids, r.WorkflowID)
	}

	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("heartbeat batch fenced: begin: %w", err)
	}
	defer tx.Rollback()

	// FOR UPDATE holds these rows through the UPDATE below, in the same
	// transaction -- a reclaim landing between a check and a separate update
	// statement is exactly the race this exists to close, not reopen.
	rows, err := tx.QueryContext(ctx, `
		SELECT id, generation FROM workflow_leases
		WHERE assigned_to = $1 AND status = 'running' AND id = ANY($2)
		FOR UPDATE
	`, workerID, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("heartbeat batch fenced: select: %w", err)
	}
	eligible := make([]string, 0, len(runs))
	eligibleSet := make(map[string]bool, len(runs))
	for rows.Next() {
		var id string
		var gen int64
		if err := rows.Scan(&id, &gen); err != nil {
			rows.Close()
			return nil, fmt.Errorf("heartbeat batch fenced: scan: %w", err)
		}
		if wantGen, ok := byID[id]; ok && wantGen == gen {
			eligible = append(eligible, id)
			eligibleSet[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("heartbeat batch fenced: rows: %w", err)
	}
	rows.Close()

	lost := make([]string, 0, len(runs))
	for _, id := range ids {
		if !eligibleSet[id] {
			lost = append(lost, id)
		}
	}

	if len(eligible) > 0 {
		// cleat#3245 B2: workflow_leases only -- heartbeat_at is no longer
		// written to workflow_instances. "eligible" was fenced against the
		// leases' live (id, generation) above (B3b moved that fence off
		// workflow_instances), and the FOR UPDATE still holds those rows, so
		// no separate fence check is needed here.
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflow_leases SET heartbeat_at = now() WHERE id = ANY($1)
		`, pq.Array(eligible)); err != nil {
			return nil, fmt.Errorf("heartbeat batch fenced: lease update: %w", err)
		}
	}
	return lost, tx.Commit()
}

// CompleteWorkflow marks a workflow as done.
func (s *PostgresStore) GetQueryState(ctx context.Context, workflowID, key string) (string, error) {
	// cleat#2312: `->>` indexes INTO a jsonb OBJECT, and an encrypted
	// query_state column no longer holds one -- it holds EncryptJSON's
	// output, a JSON STRING literal wrapping base64 ciphertext. `->>` on a
	// scalar string returns SQL NULL rather than an error, so this would
	// silently answer "" for every key, for every workflow, the moment
	// --encrypt-sensitive-payloads is on. ListQueryState already reads the
	// whole column and decrypts it; routing through that and picking the one
	// key out of its map costs one extra round trip through Go, only when
	// encryption is actually enabled.
	if s.encryption != nil && s.encryptSensitivePayloads {
		all, err := s.ListQueryState(ctx, workflowID)
		if err != nil {
			return "", err
		}
		return all[key], nil
	}

	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return "", fmt.Errorf("get query state: begin: %w", err)
	}
	defer tx.Rollback()

	var value sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT query_state ->> $2 FROM workflow_payloads WHERE id = $1
	`, workflowID, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", tx.Commit()
	}
	if err != nil {
		return "", fmt.Errorf("get query state: %w", err)
	}
	return value.String, tx.Commit()
}

// ListQueryState returns every key a run published. cleat#1571.
//
// SELECTS THE WHOLE COLUMN AND DECODES IN GO, rather than using each dialect's
// JSON functions as GetQueryState does. The single-key readers need the
// database to reach INTO the document -- ->> here, JSON_EXTRACT on MySQL,
// JSON_VALUE on SQL Server -- and those spellings genuinely differ. Reading the
// whole document needs none of that, so all four stores share one shape and
// one decoder, and there is no per-dialect JSON semantics to diverge.
func (s *PostgresStore) ListQueryState(ctx context.Context, workflowID string) (map[string]string, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("list query state: begin: %w", err)
	}
	defer tx.Rollback()

	var raw sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT query_state FROM workflow_payloads WHERE id = $1`, workflowID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]string{}, tx.Commit()
	}
	if err != nil {
		return nil, fmt.Errorf("list query state: %w", err)
	}
	// cleat#2312: the shared opener decrypts before decodeQueryState, which is shared across all
	// four stores and expects an already-plaintext JSON object -- MySQL and
	// SQL Server never encrypt this column at all.
	out, derr := s.openQueryStateErr(raw)
	if errors.Is(derr, ErrPayloadDecryption) {
		return nil, fmt.Errorf("list query state: %w", derr)
	}
	if derr != nil {
		return nil, derr
	}
	return out, tx.Commit()
}

// ListWorkflows returns workflow instances filtered by the given filter parameters,
// ordered by creation time DESC. Supports search by input content, error message,
// and combined full-text search, as well as pagination via Offset/Limit.
func (s *PostgresStore) ListWorkflows(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
	// cleat#2312: see ErrSearchUnavailableUnderEncryption's own doc comment.
	if (filter.InputContains != "" || filter.ErrorContains != "") &&
		s.encryption != nil && s.encryptSensitivePayloads {
		return nil, ErrSearchUnavailableUnderEncryption
	}
	if err := s.queryStateFilterError(filter); err != nil {
		return nil, err
	}
	if filter.OrderState != "" {
		if s.SealsQueryState() {
			return nil, ErrStateOrderUnavailableUnderEncryption
		}
		return s.stateListing().list(ctx, filter)
	}
	if err := listOrderError(filter); err != nil {
		return nil, err
	}

	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("list workflows: begin: %w", err)
	}
	defer tx.Rollback()

	d := s.dialect
	// cleat#3245 Phase 3 step 3 piece F: workflow_leases JOIN workflow_payloads,
	// not workflow_instances -- see postgresWorkflowListJoinColumns' doc
	// comment for which column lives on which side.
	qb := NewQueryBuilder(d,
		"SELECT "+postgresWorkflowListJoinColumns()+listedStateColumn(filter.IncludeState, "p.")+" FROM workflow_leases l JOIN workflow_payloads p ON l.id = p.id WHERE 1=1",
	)

	applyWorkflowFilters(qb, d, filter, "l.id")
	if filter.HasQueryStateCondition() || filter.After != nil {
		// A keyset position names no tenant, so a page after a position is scoped here as well as by row-level
		// security: a cursor is a value a caller hands back, and it must not be able to reach a row the
		// connection's policy did not already allow (cleat#4541; see CountWorkflows for the same on a state filter).
		qb.AddCondition("p.tenant_id = %s", s.tenantID)
	}
	applyWorkflowListPaging(qb, d, filter, "l.id")

	query, args := qb.SQL()
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list workflows: %w", err)
	}
	defer rows.Close()

	workflows, err := s.scanListedWorkflows(ctx, rows, filter)
	if err != nil {
		return nil, err
	}
	return workflows, tx.Commit()
}

// scanListedWorkflows reads the rows of a postgresWorkflowListJoinColumns() query into instances, decrypting
// what the listing displays. ListWorkflows and the query-state window search (cleat#3775) both read
// through it, so a page found by searching shows exactly what the same page shows when listed.
func (s *PostgresStore) scanListedWorkflows(ctx context.Context, rows *sql.Rows, filter WorkflowFilter) ([]WorkflowInstance, error) {
	var workflows []WorkflowInstance
	budget := listedStateBudget{limit: filter.MaxStateBytes}
	for rows.Next() {
		wf, err := s.scanStateListRow(ctx, rows, filter)
		if err != nil {
			return nil, err
		}
		if err := budget.charge(&wf); err != nil {
			return nil, err
		}

		workflows = append(workflows, wf)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return workflows, nil
}

func (s *PostgresStore) scanStateListRow(ctx context.Context, rows *sql.Rows, filter WorkflowFilter) (WorkflowInstance, error) {
	var wf WorkflowInstance
	var nextWakeAt, createdAt sql.NullTime
	var assignedTo, errorCode, errorOp, errorMsg, stateRaw sql.NullString
	var defName sql.NullString
	var defVersion sql.NullInt32
	var stateVersion int64
	dest := []any{&wf.ID, &defName, &defVersion, &wf.Status, &wf.Input,
		&assignedTo, &nextWakeAt, &errorCode, &errorOp, &errorMsg, &createdAt, &wf.Generation, &wf.Priority, &wf.TraceID, &wf.ReclaimCount,
		&wf.CancellationRequested, &wf.CompletedBy}
	if filter.IncludeState {
		dest = append(dest, &stateRaw, &stateVersion)
	}
	if err := rows.Scan(dest...); err != nil {
		return WorkflowInstance{}, fmt.Errorf("scan workflow: %w", err)
	}
	wf.DefName, wf.DefVersion = defName.String, int(defVersion.Int32)
	if filter.IncludeState {
		wf.StateVersion = &stateVersion
		// Opened with the store's own key, so a sealing deployment shows the state its caller could read
		// from GET .../query one run at a time, and no more.
		setListedState(&wf, stateRaw, s.openQueryState, filter.StateKeys)
	}
	if nextWakeAt.Valid {
		wf.NextWakeAt = nextWakeAt.Time
	}
	if createdAt.Valid {
		wf.CreatedAt = createdAt.Time
	}
	wf.AssignedTo = assignedTo.String
	// cleat#2312: decrypt what this listing reads. The guard above
	// already refuses InputContains/ErrorContains under encryption, so
	// this is purely for display -- there is no search result whose
	// correctness depends on these values.
	if decryptedInput, derr := s.decryptPayloadJSON(string(wf.Input)); derr == nil {
		wf.Input = json.RawMessage(decryptedInput)
	} else {
		s.log().WarnContext(ctx, "decrypt listed workflow input failed", "workflow_id", wf.ID, "error", derr)
	}
	if decrypted, derr := s.decryptTextColumnFromStorage(errorCode.String, "error_code"); derr == nil {
		wf.ErrorCode = decrypted
	} else {
		wf.ErrorCode = errorCode.String
		s.log().WarnContext(ctx, "decrypt listed workflow error_code failed", "workflow_id", wf.ID, "error", derr)
	}
	if decrypted, derr := s.decryptTextColumnFromStorage(errorOp.String, "error_op"); derr == nil {
		wf.ErrorOp = decrypted
	} else {
		wf.ErrorOp = errorOp.String
		s.log().WarnContext(ctx, "decrypt listed workflow error_op failed", "workflow_id", wf.ID, "error", derr)
	}
	if decrypted, derr := s.decryptTextColumnFromStorage(errorMsg.String, "error_msg"); derr == nil {
		wf.Error = decrypted
	} else {
		wf.Error = errorMsg.String
		s.log().WarnContext(ctx, "decrypt listed workflow error_msg failed", "workflow_id", wf.ID, "error", derr)
	}
	return wf, nil
}

// GetWorkflowByID returns a single workflow instance by ID.
// GetWorkflowByID carries its own tenant predicate, rather than leaving the
// scoping entirely to row-level security.
//
// cleat#1180: the statement was `WHERE id = $1`. Inside beginTxWithRLS the
// policy narrows it to one tenant, so under ENFORCED RLS the behaviour was
// already right and the missing predicate was invisible. Over a bypassing
// connection it was not -- measured, not reasoned: a store scoped to tenant B
// returned tenant A's row, and GetTerminalRun (which starts here) therefore
// answered a whole chain walk from another tenant's head.
//
// A bypassing connection is reachable: `-rls-check` accepts `off`, and its
// default `auto` only warns unless --require-auth is set. So whether this
// statement was scoped was a property of the DEPLOYMENT FLAGS rather than of
// the query, and nothing said so.
//
// WHY THIS IS A CORRECTION RATHER THAN A POLICY CHANGE. Both other dialects
// have always had it -- mysql_ops.go `WHERE id = ? AND tenant_id = ?`,
// mssql_deployment.go `WHERE id = @p1 AND tenant_id = @p2` -- because neither
// has row-level security to fall back on. PostgreSQL was the only one of the
// three without it. That also settles the compatibility question without
// needing to audit callers: a caller that RELIED on reading another tenant's
// row here would already be broken on two of three dialects, so no correct
// one can exist.
//
// Under enforced RLS this adds nothing the policy was not already doing, which
// is why it is safe; the value is that the query now says what it means on a
// connection where the policy is not doing it.
func (s *PostgresStore) GetWorkflowByID(ctx context.Context, id string) (*WorkflowInstance, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("get workflow: begin: %w", err)
	}
	defer tx.Rollback()

	var wf WorkflowInstance
	var stateVersion int64
	var nextWakeAt, heartbeatAt, completedAt, startedAt sql.NullTime
	var assignedTo, errorMsg sql.NullString
	var result, resultRaw sql.NullString
	var errorCode, errorOp sql.NullString
	var continuedFrom, parentWorkflowID sql.NullString
	var inputRaw json.RawMessage

	// cleat#3245 Phase 3 step 3 piece F: workflow_leases JOIN workflow_payloads,
	// not workflow_instances. def_name, def_version, input, result, error_msg,
	// error_code, error_op, trace_id and completed_at are on l's payloads side
	// (READ: trace_id and completed_at are defined in migrations/postgres/001_schema.sql); every other column
	// below is leases-only. id and tenant_id exist on both and are qualified
	// to l's copy -- the join predicate makes them equal, RLS makes both
	// sides' tenant_id the caller's own.
	err = tx.QueryRowContext(ctx, `
		SELECT l.id, p.def_name, p.def_version, l.status, p.input,
		       l.assigned_to, l.heartbeat_at, l.next_wake_at, p.completed_at, l.started_at, p.result::text, p.error_msg, p.error_code, p.error_op,
		       l.generation, COALESCE(l.priority, 0) AS priority,
		       COALESCE(p.trace_id, ''), l.tenant_id, l.continued_from, l.reclaim_count, l.parent_workflow_id,
		       l.created_at, COALESCE(l.pending_terminal_status, ''),
		       COALESCE(l.cancellation_requested, false), COALESCE(l.cancellation_reason, ''),
		       COALESCE(l.completed_by, ''), p.query_state_version
		FROM workflow_leases l JOIN workflow_payloads p ON l.id = p.id
		WHERE l.id = $1 AND l.tenant_id = $2
	`, id, s.tenantID).Scan(&wf.ID, &wf.DefName, &wf.DefVersion, &wf.Status, &inputRaw,
		&assignedTo, &heartbeatAt, &nextWakeAt, &completedAt, &startedAt, &resultRaw, &errorMsg, &errorCode, &errorOp,
		&wf.Generation, &wf.Priority,
		&wf.TraceID, &wf.TenantID, &continuedFrom, &wf.ReclaimCount, &parentWorkflowID,
		&wf.CreatedAt, &wf.PendingTerminalStatus,
		&wf.CancellationRequested, &wf.CancellationReason, &wf.CompletedBy, &stateVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, tx.Commit()
	}
	if err != nil {
		return nil, fmt.Errorf("get workflow: %w", err)
	}

	// cleat#2312: decrypt every sensitive-at-rest column this query reads.
	// The first failure is returned (matching decryptEventRecord's
	// own "report the first, keep going so the rest of the record is still
	// populated" contract), but every field is still processed so a caller
	// that ignores the error still gets a fully-attempted record.
	var firstDecryptErr error
	keepJSON := func(v string, err error) string {
		if err != nil && firstDecryptErr == nil {
			firstDecryptErr = err
		}
		return v
	}
	keepText := func(v string, err error) string {
		if err != nil && firstDecryptErr == nil {
			firstDecryptErr = err
		}
		return v
	}
	inputRaw = json.RawMessage(keepJSON(s.decryptPayloadJSON(string(inputRaw))))
	// The column is read as its exact JSON text; what `#>> '{}'` returned is derived from it (cleat#3807).
	result = sql.NullString{String: extractedJSONText(resultRaw.String), Valid: resultRaw.Valid}
	extractedResult := result.String
	if result.Valid {
		// result #>> '{}' above TEXT-EXTRACTS the jsonb value, which for a
		// JSON STRING scalar strips the surrounding quotes -- so a sealed
		// result (EncryptJSON's "<base64>" JSON-string-literal wire format)
		// arrives here as the BARE base64, not the quoted form
		// decryptPayloadJSON expects. decryptTextColumnFromStorage is the
		// one that reads bare base64 -- the same shape '#>>' leaves any
		// other sealed jsonb column in. Measured by this package's own
		// live test after the wrong call here returned ciphertext unchanged
		// with no error (sealedShape saw a quoted form that was never
		// there and judged it "never sealed").
		result.String = keepText(s.decryptTextColumnFromStorage(result.String, "result"))
	}
	// cleat#3807: `#>> '{}'` above strips a plaintext string scalar's quotes and turns JSON null into SQL NULL, so
	// a workflow that returned the string "yes" read back as `yes`. The exact JSON text is what the API serves.
	result.String = exactJSONText(extractedResult, result.String, resultRaw.String)
	if resultRaw.Valid {
		result.Valid = true
	}
	errorMsg.String = keepText(s.decryptTextColumnFromStorage(errorMsg.String, "error_msg"))
	errorCode.String = keepText(s.decryptTextColumnFromStorage(errorCode.String, "error_code"))
	errorOp.String = keepText(s.decryptTextColumnFromStorage(errorOp.String, "error_op"))
	wf.CancellationReason = keepText(s.decryptTextColumnFromStorage(wf.CancellationReason, "cancellation_reason"))

	wf.StateVersion = &stateVersion
	wf.Input = inputRaw
	wf.AssignedTo = assignedTo.String
	if result.Valid {
		compacted := bytes.NewBuffer(nil)
		if err := json.Compact(compacted, []byte(result.String)); err == nil {
			result.String = compacted.String()
		}
	}
	wf.Result = result.String
	wf.Error = errorMsg.String
	wf.ErrorCode = errorCode.String
	wf.ErrorOp = errorOp.String
	wf.ContinuedFrom = continuedFrom.String
	if nextWakeAt.Valid {
		wf.NextWakeAt = nextWakeAt.Time
	}
	if completedAt.Valid {
		wf.CompletedAt = &completedAt.Time
	}
	if startedAt.Valid {
		wf.StartedAt = &startedAt.Time
	}
	if parentWorkflowID.Valid {
		wf.ParentWorkflowID = &parentWorkflowID.String
	}
	if firstDecryptErr != nil {
		return &wf, fmt.Errorf("get workflow: %w", firstDecryptErr)
	}
	return &wf, tx.Commit()
}

// ---- Schedule methods ----

func (s *PostgresStore) CreateSchedule(ctx context.Context, sch Schedule) error {
	if err := sch.ValidateForCreate(); err != nil {
		return err
	}
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("create schedule: begin: %w", err)
	}
	defer tx.Rollback()

	digest := scheduleRequestDigest(sch)
	key := nullableScheduleKey(sch.IdempotencyKey)

	// Look the key up BEFORE inserting, not only on the way out of a conflict.
	// A retry that reuses both the key and the name violates two constraints at
	// once, and which one the database reports is not something to depend on --
	// the answer would be "this name is taken" for a caller whose whole point is
	// that it is the one who took it.
	if sch.IdempotencyKey != "" {
		var stored sql.NullString
		err := tx.QueryRowContext(ctx, `
			SELECT request_digest FROM workflow_schedules
			WHERE tenant_id = $1 AND idempotency_key = $2
		`, s.tenantID, sch.IdempotencyKey).Scan(&stored)
		switch {
		case err == nil:
			return scheduleIdempotencyVerdict(stored, digest)
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("create schedule: read idempotency key: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `SAVEPOINT before_schedule_insert`); err != nil {
		return fmt.Errorf("create schedule: savepoint: %w", err)
	}

	// cleat#2312: input is sensitive-at-rest. Sealed into a separate
	// variable, after digest (above) was already computed from the
	// plaintext sch.Input -- the digest must stay comparable to a future
	// retry's own plaintext digest, which scheduleRequestDigest computes the
	// same way every time.
	tc, err := s.tenantCipherForWrite()
	if err != nil {
		return fmt.Errorf("create schedule: derive tenant key: %w", err)
	}
	sealedInput, err := encryptJSONColumnForStorage(string(scheduleInputOrDefault(sch.Input)), tc)
	if err != nil {
		return fmt.Errorf("create schedule: encrypt input: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_schedules (name, def_name, entry_point, cron_expression, input, disabled_at, next_run_at, tenant_id, timezone, misfire_policy, catch_up_limit, overlap_policy, idempotency_key, request_digest)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
	`, sch.Name, sch.DefName, sch.EntryPoint, sch.CronExpression, sealedInput, sch.DisabledAt, sch.NextRunAt, s.tenantID,
		scheduleTimezoneOrDefault(sch.Timezone), MisfirePolicyOrDefault(sch.MisfirePolicy),
		CatchUpLimitOrDefault(sch.CatchUpLimit), OverlapPolicyOrDefault(sch.OverlapPolicy),
		key, digest)
	if err != nil {
		// 23505 is unique_violation. Detected while the error is still a
		// *pq.Error, so nothing above the store has to read a message -- same
		// idiom as compaction.go's 40P01 deadlock check.
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			// WHICH of the two unique constraints, now that there are two.
			// Answering ErrScheduleExists for an idempotency-key collision
			// would tell a caller its own retry hit somebody else's name.
			//
			// This branch is the RACE, not the ordinary retry -- the lookup
			// above already served that. Two concurrent first-requests carrying
			// one key both miss the read and one loses the insert; the loser
			// re-reads and returns the answer its rival is about to return.
			//
			// THE ROLLBACK TO SAVEPOINT IS NOT OPTIONAL. PostgreSQL marks the
			// whole transaction aborted on a constraint violation, so without
			// it the re-read fails with "current transaction is aborted" and
			// this path silently degrades to ErrScheduleExists -- correct-
			// looking, untestable by any single-threaded test, and wrong
			// exactly when it matters.
			if sch.IdempotencyKey != "" {
				if _, rerr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT before_schedule_insert`); rerr == nil {
					var stored sql.NullString
					if qerr := tx.QueryRowContext(ctx, `
						SELECT request_digest FROM workflow_schedules
						WHERE tenant_id = $1 AND idempotency_key = $2
					`, s.tenantID, sch.IdempotencyKey).Scan(&stored); qerr == nil {
						return scheduleIdempotencyVerdict(stored, digest)
					}
				}
			}
			return fmt.Errorf("%w: %s", ErrScheduleExists, sch.Name)
		}
		return err
	}
	return tx.Commit()
}

func (s *PostgresStore) ListSchedules(ctx context.Context) ([]Schedule, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("list schedules: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT name, def_name, entry_point, cron_expression, input, disabled_at, next_run_at, last_run_at, timezone, tenant_id, misfire_policy, catch_up_limit, overlap_policy, COALESCE(last_run_id, '')
		FROM workflow_schedules WHERE tenant_id = $1 ORDER BY name
	`, s.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var schedules []Schedule
	for rows.Next() {
		var sch Schedule
		var lastRunAt sql.NullTime
		if err := rows.Scan(&sch.Name, &sch.DefName, &sch.EntryPoint, &sch.CronExpression,
			&sch.Input, &sch.DisabledAt, &sch.NextRunAt, &lastRunAt, &sch.Timezone, &sch.TenantID,
			&sch.MisfirePolicy, &sch.CatchUpLimit, &sch.OverlapPolicy, &sch.LastRunID); err != nil {
			return nil, err
		}
		if lastRunAt.Valid {
			sch.LastRunAt = &lastRunAt.Time
		}
		// cleat#2312.
		if decrypted, derr := s.decryptPayloadJSON(string(sch.Input)); derr == nil {
			sch.Input = json.RawMessage(decrypted)
		} else {
			s.log().WarnContext(ctx, "decrypt listed schedule input failed", "schedule", sch.Name, "error", derr)
		}
		schedules = append(schedules, sch)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return schedules, tx.Commit()
}

func (s *PostgresStore) DeleteSchedule(ctx context.Context, name string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("delete schedule: begin: %w", err)
	}
	defer tx.Rollback()

	// Inside the transaction, so the row cannot appear between the check and
	// the delete. cleat#1297.
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM workflow_schedules WHERE name = $1 AND tenant_id = $2`,
		name, s.tenantID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrScheduleNotFound
	}

	_, err = tx.ExecContext(ctx, `DELETE FROM workflow_schedules WHERE name = $1 AND tenant_id = $2`, name, s.tenantID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *PostgresStore) SetScheduleEnabled(ctx context.Context, name string, enabled bool) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("set schedule enabled: begin: %w", err)
	}
	defer tx.Rollback()

	// See ErrScheduleNotFound: RowsAffected cannot answer this on MySQL, so
	// the check is explicit and identical on every dialect. cleat#1297.
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM workflow_schedules WHERE name = $1 AND tenant_id = $2`,
		name, s.tenantID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrScheduleNotFound
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE workflow_schedules
		   SET disabled_at = CASE WHEN $2 THEN NULL ELSE COALESCE(disabled_at, now()) END
		 WHERE name = $1 AND tenant_id = $3
	`, name, enabled, s.tenantID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// SetScheduleEnabledGuarded is SetScheduleEnabled under the guard of GuardedScheduleStore: the same existence read and the
// same UPDATE, in the transaction that first takes the tenant's incarnation lock (cleat#3552 S5e).
func (s *PostgresStore) SetScheduleEnabledGuarded(ctx context.Context, name string, enabled bool, incarnation int64) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("set schedule enabled guarded: begin: %w", err)
	}
	defer tx.Rollback()

	locked, ok, err := pgLockTenantIncarnation(ctx, tx)
	if err != nil {
		return err
	}
	if !ok || locked != incarnation {
		return ErrIncarnationMoved
	}

	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM workflow_schedules WHERE name = $1 AND tenant_id = $2`,
		name, s.tenantID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrScheduleNotFound
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE workflow_schedules
		   SET disabled_at = CASE WHEN $2 THEN NULL ELSE COALESCE(disabled_at, now()) END
		 WHERE name = $1 AND tenant_id = $3
	`, name, enabled, s.tenantID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *PostgresStore) GetDueSchedules(ctx context.Context) ([]Schedule, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("get due schedules: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT name, def_name, entry_point, cron_expression, input, disabled_at, next_run_at, last_run_at, timezone, tenant_id, misfire_policy, catch_up_limit, overlap_policy, COALESCE(last_run_id, '')
		FROM workflow_schedules
		WHERE disabled_at IS NULL AND next_run_at <= now() AND tenant_id = $1
		FOR UPDATE SKIP LOCKED
	`, s.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// scanDueSchedules used to be shared with GetDueSchedulesAcrossTenants,
	// which #1926 retired in favor of unconditional per-tenant rotation. It now
	// has exactly one caller (verified with
	// `grep -rn "scanDueSchedules(" --include="*.go" . | grep -v _test.go`),
	// so nothing else depends on its column list matching a RETURNS TABLE
	// elsewhere.
	schedules, err := scanDueSchedules(rows)
	if err != nil {
		return nil, err
	}
	// cleat#2312: decrypt before anything downstream uses Input -- this
	// feeds the cron dispatcher's own start-new-run call, not only display.
	for i := range schedules {
		decrypted, derr := s.decryptPayloadJSON(string(schedules[i].Input))
		if derr != nil {
			return nil, fmt.Errorf("get due schedules: decrypt input: %w", derr)
		}
		schedules[i].Input = json.RawMessage(decrypted)
	}
	return schedules, tx.Commit()
}

// CompactHistory deletes old events and saves compaction state for a workflow.
//
// THE FENCE COMES FIRST, and a lost fence is an error. It used to delete the
// events, then take the fence, then COMMIT whether or not the fence held
// (cleat#3409): when a reclaim moved the generation in between, the delete
// committed, no snapshot was written and the call returned nil -- steps below
// keepStep gone with nothing covering them. Measured on PostgreSQL with events
// at steps 0-4 and a 400 ms holder that bumped the generation:
//
//	before   err=nil  events left 2 of 5  compaction_step NULL
//	after    err=ErrFenceLost  events left 5 of 5  compaction_step NULL
//
// Fence-first also fixes the lock order. finalize_workflow_status (migration
// 007) takes the lease row and THEN deletes the run's events; this took events
// then lease, so the two deadlocked (40P01, reproduced 3 of 3 runs by
// TestCompactHistoryAndFinalizeTakeTheirLocksInTheSameOrder). It now takes the
// lease row first, in finalize's order.
//
// The generation compared here is read in this same transaction, not supplied by
// the caller, so the fence only catches a reclaim that lands between the read
// and the lock. It does not establish that the caller still owns the run; that
// is a separate question (see cleat#3409).
func (s *PostgresStore) CompactHistory(ctx context.Context, workflowID string, compactionState []byte, compactionStep int, keepStep int) error {
	tc, err := s.tenantCipherForWrite()
	if err != nil {
		return fmt.Errorf("compact history: cipher: %w", err)
	}
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("compact history: begin: %w", err)
	}
	defer tx.Rollback()

	// Read current generation for optimistic locking.
	var gen int64
	err = tx.QueryRowContext(ctx, `SELECT generation FROM workflow_leases WHERE id = $1`, workflowID).Scan(&gen)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return tx.Commit() // Workflow no longer exists.
		}
		return fmt.Errorf("compact history: get generation: %w", err)
	}

	// cleat#3360: compacted_at had no reader anywhere -- not even the
	// payloads mirror this table was never given -- so it was dropped from
	// workflow_instances rather than kept write-only.
	// cleat#3245 B1b: compaction_state/compaction_step are written to
	// workflow_payloads only. The generation fence is on workflow_leases since
	// B3b, which every reclaim updates in its own transaction: FOR NO KEY
	// UPDATE re-checks generation after waiting on a concurrent writer, so a
	// generation that moved under us matches nothing.
	var fenced string
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM workflow_leases
		WHERE id = $1 AND generation = $2
		FOR NO KEY UPDATE
	`, workflowID, gen).Scan(&fenced)
	if errors.Is(err, sql.ErrNoRows) {
		// Nothing has been written; returning rolls the transaction back.
		return fmt.Errorf("compact history: %w", ErrFenceLost)
	}
	if err != nil {
		return fmt.Errorf("compact history: fence: %w", err)
	}

	// cleat#3837: the first row this leaves behind chains its checksum from the
	// last one it deletes, so that checksum goes into the state, read in the
	// same transaction and before the delete. Without it nothing can verify the
	// retained history from its first row, and the run fails on resume.
	var boundary sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT checksum FROM event_history
		WHERE workflow_id = $1 AND step < $2
		ORDER BY step DESC LIMIT 1
	`, workflowID, keepStep).Scan(&boundary)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("compact history: read boundary checksum: %w", err)
	}
	if compactionState, err = withBoundaryChecksum(compactionState, boundary.String); err != nil {
		return fmt.Errorf("compact history: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		DELETE FROM event_history WHERE workflow_id = $1 AND step < $2
	`, workflowID, keepStep)
	if err != nil {
		return fmt.Errorf("compact history: delete: %w", err)
	}

	// cleat#3774: the state is the sensitive fields of the events just deleted,
	// copied out of a history the store had opened, so with
	// --encrypt-sensitive-payloads on it is sealed exactly as the columns it
	// came from are (a jsonb column holds EncryptJSON's string literal, the
	// same shape workflow_payloads.input takes). Written in the clear it left a
	// readable copy of data the flag exists to keep unreadable, beside the
	// sealed originals. tc is nil, and the bytes unchanged, when it is off.
	sealedState, err := encryptJSONColumnForStorage(string(compactionState), tc)
	if err != nil {
		return fmt.Errorf("compact history: seal state: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_payloads
		SET compaction_state = $1, compaction_step = $2
		WHERE id = $3
	`, []byte(sealedState), compactionStep, workflowID); err != nil {
		return fmt.Errorf("compact history: update: %w", err)
	}

	return tx.Commit()
}

// GetCompactionCandidates returns workflow IDs that need compaction.
func (s *PostgresStore) GetCompactionCandidates(ctx context.Context, threshold int, limit int) ([]string, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("get compaction candidates: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT w.id
		FROM workflow_instances w
		-- cleat#3245 B1a: def_name/def_version/compaction_step are
		-- workflow_payloads columns; read them there.
		JOIN workflow_payloads p ON p.id = w.id
		JOIN (
			SELECT workflow_id, COUNT(*) AS cnt, MIN(step) AS min_step
			FROM event_history
			GROUP BY workflow_id
		) e ON w.id = e.workflow_id
		-- LEFT, not INNER: a workflow whose definition row is missing must stay
		-- a candidate on the global threshold rather than vanishing from
		-- compaction entirely. With d NULL, NULLIF(NULL,0) is NULL and COALESCE
		-- falls through to $1, which is exactly the behaviour before cleat#889.
		LEFT JOIN workflow_defs d
		       ON d.name = p.def_name AND d.version = p.def_version
		      AND d.tenant_id = w.tenant_id
		WHERE e.cnt > COALESCE(NULLIF(d.max_history_length, 0), $1)
		  -- A run is a candidate if it was never compacted, or if its recorded
		  -- boundary is the first row it still has. compaction_step is the first
		  -- retained STEP, so on a consistent run it equals the smallest step left.
		  -- A run where it does not (the old second compaction wrote an index there
		  -- and deleted by step) is refused by CompactWorkflowHistory every time;
		  -- left in, enough of them fill the batch and no other run is compacted
		  -- (cleat#3838, found by cleat-review).
		  AND (p.compaction_step IS NULL OR p.compaction_step = e.min_step)
		ORDER BY e.cnt DESC
		LIMIT $2
	`, threshold, limit)
	if err != nil {
		return nil, fmt.Errorf("get compaction candidates: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan compaction candidate: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, tx.Commit()
}

// LoadCompactionState loads the compaction state JSON for a workflow instance.
func (s *PostgresStore) LoadCompactionState(ctx context.Context, workflowID string) (*CompactionState, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("load compaction state: begin: %w", err)
	}
	defer tx.Rollback()

	var rawJSON []byte
	err = tx.QueryRowContext(ctx, `
		SELECT compaction_state FROM workflow_payloads
		WHERE id = $1
	`, workflowID).Scan(&rawJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, tx.Commit()
	}
	if err != nil {
		return nil, fmt.Errorf("load compaction state: %w", err)
	}
	if rawJSON == nil {
		return nil, tx.Commit()
	}
	// cleat#3774: sealed with the rest of the sensitive columns when
	// --encrypt-sensitive-payloads is on. A state written before that (an
	// object, not a string literal) reads as it always did -- the mixed-history
	// rule decryptPayloadJSON states -- and a sealed one that will not open is an
	// error wrapping ErrPayloadDecryption. It must not become a nil state: the
	// events it summarises are deleted from event_history in the transaction that
	// wrote it, so a caller that carried on without it would replay the tail
	// alone and diverge.
	plain, err := s.decryptPayloadJSON(string(rawJSON))
	if err != nil {
		return nil, fmt.Errorf("load compaction state: %w", err)
	}
	var cs CompactionState
	if err := json.Unmarshal([]byte(plain), &cs); err != nil {
		return nil, fmt.Errorf("unmarshal compaction state: %w", err)
	}
	return &cs, tx.Commit()
}

// ---- PromiseStore interface implementation ----

// CreatePromise creates a new promise for a workflow instance.
func (s *PostgresStore) AcquireConcurrencyKey(ctx context.Context, key, workflowID string, ttl time.Duration) (bool, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return false, fmt.Errorf("acquire concurrency key: begin: %w", err)
	}
	defer tx.Rollback()

	got, err := s.acquireConcurrencyKeyInTx(ctx, tx, key, workflowID, ttl)
	if err != nil || !got {
		return false, err
	}
	return true, tx.Commit()
}

// acquireConcurrencyKeyInTx is AcquireConcurrencyKey's body on a transaction the caller owns (the reset takes a lock in its own transaction,
// cleat#1985): delete this key's expired row, then insert. It reports false when another workflow holds the key.
func (s *PostgresStore) acquireConcurrencyKeyInTx(ctx context.Context, tx *sql.Tx, key, workflowID string, ttl time.Duration) (bool, error) {
	// Delete expired keys for this key hash within the current tenant.
	_, err := tx.ExecContext(ctx, `DELETE FROM concurrency_keys WHERE key_hash = digest($1, 'sha256') AND expires_at < now() AND tenant_id = $2`, key, s.tenantID)
	if err != nil {
		return false, fmt.Errorf("acquire concurrency key: delete expired: %w", err)
	}

	// Try to insert. ON CONFLICT DO NOTHING means if the key_hash already exists,
	// the RETURNING clause returns no rows.
	// make_interval(secs => <float>) rather than fmt.Sprintf("%d seconds",
	// int(ttl.Seconds())).
	//
	// That truncated: a 500 ms TTL became "0 seconds", so the key was born
	// expired and the next caller took it -- two workflows holding the same
	// mutual-exclusion key, with nothing logged. Sub-second is not an exotic
	// input here: the guest API is specified in milliseconds
	// (engine/locking.go converts it with guestMsDuration, which also bounds it; it was time.Duration(ttlMs)*time.Millisecond before cleat#4105), so
	// truncating to whole seconds contradicts the contract callers are
	// written against. IMPROVEMENT-PLAN 3.34.
	var returnedWorkflowID string
	err = tx.QueryRowContext(ctx, `
		INSERT INTO concurrency_keys (key_hash, key_text, workflow_id, expires_at, tenant_id)
		VALUES (digest($1, 'sha256'), $1, $2, now() + make_interval(secs => $3), $4)
		ON CONFLICT (key_hash, tenant_id) DO NOTHING
		RETURNING workflow_id
	`, key, workflowID, ttl.Seconds(), s.tenantID).Scan(&returnedWorkflowID)

	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("acquire concurrency key: %w", err)
	}
	return true, nil
}

// ReleaseConcurrencyKey releases a concurrency key held by workflowID.
func (s *PostgresStore) ReleaseConcurrencyKey(ctx context.Context, key, workflowID string) (bool, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return false, fmt.Errorf("release concurrency key: begin: %w", err)
	}
	defer tx.Rollback()

	// workflow_id is in the predicate, not just the tenant. Without it this
	// matched any row for the key within the tenant, so B could release A's
	// lock and C could then take it while A was still running and still
	// believed it held it -- mutual exclusion gone, silently (cleat#1188).
	res, err := tx.ExecContext(ctx, `DELETE FROM concurrency_keys WHERE key_hash = digest($1, 'sha256') AND workflow_id = $2 AND tenant_id = $3`, key, workflowID, s.tenantID)
	if err != nil {
		return false, fmt.Errorf("release concurrency key: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, tx.Commit()
}

// ReleaseWorkflowConcurrencyKeys releases all concurrency keys held by a workflow.
func (s *PostgresStore) ReleaseWorkflowConcurrencyKeys(ctx context.Context, workflowID string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("release workflow concurrency keys: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `DELETE FROM concurrency_keys WHERE workflow_id = $1 AND tenant_id = $2`, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("release workflow concurrency keys: %w", err)
	}
	// A registered queue's slot lives in queue_holders; release it with the bare
	// keys so a finished run frees its queue slot the same way it frees a mutex.
	_, err = tx.ExecContext(ctx, `DELETE FROM queue_holders WHERE workflow_id = $1 AND tenant_id = $2`, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("release workflow concurrency keys: queue holders: %w", err)
	}
	return tx.Commit()
}

// ReapExpiredConcurrencyKeys deletes every concurrency key and queue holder
// whose run is no longer live for the current tenant, plus every expired
// queue rate token. Returns the number of rows deleted (keys plus queue
// holders plus queue rate tokens).
//
// cleat#1965: a row is freed the moment its run goes terminal -- or is
// missing outright, e.g. pruned by retention after a failed release -- not
// on a fixed clock. `expires_at < now()` is kept as a backstop alongside the
// run-state check, for whatever that join misses; see claimedKeyTTL's own
// comment for why it no longer decides validity on its own.
func (s *PostgresStore) ReapExpiredConcurrencyKeys(ctx context.Context) (int64, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("reap expired concurrency keys: begin: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
		DELETE FROM concurrency_keys ck
		WHERE ck.tenant_id = $1
		  AND (
		    ck.expires_at < now()
		    OR NOT EXISTS (SELECT 1 FROM workflow_leases wl
		                     WHERE wl.id = ck.workflow_id AND wl.tenant_id = ck.tenant_id
		                       AND wl.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))
		  )
	`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("reap expired concurrency keys: %w", err)
	}
	n, _ := result.RowsAffected()

	// A worker that dies holding a registered-queue claim, or whose release
	// failed, leaves a queue_holders row behind; the same run-state rule frees
	// it, with the same time-based backstop.
	hresult, err := tx.ExecContext(ctx, `
		DELETE FROM queue_holders qh
		WHERE qh.tenant_id = $1
		  AND (
		    qh.expires_at < now()
		    OR NOT EXISTS (SELECT 1 FROM workflow_leases wl
		                     WHERE wl.id = qh.workflow_id AND wl.tenant_id = qh.tenant_id
		                       AND wl.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))
		  )
	`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("reap expired concurrency keys: queue holders: %w", err)
	}
	hn, _ := hresult.RowsAffected()

	// cleat#1918. A rate token outlives its own usefulness the moment its
	// window closes -- nothing re-reads an expired one, only the count-in-window
	// query above (store_lifecycle.go's acquireCandidateConcurrencyKey), which
	// already filters on expires_at > now(). Left unreaped it is dead weight
	// rather than a correctness bug, but it is dead weight this same reaper
	// already exists to remove for its two siblings.
	rresult, err := tx.ExecContext(ctx, `DELETE FROM queue_rate_tokens WHERE expires_at < now() AND tenant_id = $1`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("reap expired concurrency keys: queue rate tokens: %w", err)
	}
	rn, _ := rresult.RowsAffected()
	return n + hn + rn, tx.Commit()
}

// GetConcurrencyKeyCount returns the number of non-expired concurrency keys
// held by the given workflow.
func (s *PostgresStore) GetConcurrencyKeyCount(ctx context.Context, workflowID string) (int, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("get concurrency key count for %s: begin: %w", workflowID, err)
	}
	defer tx.Rollback()

	var count int
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM concurrency_keys
		WHERE workflow_id = $1 AND expires_at > now() AND tenant_id = $2
	`, workflowID, s.tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("get concurrency key count for %s: %w", workflowID, err)
	}
	return count, tx.Commit()
}

// GetEventCount returns the event_count for a workflow instance.
func (s *PostgresStore) GetEventCount(ctx context.Context, workflowID string) (int, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("get event count for %s: begin: %w", workflowID, err)
	}
	defer tx.Rollback()

	var count int
	err = tx.QueryRowContext(ctx, `SELECT event_count FROM workflow_instances WHERE id = $1`, workflowID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("get event count for %s: %w", workflowID, err)
	}
	return count, tx.Commit()
}

// ---- Sticky Session implementations (Feature 10) ----

// UpdateStickyWorker sets the sticky worker for a workflow.
func (s *PostgresStore) UpdateStickyWorker(ctx context.Context, workflowID, workerID string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("update sticky worker: begin: %w", err)
	}
	defer tx.Rollback()

	// No `AND tenant_id` here, and that is not the omission it looks like.
	// This applies to BOTH sticky-worker statements -- the update below and the
	// NULL-out in ClearStickyWorker -- on all three dialects.
	//
	// MySQL's copies carry the predicate and Postgres's do not,
	// which is cleat#1012's exact shape -- a statement tenant-scoped on one
	// dialect of three -- and it has been half-filed as a defect at least once.
	// It is not one. workflow_leases has
	//
	//   CREATE POLICY tenant_isolation_leases ON workflow_leases
	//       USING (tenant_id = cleat.assert_tenant_set());
	//
	// and a policy with no FOR clause applies to every command, UPDATE
	// included, so the row this statement can reach is already bounded to
	// the session's tenant. SQL Server has session-context policies doing the
	// same job. MySQL has no row-level security, which is precisely why its
	// copy states the predicate in SQL.
	//
	// The asymmetry IS the design. Before filing one of these, check which
	// layer holds the property up: the answer is in the migration, not in the
	// Go. Since cleat#3245 B3c the lease row holds the only copy of
	// sticky_worker_id that is written; the workflow_instances column goes
	// with the baseline regeneration (B5).
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases SET sticky_worker_id = $2 WHERE id = $1
	`, workflowID, workerID); err != nil {
		return fmt.Errorf("update sticky worker: %w", err)
	}
	return tx.Commit()
}

// ClearStickyWorker removes the sticky worker assignment.
func (s *PostgresStore) ClearStickyWorker(ctx context.Context, workflowID string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("clear sticky worker: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		-- No AND tenant_id, deliberately: RLS bounds this. See the note on
		-- UpdateStickyWorker above.
		UPDATE workflow_leases SET sticky_worker_id = NULL WHERE id = $1
	`, workflowID); err != nil {
		return fmt.Errorf("clear sticky worker: %w", err)
	}
	return tx.Commit()
}

// ---------------------------------------------------------------------------
// Update Request methods (Feature 3: Update Handler)
// ---------------------------------------------------------------------------

// CreateUpdateRequest registers an incoming update request for a workflow.
func (s *PostgresStore) RecordWorkflowMemorySample(ctx context.Context, defName string, sampleBytes int64) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("record memory sample: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx,
		`INSERT INTO workflow_memory_samples (def_name, sample_bytes, tenant_id) VALUES ($1, $2, $3)`,
		defName, sampleBytes, s.tenantID)
	if err != nil {
		return fmt.Errorf("record memory sample: insert sample: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_memory_stats (def_name, mean_bytes, sample_count, updated_at, tenant_id)
		VALUES ($1, $2, 1, now(), $3)
		ON CONFLICT (tenant_id, def_name) DO UPDATE SET
			mean_bytes   = (workflow_memory_stats.alpha * $2 + (1 - workflow_memory_stats.alpha) * workflow_memory_stats.mean_bytes),
			sample_count = workflow_memory_stats.sample_count + 1,
			updated_at   = now()
	`, defName, float64(sampleBytes), s.tenantID)
	if err != nil {
		return fmt.Errorf("record memory sample: upsert stats: %w", err)
	}

	return tx.Commit()
}

// LoadMemoryEstimates returns EWMA mean bytes for all def_names.
func (s *PostgresStore) LoadMemoryEstimates(ctx context.Context) (map[string]float64, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("load memory estimates: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx,
		`SELECT def_name, mean_bytes FROM workflow_memory_stats WHERE tenant_id = $1`, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("load memory estimates: %w", err)
	}

	estimates := make(map[string]float64)
	for rows.Next() {
		var name string
		var mean float64
		if err := rows.Scan(&name, &mean); err != nil {
			rows.Close()
			return nil, fmt.Errorf("load memory estimates: scan: %w", err)
		}
		estimates[name] = mean
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("load memory estimates: %w", err)
	}
	rows.Close()
	return estimates, tx.Commit()
}

// LoadMemoryStats returns full distribution statistics for all def_names.
func (s *PostgresStore) LoadMemoryStats(ctx context.Context) ([]WorkflowMemoryStats, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("load memory stats: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT def_name,
		       MIN(sample_bytes)::BIGINT,
		       AVG(sample_bytes),
		       MAX(sample_bytes)::BIGINT,
		       COALESCE(percentile_cont(0.10) WITHIN GROUP (ORDER BY sample_bytes)::BIGINT, 0),
		       COALESCE(percentile_cont(0.25) WITHIN GROUP (ORDER BY sample_bytes)::BIGINT, 0),
		       COALESCE(percentile_cont(0.50) WITHIN GROUP (ORDER BY sample_bytes)::BIGINT, 0),
		       COALESCE(percentile_cont(0.75) WITHIN GROUP (ORDER BY sample_bytes)::BIGINT, 0),
		       COALESCE(percentile_cont(0.90) WITHIN GROUP (ORDER BY sample_bytes)::BIGINT, 0),
		       COALESCE(percentile_cont(0.99) WITHIN GROUP (ORDER BY sample_bytes)::BIGINT, 0),
		       COUNT(*)::INTEGER
		FROM workflow_memory_samples
		WHERE tenant_id = $1
		GROUP BY def_name
		ORDER BY def_name
	`, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("load memory stats: %w", err)
	}

	var stats []WorkflowMemoryStats
	for rows.Next() {
		var st WorkflowMemoryStats
		if err := rows.Scan(&st.DefName, &st.MinBytes, &st.AvgBytes, &st.MaxBytes,
			&st.P10, &st.P25, &st.P50, &st.P75, &st.P90, &st.P99, &st.SampleCount); err != nil {
			rows.Close()
			return nil, fmt.Errorf("load memory stats: scan: %w", err)
		}
		stats = append(stats, st)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("load memory stats: %w", err)
	}
	rows.Close()
	return stats, tx.Commit()
}

// QueueDepth returns the count of ready workflows in the store's task queues that are DUE: next_wake_at has
// passed, which is the claim's own predicate. A run suspended on a timer or a signal wait is written as
// status 'ready' with a FUTURE next_wake_at (ReleaseWorkflow), cannot be claimed, and was counted until cleat#4510,
// so a deployment whose runs mostly sleep read as having a backlog. 'terminating' is not counted, as before.
func (s *PostgresStore) QueueDepth(ctx context.Context) (int64, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("queue depth: begin: %w", err)
	}
	defer tx.Rollback()

	var count int64
	err = tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM workflow_leases WHERE status = 'ready' AND next_wake_at <= now() AND task_queue = ANY($1)`,
		pq.Array(s.taskQueues)).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("queue depth: %w", err)
	}
	return count, tx.Commit()
}

// CleanupMemorySamples deletes samples beyond maxSamplesPerDef per def_name.
func (s *PostgresStore) CleanupMemorySamples(ctx context.Context, maxSamplesPerDef int) (int64, error) {
	// ONE transaction for the whole sweep. The list and the deletes were two
	// unrelated connections before cleat#1098; they are now one RLS-scoped
	// transaction, which is also the only way the policy below can apply to
	// both -- cleat.tenant_id is set per transaction, not per connection.
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("cleanup memory samples: begin: %w", err)
	}
	defer tx.Rollback()

	defRows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT def_name FROM workflow_memory_samples WHERE tenant_id = $1`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("cleanup memory samples: list defs: %w", err)
	}

	var defNames []string
	for defRows.Next() {
		var name string
		if err := defRows.Scan(&name); err != nil {
			defRows.Close()
			return 0, fmt.Errorf("cleanup memory samples: scan def: %w", err)
		}
		defNames = append(defNames, name)
	}
	if err := defRows.Err(); err != nil {
		defRows.Close()
		return 0, err
	}
	defRows.Close()

	var totalDeleted int64
	for _, defName := range defNames {
		result, err := tx.ExecContext(ctx, `
			DELETE FROM workflow_memory_samples
			WHERE def_name = $1
			  AND tenant_id = $3
			  AND id NOT IN (
			      SELECT id FROM workflow_memory_samples
			      WHERE def_name = $1
			        AND tenant_id = $3
			      ORDER BY recorded_at DESC
			      LIMIT $2
			  )
		`, defName, maxSamplesPerDef, s.tenantID)
		if err != nil {
			return totalDeleted, fmt.Errorf("cleanup memory samples: delete %s: %w", defName, err)
		}
		n, _ := result.RowsAffected()
		totalDeleted += n
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("cleanup memory samples: commit: %w", err)
	}
	return totalDeleted, nil
}

// DeleteExpiredEvents deletes event history rows for completed/failed workflows
// whose completed_at is older than the cutoff. It uses batching to avoid
// locking the event_history table when there are millions of rows to delete.
// DeleteExpiredEvents runs the --retention-days sweep. It does three things.
//
// THIS COMMENT USED TO SAY THE FIRST LOOP "CANNOT MATCH" FOR 'failed'
// WORKFLOWS, CITING migrations/postgres/049. That was wrong, and it was
// wrong about the CODE PATH, not the SQL: finalize_workflow_status, as
// defined between migrations 075 and 100, genuinely did delete event_history
// unconditionally when called with finalStatus IN ('done','failed'). The
// error was believing the worker calls it that way for 'failed'. It does
// not: cmd/cleat-worker/setup.go's own comment on FinalizeWorkflowSegment's
// one production call site says finalStatus there is "only ever 'done' or
// 'ready' ... never 'failed'". The real 'failed' path is store.FailWorkflow
// (engine/store_lifecycle.go), which deletes no event_history at all --
// confirmed by reading it, and empirically by
// engine/store_admin_rereplay_test.go's
// TestAdminReReplay_ResetsAStoppedWorkflowAndKeepsItsHistory, which fails a
// claimed workflow through store.FailWorkflow and asserts a preserved call
// event survives. Found via cleat#2038, while grounding cleat#1999's TLA+
// model in source.
//
// AS OF MIGRATION 101 (cleat#1973), the 'failed' arm described in the
// paragraph above no longer exists at all -- it was dead code, since nothing
// ever reached it, and was removed rather than left as a landmine one
// call-site change could reactivate. finalize_workflow_status (last defined
// in migrations/postgres/101_the_finalize_procedure_stops_deleting_failed_
// history.sql -- re-derive the highest-numbered CREATE OR REPLACE before
// trusting a migration number, per CLAUDE.md) now accepts only 'done' and
// 'ready', raising "unknown final status" on 'failed' the same as any other
// unrecognized value; validFinalStatus (engine/store_lifecycle.go) was
// updated to match, so FinalizeWorkflowSegment now refuses 'failed' in Go,
// before a transaction ever opens. The conclusion below is unchanged either
// way -- a 'failed' workflow's events were not purged at finalize before
// 101 (nothing called the procedure that way), and are not purged at
// finalize now (the procedure cannot be called that way at all).
//
// So: a 'done' workflow's events ARE purged at finalize (CompleteWorkflow
// calls finalize_workflow_status with finalStatus='done' -- distinct from
// FinalizeWorkflowSegment, and this loop does not see them). A 'failed'
// workflow's events are NOT purged at finalize, and this loop is what
// removes them, --retention-days days later (default 30, on by default).
// The returned count is therefore NOT structurally zero, and an operator
// watching cleat_compaction_events_deleted_total is watching something real
// move whenever a failed workflow ages past the cutoff. cleat#1016's
// original observation about the metric's denominator no longer holds as
// stated; re-derive rather than trusting this paragraph, the same rule that
// caught the previous version of it wrong.
//
// THE FIRST LOOP HAD NO PER-ROW GUARD AGAINST AN UNRESOLVED CALL INTENT,
// AND THAT WAS CLEAT#2038: engine/callintent.go's WriteAheadIntent semantics
// durably record a call before dispatching it, so a crash before the
// response is recorded leaves a "pending" event_history row that replay
// reports as [AMBIGUOUS] rather than silently redispatching. This loop
// deleted that row unconditionally, same as any other, which left
// ReReplay's pending-intent guard (engine/admin_ops.go) unable to tell
// "this call was never attempted" from "this call's outcome was swept
// before it could be recorded" -- both read as empty history, and the
// guard allowed resume either way. cleat#1999's TLA+ model
// (specs/CleatDurableCallIntent.tla) traced this as a real S1 violation.
// The fix is the second loop below: mark, don't just delete.
//
// The second loop sets history_swept_at on every workflow whose
// event_history the first loop deleted, in a separate statement -- the
// same shape the THIRD loop (compaction bookkeeping, below) already is,
// not a new pattern. ReReplay reads this column alongside history: empty
// history AND history_swept_at IS NULL still reads as "never attempted"
// (unchanged); empty history AND history_swept_at IS NOT NULL now reads as
// "swept, cannot tell if a call was left pending" and refuses. This does
// NOT change what --retention-days deletes -- same predicate, same rows --
// it adds bookkeeping alongside the delete.
//
// The third loop clears compaction_state/compaction_step for the same
// workflows (compacted_at too, until cleat#3360 dropped it -- see
// ClearExpiredCompactionState). Those columns are on workflow_instances, which finalize does
// not touch, so this half is live -- and its RowsAffected is deliberately NOT
// added to the return value. Summing them would make the metric count two
// different things in one number: deleted event_history rows and updated
// workflow_instances rows. Reporting that work needs its own counter, which is
// a change to an operator-facing metric rather than an arithmetic fix.
//
// dead_lettered is in none of the three loops, and finalize does not purge it
// either -- those events survive until deleteDeadLetteredWorkflowsBatch removes
// the workflow row and fk_event_history_workflow's ON DELETE CASCADE takes
// them. RetryWorkflow (dead_lettered -> ready) has no equivalent guard to
// history_swept_at at all yet -- tracked separately as cleat#2039, since a
// missing guard and a guard defeated by retention are different defects.
// Source-level; unmeasured.
func (s *PostgresStore) DeleteExpiredEvents(ctx context.Context, olderThan time.Time) (int64, error) {
	var totalDeleted int64
	for {
		tx, err := s.beginTxWithRLS(ctx)
		if err != nil {
			return totalDeleted, fmt.Errorf("delete expired events: begin: %w", err)
		}
		// RETURNING workflow_id, not a separate re-run of the same predicate:
		// ties history_swept_at to the workflows this statement actually
		// removed rows for, and is immune to a concurrent write changing what
		// the predicate matches between two separate statements. A workflow_id
		// can repeat (multiple event_history rows); deduplicated below before
		// the UPDATE.
		rows, err := tx.QueryContext(ctx, `
			DELETE FROM event_history
			WHERE workflow_id IN (
				SELECT id`+pgExpiredEventsWorkflows+`
				LIMIT 10000
			)
			RETURNING workflow_id
		`, olderThan)
		if err != nil {
			_ = tx.Rollback()
			return totalDeleted, fmt.Errorf("delete expired events: %w", err)
		}
		// rowsDeleted counts EVENT ROWS (what totalDeleted and the
		// cleat_compaction_events_deleted_total metric have always counted);
		// swept collects the DISTINCT workflow ids, for the UPDATE below --
		// two different units from one result set, kept separate rather than
		// conflated, the same discipline this function's own doc comment
		// already states for why the compaction loop's RowsAffected is not
		// summed into this return value.
		var rowsDeleted int64
		seen := make(map[string]struct{})
		var swept []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				_ = tx.Rollback()
				return totalDeleted, fmt.Errorf("delete expired events: scan: %w", err)
			}
			rowsDeleted++
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				swept = append(swept, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			_ = tx.Rollback()
			return totalDeleted, fmt.Errorf("delete expired events: rows: %w", err)
		}
		rows.Close()
		if len(swept) > 0 {
			// cleat#2038: mark, don't just delete -- ReReplay's pending-intent
			// guard needs to tell "never attempted" from "swept, outcome
			// unknown" apart, and both currently read as empty history.
			if _, err := tx.ExecContext(ctx, `
				UPDATE workflow_instances
				SET history_swept_at = now()
				WHERE id = ANY($1)
			`, pq.Array(swept)); err != nil {
				_ = tx.Rollback()
				return totalDeleted, fmt.Errorf("delete expired events: mark swept: %w", err)
			}
		}
		if err := tx.Commit(); err != nil {
			return totalDeleted, fmt.Errorf("delete expired events: commit: %w", err)
		}
		totalDeleted += rowsDeleted
		if rowsDeleted == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	return totalDeleted, nil
}

// ClearExpiredCompactionState clears compaction bookkeeping -- compaction_state
// and compaction_step -- on terminal workflows older than the cutoff.
// compacted_at was a third column here until cleat#3360 dropped it from
// workflow_instances: nothing ever read it, on this table or anywhere else.
//
// SPLIT OUT OF DeleteExpiredEvents, and the reason is a metric rather than
// tidiness. It used to be a second loop inside that function whose RowsAffected
// was discarded, so the sweep reported "deleted 0 rows" on runs where it had
// done real work: the first loop rarely matches for a 'done' workflow
// (finalize_workflow_status already purged those events, cleat#1016) while
// this one clears up to 10000 workflow_instances rows a batch.
//
// "RARELY", NOT "NEVER" -- cleat#1016's original wording said "can never
// match" for either terminal status, which was wrong about 'failed'
// (DeleteExpiredEvents's own doc comment above has the full correction,
// cleat#2038/cleat#1973): a 'failed' workflow's event_history is NOT purged
// at finalize, so the first loop is exactly what removes it, --retention-days
// days later. Do not cite this paragraph for what the first loop matches;
// cite that one.
//
// Summing the two into one return was the obvious fix and the wrong one. They
// are different tables, different operations and different units -- deleted
// event_history rows against updated workflow_instances rows -- under a counter
// documented as "expired event history rows deleted". A counter that silently
// changes meaning is worse than one stuck at zero, because the zero is at least
// honest. cleat#1024.
func (s *PostgresStore) ClearExpiredCompactionState(ctx context.Context, olderThan time.Time) (int64, error) {
	var totalCleared int64
	// Batched, so a large backlog does not hold one transaction open.
	for {
		tx, err := s.beginTxWithRLS(ctx)
		if err != nil {
			return totalCleared, fmt.Errorf("delete expired events: begin compaction: %w", err)
		}
		// cleat#3245 B1b: workflow_payloads only. compaction_state is no
		// longer written to workflow_instances, so there is no instance-side
		// copy to clear. Only payload rows are locked here -- the instance read
		// in the predicate takes no lock -- so the lock-ORDER inversion against
		// deleteCompletedWorkflowsBatch (instance row, then the payload row
		// through the ON DELETE CASCADE) that B1a's two-table version had is
		// gone. Two batches over overlapping rows can still deadlock on ROW
		// order, as any two batched writers can; that ends in 40P01, this
		// transaction rolls back, and the sweep tries again next tick.
		res, err := tx.ExecContext(ctx, `
			UPDATE workflow_payloads
			SET compaction_state = NULL, compaction_step = NULL
			WHERE id IN (
				SELECT id`+pgExpiredCompactionState+`
				LIMIT 10000
			)
		`, olderThan)
		if err != nil {
			_ = tx.Rollback()
			break
		}
		n, err := res.RowsAffected()
		if err != nil {
			_ = tx.Rollback()
			break
		}
		if err := tx.Commit(); err != nil {
			break
		}
		totalCleared += n
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return totalCleared, nil
}

// TerminateWorkflow force-terminates a workflow.
// Unlike FailWorkflow, this does not require the worker to own the workflow.
//
// TERMINATE IS ASYNCHRONOUS WHEN THE WORKFLOW OWES CLEANUP (D6, and
// IMPROVEMENT-PLAN 3.75 step 2). A workflow with registered defers does not go
// to 'terminated' here: it goes to 'terminating' carrying the outcome in
// pending_terminal_status, is claimed as a defer segment, runs its cleanup, and
// is finalized by FinalizeDeferPhase. A caller that reads status straight after
// this returns and expects 'terminated' has to poll. See engine/defer_phase.go
// for the mechanism and docs/reference/workflow-lifecycle.md for the whole
// state machine.
//
// A workflow with no defers -- which is every workflow in most deployments --
// still terminates in one step, right here. The two-phase path costs a claim, a
// replay and a WASM instantiation, and buys nothing when there is no body to
// run.
// A terminate that matched no row does NOT cascade, and returns
// ErrWorkflowNotFound rather than nil (3.92).
//
// This used to exec the UPDATE, ignore how many rows it touched, and run
// enforceParentClosePolicy unconditionally afterwards. Once 3.86 put
// `AND tenant_id` on the UPDATE, a cross-tenant terminate stopped matching the
// parent -- and went on to close that parent's CHILDREN anyway, because the
// close-policy statements key on parent_workflow_id. 3.92 scoped those too;
// this is the root the predicates were the symptom-level twin of, and
// adminForceResolve has always done it this way: check RowsAffected, return
// not-found, never reach the cascade.
//
// ErrWorkflowNotFound deliberately does not distinguish "no such workflow" from
// "another tenant's" -- see its doc comment. That is the same boundary 3.101
// draws at the HTTP layer, and it is why this returns one error rather than two.
//
// SUPERSEDED 2026-09-22 (cleat#1975, D3): this used to say an already-terminated
// workflow "still matches" and terminate "stays idempotent". It no longer does.
// preemptivelySettle now refuses with ErrAdminStateConflict on a settled
// workflow -- 'terminated' included -- and the double-terminate case is a 409,
// not a silent no-op. The one carve-out is dead_lettered -> terminated, which
// is what the dead-letter queue's own terminate route exists to do.
// TerminateWorkflow force-terminates a workflow, recording 'terminated'.
func (s *PostgresStore) TerminateWorkflow(ctx context.Context, workflowID, reason string) error {
	return s.preemptivelySettle(ctx, workflowID, reason, statusTerminated)
}

// CancelWorkflow stops a workflow pre-emptively and records 'cancelled' -- a
// terminal status of its own, distinct from the 'done' a cooperatively
// cancelled run used to report. cleat#1153.
//
// NOT RequestCancellation, which is the cooperative verb: it sets a flag and
// leaves both stopping and reporting to the workflow, so a run that honoured a
// cancellation and one that simply finished were indistinguishable from
// outside. This one does not ask.
//
// IT SHARES TerminateWorkflow'S BODY DELIBERATELY, because the hard part is not
// the status value -- it is the two-phase transition that lets a workflow owing
// defers run them before it becomes terminal. Writing that a second time would
// be writing the cleat#1114 fix a second time, in three dialects, and getting
// one of the six wrong is the likely outcome rather than the unlucky one.
func (s *PostgresStore) CancelWorkflow(ctx context.Context, workflowID, reason string) error {
	return s.preemptivelySettle(ctx, workflowID, reason, statusCancelled)
}

// pgRunStateUnderLock reads a run's status and its defer-phase inputs, for a
// caller that has ALREADY locked the run's workflow_leases row in tx (the
// instance row until cleat#3245 B3c).
//
// It is a separate statement on purpose (cleat-review on #3399). Under READ
// COMMITTED, one `SELECT ... FOR UPDATE OF w` that waits on w's lock re-checks
// only w's NEW version after the wait (EvalPlanQual). A joined
// workflow_leases row and every subquery keep the statement's original
// snapshot, so a status read there could predate a writer that committed while
// the lock was awaited -- measured by
// TestALockedStatusReadSeesAWriterThatCommittedWhileItWaited. A new statement
// takes a new snapshot, which sees that writer. And with the lease row held,
// no later writer can change its status before this transaction commits,
// because every writer of status updates the lease row.
//
// The two EXISTS reads gain the same freshness. They were snapshot-stale in the
// single locking statement before status moved too.
func pgRunStateUnderLock(ctx context.Context, tx *sql.Tx, workflowID string) (status string, hasDefers, compacted bool, err error) {
	err = tx.QueryRowContext(ctx, `
		SELECT l.status,
		       EXISTS(SELECT 1 FROM event_history e
		              WHERE e.workflow_id = l.id AND e.event_type = 'defer'),
		       EXISTS(SELECT 1 FROM workflow_payloads p
		              WHERE p.id = l.id AND p.compaction_state IS NOT NULL)
		FROM workflow_leases l
		WHERE l.id = $1
	`, workflowID).Scan(&status, &hasDefers, &compacted)
	return status, hasDefers, compacted, err
}

// pgRefuseIfDeferPhase is the guarded cancel's run-row predicate (cleat#3552 S5c-1): ErrDeferPhaseInProgress when the run's pending_terminal_status is set, nil when it is not. The caller
// holds the run's workflow_leases row in tx, and this is its own statement so it reads what a writer that committed while the lock was awaited left (see pgRunStateUnderLock). The
// marker is set for a `terminating` run and for a defer segment a worker has claimed, which reads `running`; FinalizeDeferPhase clears it.
func pgRefuseIfDeferPhase(ctx context.Context, tx *sql.Tx, workflowID, verb string) error {
	var pending sql.NullString
	switch err := tx.QueryRowContext(ctx, `SELECT pending_terminal_status FROM workflow_leases WHERE id = $1`, workflowID).Scan(&pending); {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		return ErrWorkflowNotFound
	default:
		return fmt.Errorf("%s workflow: read the defer-phase marker: %w", verb, err)
	}
	if pending.Valid {
		return ErrDeferPhaseInProgress
	}
	return nil
}

// preemptivelySettle is the shared body: mark-then-finalize when the workflow
// owes a defer phase, one terminal write when it does not.
//
// finalStatus is the outcome to record, and it flows to
// pending_terminal_status unchanged in the two-phase case -- FinalizeDeferPhase
// applies it with `SET status = pending_terminal_status`, verbatim and without
// validating it against any list, on all three dialects. That is why adding an
// outcome here needs no change there.
func (s *PostgresStore) preemptivelySettle(ctx context.Context, workflowID, reason, finalStatus string) error {
	return s.preemptivelySettleTo(ctx, workflowID, reason, finalStatus, nil, false, 0)
}

// preemptivelySettleTo is preemptivelySettle that also says which run it acted on, through settled when it is not nil. A cancel or a terminate addressed to a run that has
// continued as new acts on the END of its chain (cleat#4340): the chain is walked under the lease lock the verb needs anyway, see lockChainEnd.
//
// guarded adds the refusals of `cancel-guarded` (cleat#3552 S5c-1, S5e-3), and only then. The FIRST statement is admin.lock_tenant_incarnation(), which takes the tenant row's lock and
// names its incarnation: no row, or an incarnation other than `incarnation` (the one the request authenticated as), is ErrIncarnationMoved before any run row is touched. The tenant
// is then read under that lock, so a suspended or dropped tenant gets ErrTenantSuspended, and a run whose pending_terminal_status is set gets ErrDeferPhaseInProgress once its row
// is locked. Lock order is the tenant row, then run rows. Every unguarded caller passes false and 0, and its statements are exactly what they were.
func (s *PostgresStore) preemptivelySettleTo(ctx context.Context, workflowID, reason, finalStatus string, settled *string, guarded bool, incarnation int64) error {
	// The end of the chain as an UNLOCKED read finds it, taken before the transaction so the second connection it needs is not held while this call holds one. It is only where
	// the locked walk starts: every run on it is checked again under its lock.
	hint, err := latestRunInChain(ctx, workflowID, s.successorOfRun)
	if err != nil {
		return fmt.Errorf("%s workflow: resolve the chain: %w", finalStatus, err)
	}
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("%s workflow: begin: %w", finalStatus, err)
	}
	defer tx.Rollback()

	if guarded {
		if err := pgGuardTenant(ctx, tx, s.tenantID, incarnation); err != nil {
			return fmt.Errorf("%s workflow: %w", finalStatus, err)
		}
	}

	// Does this workflow owe a defer phase? See deferPhaseOwed for why a
	// compacted workflow answers yes on a weaker basis than an uncompacted
	// one. FOR UPDATE holds the lease row for the UPDATE that follows, so the
	// status this reads is the status that gets marked -- read AFTER the lock,
	// in its own statement; see pgRunStateUnderLock for why. Since cleat#3245
	// B3c this locks the lease row, not the instance row: every write below
	// lands on workflow_leases or workflow_payloads.
	addressed := workflowID
	workflowID, err = s.lockChainEndTx(ctx, tx, addressed, hint)
	if err != nil {
		return fmt.Errorf("%s workflow: lock: %w", finalStatus, err)
	}
	if settled != nil {
		*settled = workflowID
	}
	curStatus, hasDefers, compacted, err := pgRunStateUnderLock(ctx, tx, workflowID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrWorkflowNotFound
	}
	if err != nil {
		return fmt.Errorf("%s workflow: read: %w", finalStatus, err)
	}

	// cleat#1975 (D3): settled is final. The one documented exception is the
	// dead-letter queue's own terminate route, which is this exact call --
	// handleDeadLetterTerminate is the only HTTP path to TerminateWorkflow --
	// taking a dead_lettered run off the queue. Every other settled status,
	// and every path through CancelWorkflow (finalStatus is never
	// statusTerminated there), is refused.
	if isSettledStatus(curStatus) && !(finalStatus == statusTerminated && curStatus == statusDeadLettered) {
		return settledRefusal(addressed, workflowID, curStatus, finalStatus)
	}
	if guarded {
		if err := pgRefuseIfDeferPhase(ctx, tx, workflowID, finalStatus); err != nil {
			return err
		}
	}

	if deferPhaseOwed(curStatus, hasDefers, compacted) {
		// Phase 1 of the two-phase transition: mark, do not finalize.
		//
		// next_wake_at is pulled to now() because the claim filters on it,
		// and a workflow terminated while sleeping on a timer has one set
		// well into the future -- so without this the defer phase would not
		// be dispatched until the sleep it will never take was due.
		//
		// generation is still bumped, and assigned_to still cleared, for the
		// same reason the one-phase transition did it: whatever worker held
		// this workflow is fenced out, and its own finalize now loses.
		// No fence: this path is protected by the FOR UPDATE row lock and
		// the isSettledStatus check already done, not by a generation match.
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflow_leases
			SET status = $2,
			    pending_terminal_status = $4,
			    defer_phase_deadline = now() + ($3 * interval '1 second'),
			    next_wake_at = now(),
			    assigned_to = NULL,
			    generation = generation + 1
			WHERE id = $1
		`, workflowID, statusTerminating, int(deferPhaseTimeout.Seconds()), finalStatus); err != nil {
			return fmt.Errorf("%s workflow: mark defer phase: %w", finalStatus, err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflow_payloads SET error_msg = $2 WHERE id = $1
		`, workflowID, reason); err != nil {
			return fmt.Errorf("%s workflow: payload: %w", finalStatus, err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("%s workflow commit: %w", finalStatus, err)
		}
		// No releaseWorkflowResources and no enforceParentClosePolicy here.
		// Both belong to the terminal transition, and this workflow is not
		// terminal yet -- FinalizeDeferPhase (or ExpireDeferPhases) runs
		// them once the outcome is actually applied. Releasing here is the
		// defect this whole mechanism exists to fix: the host would drop the
		// concurrency keys before the defer that releases them ever ran.
		return nil
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases
		SET status = $2, completed_by = assigned_to, assigned_to = NULL, generation = generation + 1,
		    pending_terminal_status = NULL, defer_phase_deadline = NULL
		WHERE id = $1
	`, workflowID, finalStatus)
	if err != nil {
		return fmt.Errorf("%s workflow: %w", finalStatus, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s workflow: rows affected: %w", finalStatus, err)
	}
	if n == 0 {
		return ErrWorkflowNotFound
	}
	// READ: completed_at is defined in migrations/postgres/001_schema.sql.
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_payloads SET error_msg = $2, completed_at = now() WHERE id = $1
	`, workflowID, reason); err != nil {
		return fmt.Errorf("%s workflow: payload: %w", finalStatus, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s workflow commit: %w", finalStatus, err)
	}
	releaseWorkflowResources(s.log(), s, workflowID)
	// IMPROVEMENT-PLAN 3.79. Terminate is a terminal transition, and the close
	// policy is what stops a closed parent leaving orphans behind. Every other
	// terminal path enforces it -- FinalizeWorkflowSegment for done/failed, and
	// adminForceResolve, which is an operator verb on an unclaimed workflow
	// exactly like this one. This path did not, so terminating a parent left
	// its TERMINATE children running while force-completing the same parent
	// failed them, with nothing recording why the two differed.
	s.enforceParentClosePolicy(context.Background(), workflowID, parentOutcomeMessage(finalStatus))
	return nil
}

// DeleteDeadLetteredWorkflows permanently deletes dead-lettered workflow instances
// whose completed_at is older than the cutoff.
//
// Two bugs were found and fixed here together (both discovered verifying
// Stream I / Finding S3's tenant-deletion work, which shares this function's
// FK-graph question):
//
//  1. The previous version ran its DELETE on s.db directly -- the plain
//     pool, with no RLS context set. workflow_instances carries
//     `FORCE ROW LEVEL SECURITY` with a fail-closed policy
//     (cleat.assert_tenant_set()), so under a real RLS-enforcing connection
//     (any role that is not a superuser and does not own the table -- e.g.
//     cleat_app in production) that statement does not silently do nothing:
//     it raises "cleat.tenant_id is not set" and the whole call errors.
//     Verified directly against a real cleat_rls_test_role connection: the
//     old query, run as that role with the tenant_id predicate satisfied but
//     no set_config call preceding it, fails with exactly that error. Fixed
//     by running inside beginTxWithRLS, which calls setRLSOnTx before any
//     query -- the same pattern every other tenant-scoped method here uses.
//  2. The doc comment claimed child rows -- "event_history, signals,
//     promises, concurrency_keys, update_requests" -- are "automatically
//     deleted via ON DELETE CASCADE". True for four of the five, but
//     migrations/postgres/003_procedures.sql deliberately DROPs the FK from
//     event_history to workflow_instances ("no longer needed; events are
//     deleted on terminal") because finalize_workflow_status() deletes a
//     workflow's events itself when it reaches 'done'. (At the time 003
//     shipped this ran for 'failed' too, in principle -- the procedure had a
//     'failed' arm that did the same DELETE. It was dead code even then,
//     since nothing ever called the procedure with finalStatus='failed'
//     (see DeleteExpiredEvents's doc comment above), and migration 101
//     removed it, cleat#1973. So this has always meant 'done' alone in
//     practice; it is now true of the SQL as well.)
//     MoveToDeadLetterQueue does not call finalize_workflow_status -- it
//     does a plain UPDATE ... SET status = 'dead_lettered' -- so a
//     dead-lettered workflow's event_history rows are never deleted there
//     either. Verified directly: seeding a dead_lettered workflow with one
//     event_history row and running the old DELETE FROM workflow_instances
//     query left that event_history row in place, orphaned (no
//     workflow_instances row it can still join to) and undeletable by any
//     later call to this function, since it only ever looks at
//     workflow_instances.status. Fixed by deleting event_history explicitly,
//     by the same batch of IDs, in the same transaction.
func (s *PostgresStore) DeleteDeadLetteredWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	var totalDeleted int64
	for {
		n, err := s.deleteDeadLetteredWorkflowsBatch(ctx, olderThan)
		if err != nil {
			return totalDeleted, err
		}
		totalDeleted += n
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return totalDeleted, nil
}

// deleteDeadLetteredWorkflowsBatch deletes up to 10000 dead-lettered
// workflow instances (and their orphan-prone event_history rows) in a
// single RLS-scoped transaction, returning how many workflow_instances rows
// were removed.
func (s *PostgresStore) deleteDeadLetteredWorkflowsBatch(ctx context.Context, olderThan time.Time) (int64, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete dead-lettered workflows: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT id`+pgDeadLetteredWorkflows+`
		  AND tenant_id = $2
		ORDER BY id
		LIMIT 10000
	`, olderThan, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("delete dead-lettered workflows: select batch: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("delete dead-lettered workflows: scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("delete dead-lettered workflows: rows: %w", err)
	}
	rows.Close()

	if len(ids) == 0 {
		return 0, tx.Commit()
	}

	// event_history has no FK to workflow_instances (see the doc comment
	// above) -- must be deleted explicitly or these rows are orphaned the
	// moment the workflow_instances row below is gone.
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_history WHERE workflow_id = ANY($1)`, pq.Array(ids)); err != nil {
		return 0, fmt.Errorf("delete dead-lettered workflows: delete event_history: %w", err)
	}

	// idempotency_keys is the same shape as event_history: no FK, so nothing
	// removes it when the instance goes. cleat#1255 fixed this in the completed
	// sweep and left the dead-letter sweep -- which deletes event_history here
	// for exactly the same stated reason -- untouched (cleat#1324).
	//
	// The dead-letter case is the worse of the two. A key that outlives its run
	// answers every retry `already_started` with a workflow_id that 404s, and a
	// dead-lettered run is precisely the one a caller has reason to retry: the
	// work did not happen. There is no request that gets it done under that
	// token for as long as the row lives.
	if _, err := tx.ExecContext(ctx, `DELETE FROM idempotency_keys WHERE workflow_id = ANY($1)`, pq.Array(ids)); err != nil {
		return 0, fmt.Errorf("delete dead-lettered workflows: delete idempotency_keys: %w", err)
	}

	result, err := tx.ExecContext(ctx, `DELETE FROM workflow_instances WHERE id = ANY($1)`, pq.Array(ids))
	if err != nil {
		return 0, fmt.Errorf("delete dead-lettered workflows: delete instances: %w", err)
	}
	n, _ := result.RowsAffected()
	return n, tx.Commit()
}

// DeleteCompletedWorkflows permanently deletes workflow_instances rows in a
// terminal, no-further-action status ('done', 'failed', 'terminated') whose
// completed_at is older than the cutoff. See the interface doc
// (store_interface.go) for why 'dead_lettered' is deliberately excluded --
// it has its own lifecycle and its own deletion path.
//
// This is Finding S2: DeleteExpiredEvents deletes event_history for
// 'done'/'failed' workflows but never touches the workflow_instances row
// itself, so that table was unbounded by anything but lifetime workflow
// count. This is the method that actually reclaims it.
//
// Follows deleteDeadLetteredWorkflowsBatch's pattern exactly, including the
// same FK-graph fix: event_history has no FK back to workflow_instances on
// PostgreSQL (dropped deliberately by migrations/postgres/003_procedures.sql
// because finalize_workflow_status deletes a 'done' workflow's events itself
// -- see deleteDeadLetteredWorkflowsBatch's own doc comment, above, for why
// this no longer says 'done'/'failed': migration 101 removed the
// procedure's dead 'failed' arm, cleat#1973) so it must be deleted
// explicitly here rather than assumed to cascade. That assumption is also
// wrong for 'terminated' workflows on
// this dialect specifically: TerminateWorkflow does not call
// finalize_workflow_status, so a force-terminated workflow's events are
// never deleted by any other path either.
func (s *PostgresStore) DeleteCompletedWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	var totalDeleted int64
	for {
		n, err := s.deleteCompletedWorkflowsBatch(ctx, olderThan)
		if err != nil {
			return totalDeleted, err
		}
		totalDeleted += n
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return totalDeleted, nil
}

// deleteCompletedWorkflowsBatch deletes up to 10000 terminal workflow
// instances (and their orphan-prone event_history rows) in a single
// RLS-scoped transaction, returning how many workflow_instances rows were
// removed.
func (s *PostgresStore) deleteCompletedWorkflowsBatch(ctx context.Context, olderThan time.Time) (int64, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete completed workflows: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT id`+pgCompletedWorkflows+`
		  AND tenant_id = $2
		ORDER BY id
		LIMIT 10000
	`, olderThan, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("delete completed workflows: select batch: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("delete completed workflows: scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("delete completed workflows: rows: %w", err)
	}
	rows.Close()

	if len(ids) == 0 {
		return 0, tx.Commit()
	}

	// event_history has no FK to workflow_instances on this dialect (see the
	// doc comment above) -- must be deleted explicitly or these rows are
	// orphaned the moment the workflow_instances row below is gone.
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_history WHERE workflow_id = ANY($1)`, pq.Array(ids)); err != nil {
		return 0, fmt.Errorf("delete completed workflows: delete event_history: %w", err)
	}

	// idempotency_keys is the same shape as event_history: no FK, so nothing
	// removes it when the instance goes (cleat#1255). Leaving it behind is
	// worse than a leaked row -- the key still resolves, so a retry is answered
	// `already_started` with a workflow_id that 404s on every read path, and a
	// client that did not hear the first response is told its work is already
	// running when the run no longer exists. Deleting the key means the retry
	// starts a NEW run, which is the right answer once the run it named has
	// been swept.
	//
	// Not an FK: a start that is rejected records a key with an error_msg and
	// no surviving instance, so the column cannot carry a referential
	// constraint without inventing a row for those.
	if _, err := tx.ExecContext(ctx, `DELETE FROM idempotency_keys WHERE workflow_id = ANY($1)`, pq.Array(ids)); err != nil {
		return 0, fmt.Errorf("delete completed workflows: delete idempotency_keys: %w", err)
	}

	result, err := tx.ExecContext(ctx, `DELETE FROM workflow_instances WHERE id = ANY($1)`, pq.Array(ids))
	if err != nil {
		return 0, fmt.Errorf("delete completed workflows: delete instances: %w", err)
	}
	n, _ := result.RowsAffected()
	return n, tx.Commit()
}

// Payload encodings recorded in event_history.payload_encoding.
//
// The column is NULLABLE and NULL is a real state, not a missing value: it
// means the row predates cleat#1319 and its encoding is genuinely unknown, so
// the read falls back to guessing. 1 and 0 are answers; NULL is the absence of
// one, and the difference is the whole point of the column.
const (
	payloadEncodingPlaintext int16 = 0
	payloadEncodingBase64    int16 = 1
)

// decodePayload turns a stored request/response back into its original bytes,
// using the recorded encoding rather than inferring one.
//
// cleat#1319: inference does not work, and the reason is not a bug in
// tryDecodeBase64 -- it is that the question has no answer from the value
// alone. base64.StdEncoding accepts any string whose length is a multiple of 4
// and whose bytes are all in [A-Za-z0-9+/] with valid padding, so EVERY
// four-character alphanumeric string decodes:
//
//	"test" -> "µë-"   "user" -> "ºÇ«"   "true" -> "¶»"
//	"abcd" -> "i·"   "1234" -> "×mø"      "null" -> "ée"
//
// Six of nine ordinary short values, and it is a structural property rather
// than a sample: the rule generates the set.
//
// A `b64:` prefix on the value was considered and rejected. It does not remove
// the ambiguity, it relocates it -- "does this legacy value happen to start
// with b64:" is a rarer guess, still a guess, and still silently wrong when it
// lands. It also costs 8 bytes per row on PostgreSQL and MySQL and 16 on SQL
// Server, where these columns are UTF-16, against 0-1 byte for a nullable
// column that sits in a null bitmap the row already has.
func decodePayload(stored string, encoding sql.NullInt16) string {
	if stored == "" {
		return stored
	}
	if encoding.Valid {
		switch encoding.Int16 {
		case payloadEncodingBase64:
			decoded, err := base64.StdEncoding.DecodeString(stored)
			if err != nil {
				// Recorded as base64 and not decodable: the row is damaged
				// rather than ambiguous. Returning it raw is the same
				// best-effort the fallback gives and keeps a bad row readable.
				return stored
			}
			return string(decoded)
		case payloadEncodingPlaintext:
			return stored
		}
	}
	// NULL, or a value this build does not know: the row predates the column,
	// so this is the historical guess and it is wrong for the values above.
	// It cannot be improved -- the information was never written down.
	return tryDecodeBase64(stored)
}

// tryDecodeBase64 attempts to base64-decode s. If decoding fails (e.g. the
// value is a legacy plaintext that was never encoded), it returns s as-is.
//
// ONLY FOR ROWS WITH payload_encoding NULL. New code should call decodePayload,
// which consults the recorded encoding; this is the guess it falls back to for
// rows written before cleat#1319 added the column, and it is wrong for any
// legacy plaintext that happens to be valid base64.
func tryDecodeBase64(s string) string {
	if s == "" {
		return s
	}
	decoded, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return s // not base64-encoded, return raw string
	}
	return string(decoded)
}

// tryEncodeBase64 is a symmetric counterpart to tryDecodeBase64.  It encodes
// s as base64 so that values read back through tryDecodeBase64 are restored
// correctly.  Call sites that previously stored plain text can switch to this
// function: the old (un-encoded) values are still handled by tryDecodeBase64's
// fallback, and new values are properly round-tripped.
func tryEncodeBase64(s string) string {
	if s == "" {
		return s
	}
	return base64.StdEncoding.EncodeToString([]byte(s))
}

// PostgresStoreFactory implements StoreFactory for PostgreSQL.
type PostgresStoreFactory struct {
	db                *sql.DB
	schemaName        string
	idempotencyKeyTTL time.Duration
	notifyChannel     string // PostgreSQL NOTIFY channel; empty = disabled

	// dsn is set only by WithDSN, and only OpenIsolatedStore reads it: db
	// above is an already-open pool with no DSN of its own to hand back, and
	// every other caller shares that one pool rather than opening a second.
	dsn string

	encryption               *PayloadEncryption
	encryptSensitivePayloads bool
	metrics                  *prometheus.Metrics
	syncCommitOff            bool

	// schemaReady is set once OpenStore has confirmed the schema exists. See
	// there for why it is a latch rather than a per-call statement.
	schemaReady atomic.Bool

	logger *slog.Logger
}

// WithSyncCommitOff sets synchronous_commit = off for finalize transactions.
func (f *PostgresStoreFactory) WithSyncCommitOff(v bool) *PostgresStoreFactory {
	f.syncCommitOff = v
	return f
}

// WithDSN records the DSN OpenIsolatedStore should open a fresh pool
// against. Optional: nothing else on this factory needs it, since every
// other store shares f.db.
func (f *PostgresStoreFactory) WithDSN(dsn string) *PostgresStoreFactory {
	f.dsn = dsn
	return f
}

// NewPostgresStoreFactory creates a PostgresStoreFactory.
// The db connection must already be open. schemaName is the PostgreSQL
// schema for cleat tables (defaults to "public").
func NewPostgresStoreFactory(db *sql.DB, schemaName string, idempotencyKeyTTL ...time.Duration) *PostgresStoreFactory {
	if schemaName == "" {
		schemaName = "public"
	}
	ttl := 720 * time.Hour
	if len(idempotencyKeyTTL) > 0 {
		ttl = idempotencyKeyTTL[0]
	}
	return &PostgresStoreFactory{
		db:                db,
		schemaName:        schemaName,
		idempotencyKeyTTL: ttl,
	}
}

// WithEncryption sets encryption at rest on the factory. When enabled,
// sensitive payload fields are encrypted before being written to the database.
func (f *PostgresStoreFactory) WithEncryption(enc *PayloadEncryption, enabled bool) *PostgresStoreFactory {
	f.encryption = enc
	f.encryptSensitivePayloads = enabled
	return f
}

// WithNotifyChannel sets the PostgreSQL NOTIFY channel for dispatch wake-up.
// When non-empty, OpenStore configures the returned PostgresStore to send
// pg_notify on dispatchable state changes.
func (f *PostgresStoreFactory) WithNotifyChannel(channel string) *PostgresStoreFactory {
	f.notifyChannel = channel
	return f
}

// WithMetrics sets the metrics instance on the factory. Stores created by
// OpenStore will inherit it.
func (f *PostgresStoreFactory) WithMetrics(m *prometheus.Metrics) *PostgresStoreFactory {
	f.metrics = m
	return f
}

// WithLogger sets the structured logger on the factory. Stores created by
// OpenStore will inherit it.
func (f *PostgresStoreFactory) WithLogger(l *slog.Logger) *PostgresStoreFactory {
	f.logger = l
	return f
}

// OpenStore creates a PostgresStore scoped to the given tenant and task queues.
//
// This is a struct allocation and nothing more -- every tenant shares the one
// *sql.DB -- which is what lets cmd/cleat-worker resolve a store per workflow
// rather than caching one per tenant forever. The returned closer is a no-op
// for the same reason: there is no per-tenant pool here to lease. See
// engine.TenantPoolReaper.
func (f *PostgresStoreFactory) OpenStore(ctx context.Context, tenantID string, taskQueues ...string) (WorkflowStore, io.Closer, error) {
	// Ensure the schema exists.
	//
	// ONCE PER FACTORY, NOT ONCE PER CALL. A schema does not stop existing, so
	// re-issuing CREATE SCHEMA IF NOT EXISTS buys nothing and costs a round
	// trip -- which did not matter while the worker opened a store once per
	// tenant and cached it, and does as soon as it opens one per workflow.
	// Nothing outside this factory drops the schema; a deployment that did
	// would need a restart for far more than this.
	if f.schemaName != "" && f.schemaName != "public" {
		if !f.schemaReady.Load() {
			if _, err := f.db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS `+pq.QuoteIdentifier(f.schemaName)); err != nil {
				return nil, nil, fmt.Errorf("create schema %s: %w", f.schemaName, err)
			}
			// LATCHED ON SUCCESS ONLY, not with sync.Once. A Once would record
			// a transient failure -- a connection blip during startup -- as
			// the permanent answer and refuse every later OpenStore with it.
			// Two callers racing here both issue an idempotent statement,
			// which is the cheaper of the two mistakes by a wide margin.
			f.schemaReady.Store(true)
		}
	}
	store := NewPostgresStore(f.db, taskQueues...)
	store.tenantID = tenantID
	if f.encryption != nil && f.encryptSensitivePayloads {
		store = store.WithEncryption(f.encryption, true)
	}
	store = store.WithIdempotencyKeyTTL(f.idempotencyKeyTTL)
	store = store.WithLogger(f.logger)
	if f.notifyChannel != "" {
		store = store.WithNotifyChannel(f.notifyChannel)
	}
	if f.metrics != nil {
		store.Metrics = f.metrics
	}
	store.syncCommitOff = f.syncCommitOff
	return store, nopCloser{}, nil
}

// OpenIsolatedStore is OpenStore's shape, on a pool of its own -- for a
// caller (cleat#2009's heartbeat pool) that wants to guarantee its writes
// cannot queue behind execution traffic on f.db. Every tenant already shares
// f.db (RLS via cleat.tenant_id, not a physical database), so "isolated"
// here means only "its own connections", not a different database -- unlike
// OpenIsolatedStore on the MySQL and MSSQL factories, which also carry
// per-tenant/per-connection scoping this dialect does not need.
//
// Requires WithDSN to have been called; a factory built without one refuses
// rather than silently falling back to f.db, which would defeat the whole
// point of a caller asking for isolation.
func (f *PostgresStoreFactory) OpenIsolatedStore(ctx context.Context, tenantID string, maxConns int, taskQueues ...string) (WorkflowStore, io.Closer, error) {
	if f.dsn == "" {
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: WithDSN was never called on this factory", tenantID)
	}
	isolatedDB, err := sql.Open("postgres", f.dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: %w", tenantID, err)
	}
	isolatedDB.SetMaxOpenConns(maxConns)
	isolatedDB.SetMaxIdleConns(maxConns)
	isolatedDB.SetConnMaxLifetime(5 * time.Minute)
	if err := isolatedDB.PingContext(ctx); err != nil {
		isolatedDB.Close()
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: ping: %w", tenantID, err)
	}

	store := NewPostgresStore(isolatedDB, taskQueues...)
	store.tenantID = tenantID
	// cleat#2200. Matching OpenStore's own options in the same order: nothing
	// today calls this for a write (HeartbeatBatchFenced writes no payloads
	// and sends no NOTIFY), but the doc comment above has called this
	// "OpenStore's shape" since it was written, and a later caller that
	// reused this exported, general-purpose factory method for writes would
	// otherwise store plaintext payloads on a deployment running with
	// --encrypt-sensitive-payloads, silently.
	if f.encryption != nil && f.encryptSensitivePayloads {
		store = store.WithEncryption(f.encryption, true)
	}
	store = store.WithIdempotencyKeyTTL(f.idempotencyKeyTTL)
	store = store.WithLogger(f.logger)
	if f.notifyChannel != "" {
		store = store.WithNotifyChannel(f.notifyChannel)
	}
	if f.metrics != nil {
		store.Metrics = f.metrics
	}
	store.syncCommitOff = f.syncCommitOff
	return store, isolatedDB, nil
}

// DriverName returns "postgres".
func (f *PostgresStoreFactory) DriverName() string { return "postgres" }

// Dialect returns DialectPostgres.
func (f *PostgresStoreFactory) Dialect() Dialect { return DialectPostgres }

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

// ClaimDueSchedule advances a schedule's next_run_at, but only if it still
// holds expectedNextRun. See the interface doc for why this is a CAS.
func (s *PostgresStore) ClaimDueSchedule(ctx context.Context, name string, expectedNextRun, newNextRun time.Time, runID string) (bool, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return false, fmt.Errorf("claim due schedule: begin: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_schedules
		SET next_run_at = $2, last_run_at = now(),
		    last_run_id = CASE WHEN $5 = '' THEN last_run_id ELSE $5 END
		WHERE name = $1 AND tenant_id = $4 AND next_run_at = $3
	`, name, newNextRun, expectedNextRun, s.tenantID, runID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n == 1, nil
}

// lockChainEndTx locks the lease of the END of addressed's continue-as-new chain in tx and returns its id, walking from hint (cleat#4340). A run the caller's tenant does not have
// is returned as it was given, and the caller's own read of it reports it as not found.
func (s *PostgresStore) lockChainEndTx(ctx context.Context, tx *sql.Tx, addressed, hint string) (string, error) {
	return lockChainEnd(addressed, hint,
		func(run string) (string, bool, error) {
			var status string
			switch err := tx.QueryRowContext(ctx, `SELECT status FROM workflow_leases WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, run, s.tenantID).Scan(&status); {
			case errors.Is(err, sql.ErrNoRows):
				return "", false, nil
			case err != nil:
				return "", false, err
			}
			return status, true, nil
		},
		func(run string) (string, error) {
			return successorScan(tx.QueryRowContext(ctx, `SELECT id FROM workflow_leases WHERE continued_from = $1 AND tenant_id = $2`, run, s.tenantID))
		})
}

// CancelWorkflowReceipt, TerminateWorkflowReceipt and RequestCancellationReceipt implement SettleReceiptStore: the same verbs, saying which run they acted on (cleat#4340).
func (s *PostgresStore) CancelWorkflowReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	var acted string
	err := s.preemptivelySettleTo(ctx, workflowID, reason, statusCancelled, &acted, false, 0)
	return settleReceiptFor(workflowID, acted), err
}

func (s *PostgresStore) TerminateWorkflowReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	var acted string
	err := s.preemptivelySettleTo(ctx, workflowID, reason, statusTerminated, &acted, false, 0)
	return settleReceiptFor(workflowID, acted), err
}

// CancelWorkflowGuardedReceipt is CancelWorkflowReceipt under the guard of `cancel-guarded`: ErrIncarnationMoved when the tenant row is not the one `incarnation` names (S5e-3),
// ErrTenantSuspended for a suspended tenant, ErrDeferPhaseInProgress for a run whose pending_terminal_status is set, otherwise exactly the unguarded cancel (cleat#3552 S5c-1).
func (s *PostgresStore) CancelWorkflowGuardedReceipt(ctx context.Context, workflowID, reason string, incarnation int64) (SettleReceipt, error) {
	var acted string
	err := s.preemptivelySettleTo(ctx, workflowID, reason, statusCancelled, &acted, true, incarnation)
	return settleReceiptFor(workflowID, acted), err
}
