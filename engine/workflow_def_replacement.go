package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/cleat-team/cleat/wasm"
	"github.com/lib/pq"
)

// A deploy must not replace the WASM of a version that has open runs (cleat#3497).
//
// WHY. A run replays its recorded history under whatever bytes the definition
// holds when a worker claims it. `cleat build` stamps version 1 unless told
// otherwise and `cleat deploy` honours the stamp, so the default build-and-deploy
// loop upserted new bytes onto v1 while earlier runs of v1 were still open. A
// change that alters the command sequence makes each of those runs diverge: a loud
// non-determinism error at best, a silent wrong path at worst. The comment on the
// deploy code called a same-version redeploy idempotent, and that holds only when
// the bytes are identical, which nothing checked.
//
// THE RULE, one piece of code per dialect and the same text in each:
//
//	a row exists for (tenant, name, version), AND the new bytes differ from its
//	bytes, AND at least one run of that version is not settled   =>  refuse.
//
// Identical bytes stay an idempotent upsert, which is what lets a retried deploy
// and a metadata-only redeploy (exposure, validation) keep working. Different bytes
// with every run settled, or with no run at all, are allowed: nothing is replaying.
// WorkflowDef.ReplaceUnderOpenRuns is the deliberate hot-fix.
//
// "NOT SETTLED" is the canonical settled list (engine/status_vocabulary.go), so a
// run in 'terminating' counts as open. That is not the question CountActiveInstances
// asks: it names only 'ready' and 'running'.
//
// THE COMPARISON HAPPENS IN THE DATABASE and the existing row is read FOR UPDATE.
// The bytes can be ~19MB for a Python component, so the row is not transferred to be
// compared, and the lock makes two concurrent deploys of one version serialise: the
// second compares against what the first wrote.
//
// A run that starts between this check and the write is not a case the rule can
// cover or needs to: it has no history yet, so nothing of it can diverge.
//
// cleat#4545 REFINES THAT REFUSAL WITHOUT REMOVING IT. componentize-py is not
// byte-reproducible, so a Python rebuild of unchanged source produces different
// bytes and used to be refused like any other replacement. `cleat build --target
// python` now stamps a source_digest into cleat.metadata, and when the incoming and
// the deployed bytes carry the SAME non-empty digest the check returns
// *WorkflowDefUnchangedError instead -- a SUCCESS signal meaning "the source is the
// same, keep the deployed bytes". A different digest, or a digest missing on either
// side (every pre-#4545 build, every non-Python target), refuses exactly as before.
//
// That comparison needs the STORED bytes, which this file otherwise deliberately
// never transfers (above). It is one ~19MB read, inside the deploy transaction, and
// ONLY on the path that would otherwise be refused -- see readDeployedSourceDigest.

// ErrWorkflowDefInUse is matched by errors.Is for a refusal under this rule.
var ErrWorkflowDefInUse = errors.New("workflow definition has open runs")

// WorkflowDefInUseError names what was refused. It is deliberately free of CLI flag
// names: callers add the way to proceed that fits their interface (a new version,
// or the force option).
type WorkflowDefInUseError struct {
	Name     string
	Version  int
	OpenRuns int
}

func (e *WorkflowDefInUseError) Error() string {
	return fmt.Sprintf("refusing to replace the WASM of workflow %q version %d: the bytes differ from the deployed ones and %d run(s) are still open on that version, "+
		"so they would replay their history under different code", e.Name, e.Version, e.OpenRuns)
}

// WorkflowDefInUseCLIAdvice is what `cleat deploy` and `deploy-workflow` print after
// the refusal. They share the --force and --version flags, so it is written once.
const WorkflowDefInUseCLIAdvice = "To proceed: build with a higher version (cleat build --version N) and deploy that, " +
	"so the open runs keep the code they started on; or pass --force to replace these bytes on purpose, " +
	"which makes those runs replay their history under the new code."

// Is reports a match against ErrWorkflowDefInUse.
func (e *WorkflowDefInUseError) Is(target error) bool { return target == ErrWorkflowDefInUse }

