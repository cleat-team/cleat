package engine

// cleat#4946 slice 3a: the record of which `call.*` capability ids some worker in the pool
// has ever served.
//
// admin.workers cannot carry this, for the reason admin.registered_plugins cannot: a
// worker's row there is deleted on a clean shutdown (Deregister) and by every worker's
// expiry sweep (SweepExpired), so a question asked of it is "is some worker live right now".
// A deploy that depended on that answer would start failing across a rolling restart, and the
// admission check (design tier-capabilities.md §9.9) must not. This table is written at
// registration and read by the deploy check, and NOTHING deletes from it.
//
// THE WHOLE TUPLE IS THE KEY. A worker restarts with --enable-workflow-fetch off, and its
// call.cleat_fetch row flips from `served` to `disabled` while an older row still says
// `served`. Both rows coexist, and neither is deleted, because "some worker served this id
// once" is the fact the deploy check is entitled to. An upsert keyed on capability_id alone
// would erase it.
//
// Insert-if-absent: recording an existing tuple touches nothing, not even last_seen_at. So
// last_seen_at always equals first_seen_at on a row this code writes; the column pair is kept
// because the shape is the registered_plugins shape and a future writer that does want a
// refresh can use it. Global, not per tenant, for the reason admin.workers is: a worker loads
// one capability set for every tenant and pool it serves.

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// The two states a recorded capability id can be in. They are a closed vocabulary: a third
// state is a schema change and a new migration's CHECK, not a new constant here.
const (
	// CapabilityServed means a worker in the pool serves this id now (or has, since this
	// table is never deleted from and a served row is never downgraded).
	CapabilityServed = "served"
	// CapabilityDisabled means a worker in the pool has this id in its served form but has
	// disabled it; DisabledBy names what disabled it.
	CapabilityDisabled = "disabled"
)

const (
	maxCapabilityIDLen = 128
	maxDisabledByLen   = 128
)

// CapabilityRow is one row of the pool capability record: an id, the state it was recorded
// in, and -- for a disabled row only -- the source that disabled it.
type CapabilityRow struct {
	ID         string `json:"id"`
	State      string `json:"state"`
	DisabledBy string `json:"disabled_by,omitempty"`
}

// CapabilityState is the per-id answer the deploy check consumes. Served and Disabled can
// both be true: a `served` and a `disabled` row for one id coexist by design. An id that was
// never recorded is ABSENT from the map, never an error -- "nobody has served this" is an
// answer, and the reason it is not an error is that the deploy check turns it into
// tier-lacks-capability.
type CapabilityState struct {
	Served     bool
	Disabled   bool
	DisabledBy []string
}

// CapabilitySource says which of a set of capability ids the pool has recorded, and in what
// state. It is the seam between the deploy check and wherever the answer lives, the same way
// PluginSource is the seam for plugin names.
type CapabilitySource interface {
	// ServedCapabilities returns the state of each id asked about. An id that is not in the
	// returned map has never been recorded, which is a normal answer and not an error.
	ServedCapabilities(ctx context.Context, ids []string) (map[string]CapabilityState, error)
}

// CapabilityRecord is the database-backed CapabilitySource. Like WorkerRegistry and
// PluginNameRegistry it is a small type over *sql.DB rather than a WorkflowStore method,
// because it needs one table.
//
// The write is the unexported recordCapabilitiesOn, called by the worker's registration in
// this package. There is deliberately no exported writer: the only caller is in-package, and
// an exported method with no callers anywhere is a dead symbol with a maintenance cost.
type CapabilityRecord struct {
	DB      *sql.DB
	Dialect Dialect
}

var _ CapabilitySource = (*CapabilityRecord)(nil)

func (d Dialect) registeredCapabilitiesTable() string {
	if d == DialectMySQL {
		return "registered_capabilities"
	}
	return "admin.registered_capabilities"
}

// validCapabilityRow is the table's CHECK applied before any statement runs, for the reason
// validRegisteredPluginName gives: a rejected row inside a PostgreSQL transaction aborts the
// transaction, and registration runs inside one (RegisterUnderKeyGate).
//
// It also pins two invariants the schema's CHECKs cannot express as a tuple: a served row
// carries no disabling source (two spellings of "served" would otherwise be two rows), and a
// disabled row must carry one (an unnamed disabled row makes the record ambiguous for no
// reachable row -- the value comes from the served form's By.Name).
func validCapabilityRow(r CapabilityRow) error {
	if r.ID == "" || len(r.ID) > maxCapabilityIDLen {
		return fmt.Errorf("capability id %q is not recordable: 1 to %d bytes", r.ID, maxCapabilityIDLen)
	}
	if len(r.DisabledBy) > maxDisabledByLen {
		return fmt.Errorf("capability id %q has a disabling source of %d bytes: at most %d",
			r.ID, len(r.DisabledBy), maxDisabledByLen)
	}
	switch r.State {
	case CapabilityServed:
		if r.DisabledBy != "" {
			return fmt.Errorf("capability id %q is served but names a disabling source %q", r.ID, r.DisabledBy)
		}
	case CapabilityDisabled:
		if r.DisabledBy == "" {
			return fmt.Errorf("capability id %q is disabled but names no disabling source", r.ID)
		}
	default:
		return fmt.Errorf("capability id %q has state %q, want %q or %q",
			r.ID, r.State, CapabilityServed, CapabilityDisabled)
	}
	return nil
}