// ErrWorkflowDefUnchanged is matched by errors.Is for cleat#4545's no-op: a deploy
// whose bytes differ from the deployed ones under open runs, but whose source digest
// matches. It is a SUCCESS signal, not a failure -- the deployed bytes were kept.
var ErrWorkflowDefUnchanged = errors.New("workflow definition source is unchanged")

// WorkflowDefUnchangedError names a redeploy that wrote nothing because the source
// digest matched. Digest is the INCOMING artifact's digest, so a caller can report it.
type WorkflowDefUnchangedError struct {
	Name    string
	Version int
	Digest  string
}

func (e *WorkflowDefUnchangedError) Error() string {
	return fmt.Sprintf("workflow %q version %d carries the same source digest as the deployed one (source digest %s), so its bytes were kept", e.Name, e.Version, e.Digest)
}

// Is reports a match against ErrWorkflowDefUnchanged.
func (e *WorkflowDefUnchangedError) Is(target error) bool { return target == ErrWorkflowDefUnchanged }

// WorkflowDefUnchangedCLIAdvice explains a same-source redeploy that wrote nothing.
// It NAMES NO FLAG: `cleat deploy` and `deploy-workflow` take --force, `cleatctl
// deploy` does not (it always assigns the next version), so a shared constant naming
// one would send a cleatctl user after a flag that does not exist. Each CLI appends
// its own remedy line where it has one.
//
// "The deployed version was not changed" rather than "nothing was written", because
// the latter is false in one ordinary case: with --allow-missing-plugins,
// EnforcePluginDeps records the override row BEFORE this check runs
// (engine/plugin_deps_check.go), reached from `cleat deploy`, `deploy-workflow`,
// `cleatctl deploy` and the upload API -- so that record exists on the no-op path.
// Nothing in the workflow_defs row or the shards was written, and that is what the
// sentence says.
const WorkflowDefUnchangedCLIAdvice = "The deployed version was not changed: the rebuilt artifact carries the same source digest. " +
	"The digest covers the workflow's own .py files, the entry point, the cleat SDK, Python and componentize-py " +
	"versions, and the target runtime; it does NOT cover installed dependencies, a change to the artifact's own " +
	"metadata, or the SDK/WIT content behind the version string. (An --allow-missing-plugins override record, if " +
	"one was due, was written before this check.)"

// WorkflowDefUnchangedCLIOutput is the block every CLI prints for the no-op: what
// happened, then the advice. A caller that has a remedy of its own (--force) appends
// it after this.
func WorkflowDefUnchangedCLIOutput(e *WorkflowDefUnchangedError) string {
	return fmt.Sprintf("No change: workflow %q version %d carries the same source digest as the deployed one (source digest %s).\n%s",
		e.Name, e.Version, e.Digest, WorkflowDefUnchangedCLIAdvice)
}

// sameSourceUnderOpenRuns reports the cleat#4545 no-op: a deploy whose bytes differ
// from the stored ones, under open runs, where both sides carry the same non-empty
// source digest. Empty on either side means "no digest" (any pre-#4545 build, every
// non-Python target) and deciding it equal would be a guess, so it is not a no-op.
func sameSourceUnderOpenRuns(openRuns int, incomingDigest, deployedDigest string) bool {
	return openRuns > 0 && incomingDigest != "" && incomingDigest == deployedDigest
}

// sourceDigestOf is "" when the bytes carry no readable cleat.metadata or no digest
// -- a pre-#4545 build, a non-Python target, or a binary that is not WASM at all.
// Never an error: "no digest" is the ordinary case and must not become a new failure
// mode on the deploy path.
func sourceDigestOf(wasmBytes []byte) string {
	meta, err := wasm.ReadMetadata(wasmBytes)
	if err != nil || meta == nil {
		return ""
	}
	return meta.SourceDigest
}

// deployedDigestQuery is the SELECT readDeployedSourceDigest runs, built for a
// dialect from Dialect.placeholder(n). Pure, so each dialect's placeholder form is
// asserted without a database. Hand-writing three copies is how the MySQL `?` (bound
// by appearance) and the `$N` / `@pN` forms (bound by number) get swapped.
func deployedDigestQuery(d Dialect) string {
	return fmt.Sprintf("SELECT wasm_bytes FROM workflow_defs WHERE tenant_id = %s AND name = %s AND version = %s",
		d.placeholder(1), d.placeholder(2), d.placeholder(3))
}

// readDeployedSourceDigest reads the stored bytes for (tenant, name, version) and
// returns their source digest.
//
// The row is already locked by the caller's own SELECT in this same transaction --
// FOR UPDATE on PostgreSQL and MySQL, WITH (UPDLOCK, HOLDLOCK) on SQL Server -- so
// this is a read of a row the caller is holding, not a second lock. One statement
// built from deployedDigestQuery, so all three dialects share it.
//
// sql.ErrNoRows returns ("", nil), NOT an error: the caller has just locked this row,
// so it cannot happen -- and if it somehow did, "no digest" makes the caller refuse
// exactly as it does today, where an error would turn a refusal into a server fault
// on the one path this predicate is meant to leave alone. Every other failure IS an
// error, as the reads above it are.
func readDeployedSourceDigest(ctx context.Context, tx *sql.Tx, d Dialect, tenantID, name string, version int) (string, error) {
	var stored []byte
	err := tx.QueryRowContext(ctx, deployedDigestQuery(d), tenantID, name, version).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return sourceDigestOf(stored), nil
}

// ErrWorkflowDefIsLibraryMember is matched by errors.Is for a refusal to write bytes
// over a definition that is installed from a library (cleat#3540).
var ErrWorkflowDefIsLibraryMember = errors.New("workflow definition is installed from a library")

// WorkflowDefIsLibraryMemberError names what was refused. A library member is
// immutable: the tenant's row holds no bytes, it points at a published member, and
// the table's CHECK (bytes XOR reference) would refuse the write with a constraint
// name. Refusing here says why, and does so whether or not the bytes are identical
// and whatever ReplaceUnderOpenRuns says, because nothing can be written to such a
// row, not because runs are open.
type WorkflowDefIsLibraryMemberError struct {
	Name    string
	Version int
	Library string
}

func (e *WorkflowDefIsLibraryMemberError) Error() string {
	return fmt.Sprintf("refusing to deploy over workflow %q version %d: it is installed from library %q, and a library member is immutable. "+
		"To change what this tenant runs, install a newer version of the library", e.Name, e.Version, e.Library)
}

// Is reports a match against ErrWorkflowDefIsLibraryMember.
func (e *WorkflowDefIsLibraryMemberError) Is(target error) bool {
	return target == ErrWorkflowDefIsLibraryMember
}

// libraryMemberReadError is what a definition's reference to a library member that
// cannot be read becomes. The foreign key means a referenced member cannot be deleted,
// so a missing one is a database that was changed underneath the engine, and it is
// reported as that rather than as a bare "no rows".
func libraryMemberReadError(op, library, name string, version int, err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s: workflow %s v%d is installed from library %q but that library member is missing, "+
			"which its foreign key should make impossible", op, name, version, library)
	}
	return fmt.Errorf("%s: library member %s/%s v%d: %w", op, library, name, version, err)
}

// CheckWorkflowDefReplacementPostgres applies the rule inside tx, which must
// already carry the tenant (beginTxWithRLS, or `cleat deploy`'s own set_config).
// PostgresStore.DeployWorkflowDef and `cleat deploy` both call it, so the two share
// one rule instead of each carrying a copy.
//
// replaced is true only when the check returned nil for a row that already existed holding
// DIFFERENT bytes, which is the case where the write that follows overwrites them (the version
// has no open run, or force was set). It is false for a first deploy, for identical bytes and on
// every error, including *WorkflowDefUnchangedError. `cleat deploy` read it so that its success
// line could say a redeploy replaced a definition; before that the byte comparison made here
// under the row lock was discarded and a replace printed the same line as a create.
func CheckWorkflowDefReplacementPostgres(ctx context.Context, tx *sql.Tx, tenantID, name string, version int, wasmBytes []byte, force bool) (replaced bool, err error) {
	return checkWorkflowDefReplacementPostgres(ctx, tx, tenantID, name, version, wasmBytes, force, nil)
}