// recordCapabilitiesOn records each row as seen, insert-if-absent. It runs on the caller's
// connection or transaction, which is how worker registration makes it part of the same span
// as the worker's own row.
//
// One statement per row rather than one batch, because the three dialects share no upsert
// syntax. Uniquely among the registry writes, an EXISTING row is left untouched -- not even
// last_seen_at is refreshed -- because the fact being recorded is "some worker has served
// this id", which a refresh cannot add to and a state flip must not overwrite.
func recordCapabilitiesOn(ctx context.Context, q querier, d Dialect, rows []CapabilityRow) error {
	for _, r := range rows {
		if err := validCapabilityRow(r); err != nil {
			return fmt.Errorf("capability registry: %w", err)
		}
	}
	tbl := d.registeredCapabilitiesTable()
	for _, r := range rows {
		var stmt string
		switch d {
		case DialectPostgres:
			stmt = "INSERT INTO " + tbl +
				" (capability_id, state, disabled_by, first_seen_at, last_seen_at) VALUES (" +
				d.placeholder(1) + ", " + d.placeholder(2) + ", " + d.placeholder(3) +
				", now(), now()) ON CONFLICT (capability_id, state, disabled_by) DO NOTHING"
		case DialectMySQL:
			// ON DUPLICATE KEY UPDATE, not INSERT IGNORE: IGNORE suppresses every error,
			// truncation and NOT NULL violations included, and only the duplicate-key one
			// is meant to be absorbed here.
			stmt = "INSERT INTO " + tbl +
				" (capability_id, state, disabled_by, first_seen_at, last_seen_at) VALUES (" +
				d.placeholder(1) + ", " + d.placeholder(2) + ", " + d.placeholder(3) +
				", NOW(6), NOW(6)) ON DUPLICATE KEY UPDATE capability_id = capability_id"
		case DialectMSSQL:
			// WITH (HOLDLOCK) is load-bearing: without it two workers registering the same
			// new id at the same moment both see NOT MATCHED and one dies on the primary
			// key, a startup failure that reads like a flake.
			stmt = "MERGE " + tbl + " WITH (HOLDLOCK) AS target USING (VALUES (" +
				d.placeholder(1) + ", " + d.placeholder(2) + ", " + d.placeholder(3) +
				")) AS src (capability_id, state, disabled_by) ON " +
				"target.capability_id = src.capability_id AND target.state = src.state " +
				"AND target.disabled_by = src.disabled_by " +
				"WHEN NOT MATCHED THEN INSERT (capability_id, state, disabled_by, first_seen_at, last_seen_at) " +
				"VALUES (src.capability_id, src.state, src.disabled_by, SYSUTCDATETIME(), SYSUTCDATETIME());"
		default:
			panic("unknown dialect: " + d)
		}
		if _, err := q.ExecContext(ctx, stmt, r.ID, r.State, r.DisabledBy); err != nil {
			return fmt.Errorf("capability registry: record %q: %w", r.ID, err)
		}
	}
	return nil
}

// ServedCapabilities implements CapabilitySource. See servedCapabilitiesOn.
func (r *CapabilityRecord) ServedCapabilities(ctx context.Context, ids []string) (map[string]CapabilityState, error) {
	return servedCapabilitiesOn(ctx, r.DB, r.Dialect, ids)
}

// servedCapabilitiesOn reads the state of each id, on the caller's connection or transaction.
// An id that is not in the map has never been recorded. The read uses the same database the
// plugin registry reads: on a sharded deployment that is the first shard's database, which is
// the deployment-wide convention the plugin registry already states.
func servedCapabilitiesOn(ctx context.Context, q querier, d Dialect, ids []string) (map[string]CapabilityState, error) {
	out := make(map[string]CapabilityState, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	uniq := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	sort.Strings(uniq)
	ph := make([]string, len(uniq))
	args := make([]any, len(uniq))
	for i, id := range uniq {
		ph[i] = d.placeholder(i + 1)
		args[i] = id
	}
	stmt := "SELECT capability_id, state, disabled_by FROM " + d.registeredCapabilitiesTable() +
		" WHERE capability_id IN (" + strings.Join(ph, ", ") + ")"
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("capability registry: read: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, state, disabledBy string
		if err := rows.Scan(&id, &state, &disabledBy); err != nil {
			return nil, fmt.Errorf("capability registry: read: scan: %w", err)
		}
		st := out[id]
		switch state {
		case CapabilityServed:
			st.Served = true
		case CapabilityDisabled:
			st.Disabled = true
			st.DisabledBy = append(st.DisabledBy, disabledBy)
		}
		out[id] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("capability registry: read: %w", err)
	}
	for id, st := range out {
		if len(st.DisabledBy) > 1 {
			sort.Strings(st.DisabledBy)
			out[id] = st
		}
	}
	return out, nil
}