func checkWorkflowDefReplacementPostgres(ctx context.Context, tx *sql.Tx, tenantID, name string, version int, wasmBytes []byte, force bool, keys []string) (bool, error) {
	// D59 (cleat#3629): before anything is read or locked on the row, so a refusal leaves no trace.
	if err := lockLibraryNames(ctx, tx, DialectPostgres, false); err != nil {
		return false, err
	}
	if err := refuseNameUnderLibraryPrefix(ctx, tx, DialectPostgres, name); err != nil {
		return false, err
	}
	var same bool
	var library sql.NullString
	columns := ""
	var stored []string
	dest := []any{&same, &library}
	if keys != nil {
		columns = ", sortable_state_keys"
		dest = append(dest, pq.Array(&stored))
	}
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(wasm_bytes = $4, false), library`+columns+` FROM workflow_defs
		WHERE tenant_id = $1 AND name = $2 AND version = $3
		FOR UPDATE
	`, tenantID, name, version, wasmBytes).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil // the first deploy of this version
	}
	if err != nil {
		return false, fmt.Errorf("check workflow def replacement: read existing: %w", err)
	}
	if keys != nil {
		if err := checkSortableStateKeysVersion(name, version, stored, keys); err != nil {
			return false, err
		}
	}
	if library.Valid {
		return false, &WorkflowDefIsLibraryMemberError{Name: name, Version: version, Library: library.String}
	}
	// The row exists, is not a library member and was read under FOR UPDATE, so !same is the
	// answer to "would the write that follows overwrite different bytes". Taken before the
	// early return, which `force` would otherwise skip past.
	replaced := !same
	if same || force {
		return replaced, nil
	}
	var open int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM workflow_leases l
		JOIN workflow_payloads p ON p.id = l.id
		WHERE p.tenant_id = $1 AND p.def_name = $2 AND p.def_version = $3
		  AND l.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
	`, tenantID, name, version).Scan(&open); err != nil {
		return false, fmt.Errorf("check workflow def replacement: count open runs: %w", err)
	}
	if open > 0 {
		incoming := sourceDigestOf(wasmBytes)
		if incoming != "" {
			deployed, derr := readDeployedSourceDigest(ctx, tx, DialectPostgres, tenantID, name, version)
			if derr != nil {
				return false, fmt.Errorf("check workflow def replacement: read deployed source digest: %w", derr)
			}
			if sameSourceUnderOpenRuns(open, incoming, deployed) {
				return false, &WorkflowDefUnchangedError{Name: name, Version: version, Digest: incoming}
			}
		}
		return false, &WorkflowDefInUseError{Name: name, Version: version, OpenRuns: open}
	}
	return replaced, nil
}

// checkWorkflowDefReplacement is the rule on MySQL. A run keeps its definition and
// status on workflow_instances there.
func (s *MySQLStore) checkWorkflowDefReplacement(ctx context.Context, tx *sql.Tx, def *WorkflowDef, keys []string) error {
	var same bool
	var raw []byte
	query := `SELECT COALESCE(wasm_bytes = ?, 0) FROM workflow_defs
		WHERE tenant_id = ? AND name = ? AND version = ? FOR UPDATE`
	dest := []any{&same}
	if keys != nil {
		query = `SELECT COALESCE(wasm_bytes = ?, 0), sortable_state_keys FROM workflow_defs
			WHERE tenant_id = ? AND name = ? AND version = ? FOR UPDATE`
		dest = append(dest, &raw)
	}
	err := tx.QueryRowContext(ctx, query, def.WASMBytes, s.tenantID, def.Name, def.Version).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("DeployWorkflowDef: read existing: %w", err)
	}
	if keys != nil {
		stored, err := decodeMySQLSortableStateKeys(raw)
		if err != nil {
			return err
		}
		if err := checkSortableStateKeysVersion(def.Name, def.Version, stored, keys); err != nil {
			return err
		}
	}
	if same || def.ReplaceUnderOpenRuns {
		return nil
	}
	var open int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM workflow_instances
		WHERE tenant_id = ? AND def_name = ? AND def_version = ?
		  AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
	`, s.tenantID, def.Name, def.Version).Scan(&open); err != nil {
		return fmt.Errorf("DeployWorkflowDef: count open runs: %w", err)
	}
	if open > 0 {
		incoming := sourceDigestOf(def.WASMBytes)
		if incoming != "" {
			deployed, derr := readDeployedSourceDigest(ctx, tx, DialectMySQL, s.tenantID, def.Name, def.Version)
			if derr != nil {
				return fmt.Errorf("DeployWorkflowDef: read deployed source digest: %w", derr)
			}
			if sameSourceUnderOpenRuns(open, incoming, deployed) {
				return &WorkflowDefUnchangedError{Name: def.Name, Version: def.Version, Digest: incoming}
			}
		}
		return &WorkflowDefInUseError{Name: def.Name, Version: def.Version, OpenRuns: open}
	}
	return nil
}

// checkWorkflowDefReplacement is the rule on SQL Server. The existing row is read
// WITH (UPDLOCK, HOLDLOCK), the same lock the MERGE that follows takes.
func (s *MSSQLStore) checkWorkflowDefReplacement(ctx context.Context, tx *sql.Tx, def *WorkflowDef, keys []string) error {
	// D59 (cleat#3629): before anything is read or locked on the row, so a refusal leaves no trace.
	if err := lockLibraryNames(ctx, tx, DialectMSSQL, false); err != nil {
		return err
	}
	if err := refuseNameUnderLibraryPrefix(ctx, tx, DialectMSSQL, def.Name); err != nil {
		return err
	}
	var same int
	var library sql.NullString
	var stored sql.NullString
	const selectExisting = `SELECT CASE WHEN wasm_bytes = @p4 THEN 1 ELSE 0 END, library`
	const lockedDefinition = ` FROM workflow_defs WITH (UPDLOCK, HOLDLOCK)
		WHERE tenant_id = @p1 AND name = @p2 AND version = @p3`
	query := selectExisting + lockedDefinition
	dest := []any{&same, &library}
	if keys != nil {
		query = selectExisting + ", sortable_state_keys" + lockedDefinition
		dest = append(dest, &stored)
	}
	err := tx.QueryRowContext(ctx, query, s.tenantID, def.Name, def.Version, def.WASMBytes).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("deploy workflow def: read existing: %w", err)
	}
	if library.Valid {
		return &WorkflowDefIsLibraryMemberError{Name: def.Name, Version: def.Version, Library: library.String}
	}
	if keys != nil {
		declared, err := decodeMSSQLSortableStateKeys(stored)
		if err != nil {
			return err
		}
		if err := checkSortableStateKeysVersion(def.Name, def.Version, declared, keys); err != nil {
			return err
		}
	}
	if same == 1 || def.ReplaceUnderOpenRuns {
		return nil
	}
	var open int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM workflow_instances
		WHERE tenant_id = @p1 AND def_name = @p2 AND def_version = @p3
		  AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
	`, s.tenantID, def.Name, def.Version).Scan(&open); err != nil {
		return fmt.Errorf("deploy workflow def: count open runs: %w", err)
	}
	if open > 0 {
		incoming := sourceDigestOf(def.WASMBytes)
		if incoming != "" {
			deployed, derr := readDeployedSourceDigest(ctx, tx, DialectMSSQL, s.tenantID, def.Name, def.Version)
			if derr != nil {
				return fmt.Errorf("deploy workflow def: read deployed source digest: %w", derr)
			}
			if sameSourceUnderOpenRuns(open, incoming, deployed) {
				return &WorkflowDefUnchangedError{Name: def.Name, Version: def.Version, Digest: incoming}
			}
		}
		return &WorkflowDefInUseError{Name: def.Name, Version: def.Version, OpenRuns: open}
	}
	return nil
}
