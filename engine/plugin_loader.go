package engine

import (
	"container/list"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"golang.org/x/mod/semver"

	"github.com/cleat-team/cleat/plugin"
)

// ---------------------------------------------------------------------------
// Types
// ---------------------------------------------------------------------------

// PluginDef is a row from the plugin_defs table.
type PluginDef struct {
	Name       string          `json:"name"`
	Version    string          `json:"version"` // semver string, e.g. "1.2.3"
	WASMBytes  []byte          `json:"wasm_bytes,omitempty"`
	Config     json.RawMessage `json:"config"`
	CreatedAt  time.Time       `json:"created_at"`
	Deprecated bool            `json:"deprecated"`
}

// pluginCacheKey uniquely identifies a plugin version in the cache.
type pluginCacheKey struct {
	Name    string
	Version string
}

// pluginCacheEntry holds a compiled module in the LRU cache.
type pluginCacheEntry struct {
	key    pluginCacheKey
	module wazero.CompiledModule
	elem   *list.Element // back-reference for O(1) removal
}

// pluginLRUEntry is stored in container/list for LRU ordering.
type pluginLRUEntry struct {
	key pluginCacheKey
}

// PluginLoader loads plugin WASM modules from the plugin_defs table and
// resolves semver constraints to find the best matching plugin version.
//
// Plugin versioning uses semver because plugins are consumed as libraries
// with compatibility ranges. This is distinct from workflow versioning which
// uses monotonic integers for discrete business process versions.
type PluginLoader struct {
	db *sql.DB
	rt *Runtime

	// dialect is the database the loader's statements are written for, and q holds those
	// statements, built once from it by pluginLoaderStatements. NewPluginLoader sets
	// DialectPostgres; NewPluginLoaderForDialect sets the others.
	dialect Dialect
	q       pluginLoaderSQL

	// LRU cache for compiled plugin modules (keyed by name+version).
	mu      sync.Mutex
	cache   map[pluginCacheKey]*pluginCacheEntry
	lruList *list.List
	maxSize int

	// limits defines the maximum capabilities for WASM plugins loaded
	// through this loader. If zero-valued (default), no capability
	// restrictions are enforced.
	limits plugin.CapabilityLimits
}

// NewPluginLoader creates a PluginLoader backed by the given database
// connection and wazero runtime. maxSize is the maximum number of compiled
// plugin modules to cache (defaults to 50 if <= 0).
//
// The loader's statements are written for PostgreSQL. Use
// NewPluginLoaderForDialect for MySQL or SQL Server.
func NewPluginLoader(db *sql.DB, rt *Runtime, maxSize ...int) *PluginLoader {
	return newPluginLoader(db, rt, DialectPostgres, maxSize)
}

// NewPluginLoaderForDialect is NewPluginLoader for a database of the given
// dialect. It returns an error, and never panics, for a dialect the loader has
// no statements for -- including the empty one, so a caller that has not
// resolved its dialect supplies the default itself rather than getting one it
// did not choose (cleat#4005).
func NewPluginLoaderForDialect(db *sql.DB, rt *Runtime, d Dialect, maxSize ...int) (*PluginLoader, error) {
	switch d {
	case DialectPostgres, DialectMySQL, DialectMSSQL:
	default:
		return nil, fmt.Errorf("plugin loader: no statements for dialect %q (supported: %s, %s, %s)",
			string(d), DialectPostgres, DialectMySQL, DialectMSSQL)
	}
	return newPluginLoader(db, rt, d, maxSize), nil
}

func newPluginLoader(db *sql.DB, rt *Runtime, d Dialect, maxSize []int) *PluginLoader {
	sz := 50
	if len(maxSize) > 0 && maxSize[0] > 0 {
		sz = maxSize[0]
	}
	return &PluginLoader{
		db:      db,
		rt:      rt,
		dialect: d,
		q:       pluginLoaderStatements(d),
		cache:   make(map[pluginCacheKey]*pluginCacheEntry),
		lruList: list.New(),
		maxSize: sz,
	}
}

// pluginLoaderSQL is every statement the loader issues, for one dialect.
//
// The loader runs no statement that is not a field of this struct
// (TestPluginLoaderIssuesOnlyTableStatements), so a statement cannot be added
// for one dialect and forgotten for the others.
type pluginLoaderSQL struct {
	resolve      string // args: name, deprecated=false
	load         string // args: name, version, deprecated=false
	insert       string // args: name, version, wasm_bytes, config
	readExisting string // args: name, version
	deprecate    string // args: deprecated=true, name, version
	exists       string // args: name, version
	list         string // args: name
}

// pluginLoaderStatements builds the loader's statements for d.
//
// Every placeholder comes from d.placeholder and is numbered in the order it
// APPEARS, because MySQL binds `?` by appearance rather than by number and a
// statement whose numbering disagrees with its text order binds correctly on
// two dialects and swaps arguments on the third.
//
// The boolean `deprecated` is bound as a parameter instead of being written as
// SQL: `NOT deprecated` and `= true` are both invalid T-SQL on a `bit` column,
// and a bound Go bool is accepted by all three drivers.
//
// It panics on a dialect placeholder does not know; NewPluginLoaderForDialect
// checks first.
func pluginLoaderStatements(d Dialect) pluginLoaderSQL {
	p := d.placeholder
	const cols = "name, version, wasm_bytes, config, created_at, deprecated"
	insert := "INSERT INTO plugin_defs (name, version, wasm_bytes, config) VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ")"
	if d == DialectPostgres {
		// PostgreSQL reports "nothing inserted" as zero rows affected, which
		// DeployPlugin reads. The other dialects use a plain INSERT: see
		// deployInsertOutcome for why they do not upsert.
		insert += " ON CONFLICT (name, version) DO NOTHING"
	}
	return pluginLoaderSQL{
		resolve: "SELECT " + cols + " FROM plugin_defs WHERE name = " + p(1) +
			" AND deprecated = " + p(2) + " ORDER BY version",
		load: "SELECT wasm_bytes FROM plugin_defs WHERE name = " + p(1) +
			" AND version = " + p(2) + " AND deprecated = " + p(3),
		insert:       insert,
		readExisting: "SELECT wasm_bytes FROM plugin_defs WHERE name = " + p(1) + " AND version = " + p(2),
		deprecate: "UPDATE plugin_defs SET deprecated = " + p(1) +
			" WHERE name = " + p(2) + " AND version = " + p(3),
		exists: "SELECT 1 FROM plugin_defs WHERE name = " + p(1) + " AND version = " + p(2),
		list:   "SELECT " + cols + " FROM plugin_defs WHERE name = " + p(1) + " ORDER BY version DESC",
	}
}

// configArg is the value bound for the config column.
//
// PostgreSQL and MySQL get the marshalled bytes, exactly as the loader always
// bound them. MEASURED 2026-12-31 against MySQL 8.4: a []byte binds into the
// JSON column and a nil map's `null` is accepted, so neither dialect needs
// anything else. SQL Server does, on both counts, and both were measured red
// with the normalisation removed: a []byte reaches the nvarchar(max) column as
// varbinary and fails ck_plugin_defs_config (isjson), and so does `null`. It
// therefore gets a string, and `{}` for a nil map.
func (l *PluginLoader) configArg(config map[string]any) (any, error) {
	if l.dialect != DialectMSSQL {
		return json.Marshal(config)
	}
	if config == nil {
		return "{}", nil
	}
	b, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// deployInsertOutcome says whether the INSERT wrote a row, and is the whole of
// how DeployPlugin keeps versions immutable on every dialect.
//
// PostgreSQL: ON CONFLICT DO NOTHING, and zero rows affected means the
// (name, version) was already there.
//
// MySQL and SQL Server: a plain INSERT, and the primary key (name, version)
// decides. A duplicate-key error means "already there" and is NOT an error;
// nil means a row was written, and rows-affected is never consulted. That is
// deliberate. The shapes the issue suggested decide "inserted or existed" from
// an affected-row count, and MySQL's count is rows CHANGED -- 1 for an existing
// row under clientFoundRows=true -- so a redeploy with different bytes would be
// reported as a deploy and the checksum comparison skipped: the refusal from
// cleat#2135 would vanish while the old bytes stayed stored. INSERT IGNORE turns
// unrelated errors into warnings, and a SQL Server MERGE without HOLDLOCK still
// raises the duplicate error under concurrency, so it needs the same catch.
//
// Either way the insert writes a new row or touches nothing; only the checksum
// comparison in DeployPlugin decides between a no-op and a refusal.
func deployInsertOutcome(d Dialect, execErr error, rowsAffected func() (int64, error)) (inserted bool, err error) {
	switch d {
	case DialectMySQL:
		if execErr != nil {
			if isDuplicateKeyError(execErr) {
				return false, nil
			}
			return false, execErr
		}
		return true, nil
	case DialectMSSQL:
		if execErr != nil {
			if isMSSQLDuplicateKey(execErr) {
				return false, nil
			}
			return false, execErr
		}
		return true, nil
	default:
		if execErr != nil {
			return false, execErr
		}
		n, err := rowsAffected()
		if err != nil {
			return false, fmt.Errorf("rows affected: %w", err)
		}
		return n > 0, nil
	}
}

// ---------------------------------------------------------------------------
// Constraint parsing and resolution
// ---------------------------------------------------------------------------

// constraintRange represents a semver version range.
type constraintRange struct {
	Min string // minimum version (inclusive), "v"-prefixed semver
	Max string // maximum version (exclusive), "v"-prefixed semver; empty = no upper bound

	// Exact is set instead of Min/Max for the two forms that name a single
	// version -- a bare "1.0.0" and "=1.0.0".
	//
	// A separate field rather than Min == Max, because Max is EXCLUSIVE by
	// construction: ^ and ~ compute a *next* version for it, and
	// versionInRange rejects anything >= Max. Encoding "exactly this one" as a
	// range whose ends coincide therefore rejected the only version in it --
	// the one version the constraint names was the one version it excluded.
	// cleat#1243.
	//
	// Special-casing Min == Max inside versionInRange would fix the symptom and
	// leave the representation lying: it would also silently accept a range
	// whose bounds coincide for some other reason, which is a different
	// question with a different right answer. This is the shape plugin/index.go
	// already uses, and it is why that copy was never affected.
	Exact string
}

// parseConstraint parses a semver constraint string and returns the
// version range it represents.
//
// Supported constraint forms:
//
//	>=1.2.0   — any version >= 1.2.0
//	~1.2.0    — >=1.2.0, <1.3.0  (patch-level only)
//	^1.2.0    — >=1.2.0, <2.0.0  (minor-level, backward-compatible API)
//	=1.2.0    — exactly 1.2.0
//	1.2.0     — bare version, treated as =1.2.0
func parseConstraint(constraint string) (constraintRange, error) {
	c := strings.TrimSpace(constraint)
	if c == "" || c == "*" {
		// No constraint = any version (wildcard).
		return constraintRange{Min: "v0.0.0"}, nil
	}

	switch {
	case strings.HasPrefix(c, ">="):
		v := ensureVPrefix(strings.TrimPrefix(c, ">="))
		if !semver.IsValid(v) {
			return constraintRange{}, fmt.Errorf("invalid semver in constraint %q", constraint)
		}
		return constraintRange{Min: v}, nil

	case strings.HasPrefix(c, "~"):
		v := ensureVPrefix(strings.TrimPrefix(c, "~"))
		if !semver.IsValid(v) {
			return constraintRange{}, fmt.Errorf("invalid semver in constraint %q", constraint)
		}
		major, minor, _ := splitSemver(v)
		nextMinor := minor + 1
		max := fmt.Sprintf("v%d.%d.0", major, nextMinor)
		return constraintRange{Min: v, Max: max}, nil

	case strings.HasPrefix(c, "^"):
		v := ensureVPrefix(strings.TrimPrefix(c, "^"))
		if !semver.IsValid(v) {
			return constraintRange{}, fmt.Errorf("invalid semver in constraint %q", constraint)
		}
		major, _, _ := splitSemver(v)
		nextMajor := major + 1
		max := fmt.Sprintf("v%d.0.0", nextMajor)
		return constraintRange{Min: v, Max: max}, nil

	case strings.HasPrefix(c, "="):
		v := ensureVPrefix(strings.TrimPrefix(c, "="))
		if !semver.IsValid(v) {
			return constraintRange{}, fmt.Errorf("invalid semver in constraint %q", constraint)
		}
		return constraintRange{Exact: v}, nil

	default:
		// Bare version — treat as exact match.
		v := ensureVPrefix(c)
		if !semver.IsValid(v) {
			return constraintRange{}, fmt.Errorf("invalid semver version %q", constraint)
		}
		return constraintRange{Exact: v}, nil
	}
}

// versionInRange reports whether semver version v falls within the given range.
func versionInRange(v string, r constraintRange) bool {
	if !semver.IsValid(v) {
		return false
	}
	// Checked before the bounds, and by semver.Compare rather than string
	// equality: "1.0.0" and "v1.0.0" are the same version, and the two arrive
	// by different routes -- the stored version comes from plugin_defs, the
	// constraint through ensureVPrefix. cleat#1243.
	if r.Exact != "" {
		return semver.Compare(v, r.Exact) == 0
	}
	if semver.Compare(v, r.Min) < 0 {
		return false
	}
	if r.Max != "" && semver.Compare(v, r.Max) >= 0 {
		return false
	}
	return true
}

// ensureVPrefix adds a "v" prefix if not present.
func ensureVPrefix(v string) string {
	if !strings.HasPrefix(v, "v") {
		return "v" + v
	}
	return v
}

// splitSemver splits a "v"-prefixed semver into major, minor, patch integers.
func splitSemver(v string) (major, minor, patch int) {
	// Strip leading "v".
	s := strings.TrimPrefix(v, "v")
	// Strip pre-release suffix if present (e.g., "1.2.3-beta").
	if idx := strings.Index(s, "-"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) > 0 {
		major, _ = strconv.Atoi(parts[0])
	}
	if len(parts) > 1 {
		minor, _ = strconv.Atoi(parts[1])
	}
	if len(parts) > 2 {
		patch, _ = strconv.Atoi(parts[2])
	}
	return
}

// ---------------------------------------------------------------------------
// Public API
// ---------------------------------------------------------------------------

// ResolvePlugin finds the best matching plugin version for the given semver
// constraint. It queries all non-deprecated versions of the named plugin and
// returns the highest version that satisfies the constraint.
//
//	sql: SELECT name, version, wasm_bytes, config, created_at, deprecated
//	     FROM plugin_defs
//	     WHERE name = <name> AND deprecated = <false>
//	     ORDER BY version
//
// (the placeholders per dialect are built by pluginLoaderStatements).
//
// On MySQL the created_at scan needs parseTime=true in the DSN, as the
// engine's MySQL store already assumes.
//
// Resolution is done in Go using semver comparison after filtering by the
// constraint range.
func (l *PluginLoader) ResolvePlugin(ctx context.Context, name string, constraint string) (string, *PluginDef, error) {
	// Parse the constraint.
	cr, err := parseConstraint(constraint)
	if err != nil {
		return "", nil, fmt.Errorf("resolve plugin %s: %w", name, err)
	}

	// Query all non-deprecated versions.
	rows, err := l.db.QueryContext(ctx, l.q.resolve, name, false)
	if err != nil {
		return "", nil, fmt.Errorf("resolve plugin %s: query: %w", name, err)
	}
	defer rows.Close()

	var candidates []PluginDef
	for rows.Next() {
		p, err := scanPluginDef(rows)
		if err != nil {
			return "", nil, fmt.Errorf("resolve plugin %s: scan: %w", name, err)
		}
		candidates = append(candidates, p)
	}
	if err := rows.Err(); err != nil {
		return "", nil, fmt.Errorf("resolve plugin %s: rows: %w", name, err)
	}

	// Filter by constraint and find the highest matching version.
	var best *PluginDef
	var bestVersion string

	for i := range candidates {
		p := &candidates[i]
		v := ensureVPrefix(p.Version)
		if !semver.IsValid(v) {
			continue
		}
		if !versionInRange(v, cr) {
			continue
		}
		if best == nil || semver.Compare(v, bestVersion) > 0 {
			best = p
			bestVersion = v
		}
	}

	if best == nil {
		return "", nil, fmt.Errorf("no matching version for plugin %s with constraint %q", name, constraint)
	}

	return strings.TrimPrefix(bestVersion, "v"), best, nil
}

// LoadPlugin loads a compiled WASM module for a specific plugin version.
// Results are cached in an LRU cache keyed by (name, version).
//
//	sql: SELECT wasm_bytes FROM plugin_defs
//	     WHERE name = <name> AND version = <version> AND deprecated = <false>
func (l *PluginLoader) LoadPlugin(ctx context.Context, name string, version string) (wazero.CompiledModule, error) {
	key := pluginCacheKey{Name: name, Version: version}

	// Fast path: check cache.
	if cm, ok := l.cacheGet(key); ok {
		return cm, nil
	}

	// Slow path: query database.
	var wasmBytes []byte
	err := l.db.QueryRowContext(ctx, l.q.load, name, version, false).Scan(&wasmBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("plugin not found or deprecated: %s v%s", name, version)
	}
	if err != nil {
		return nil, fmt.Errorf("load plugin %s v%s: %w", name, version, err)
	}

	if wasmBytes == nil {
		return nil, fmt.Errorf("plugin %s v%s is host-native (no wasm bytes)", name, version)
	}

	// Compile the WASM module.
	compiled, err := l.rt.CompileModule(ctx, wasmBytes)
	if err != nil {
		return nil, fmt.Errorf("compile plugin %s v%s: %w", name, version, err)
	}

	// Cache the compiled module.
	l.cachePut(key, compiled)

	return compiled, nil
}

// SetLimits configures the maximum capabilities allowed for WASM plugins
// loaded through this loader. If limits is the zero value, no capability
// restrictions are enforced.
func (l *PluginLoader) SetLimits(limits plugin.CapabilityLimits) {
	l.limits = limits
}

// DeployPlugin inserts a new plugin definition into the database.
//
// Versions are immutable (cleat#2135): deploying a (name, version) that
// already exists is a no-op if the WASM bytes are byte-identical to what is
// already stored -- nothing is written, so config, created_at and deprecated
// are all left exactly as they were, and a reinstall of a deprecated version
// does NOT silently un-deprecate it. If the bytes differ, the deploy is
// refused and the error names both checksums. Publishing different code at
// an existing version is not supported by design; a change needs a new
// version string. There is no override (no "--force"): neither `cleat
// plugin install` nor `cleatctl deploy plugin`, the only two callers, have
// ever had one, so this adds no missing escape hatch -- see cleat#2135.
//
// Before this, DeployPlugin upserted unconditionally
// (`ON CONFLICT (name, version) DO UPDATE SET wasm_bytes = ...`), which
// replaced a version's code in place on every redeploy. That is what
// docs/contributor/plugins/plugin-security.md used to promise the opposite
// of (fixed doc in #2074, behaviour fixed here).
//
// The statements are built per dialect (pluginLoaderStatements), so this runs
// on PostgreSQL, MySQL and SQL Server. Until cleat#4005 it was written for
// PostgreSQL only -- $N placeholders and ON CONFLICT -- and `cleatctl deploy
// plugin` refused the other two. The immutability rule above is kept on all
// three by deployInsertOutcome, not by an upsert that could update.
//
// (name, version) is compared under the column's own collation, so on MySQL
// and SQL Server, whose default collations ignore case, deploying "Foo" at a
// version that "foo" already holds is the same key: a no-op for the same
// bytes, a refusal for different ones. PostgreSQL treats them as two rows.
//
//	sql (PostgreSQL): INSERT INTO plugin_defs (name, version, wasm_bytes, config)
//	                  VALUES ($1, $2, $3, $4)
//	                  ON CONFLICT (name, version) DO NOTHING
//	 -- 0 rows affected means (name, version) already exists. MySQL and SQL Server
//	 -- run the same INSERT without the ON CONFLICT clause, and a duplicate-key
//	 -- error means the same thing. Then, on all three:
//	     SELECT wasm_bytes FROM plugin_defs WHERE name = <name> AND version = <version>
//	 -- and compare its checksum to the bytes just offered.
func (l *PluginLoader) DeployPlugin(ctx context.Context, name string, version string, wasmBytes []byte, config map[string]any) error {
	configArg, err := l.configArg(config)
	if err != nil {
		return fmt.Errorf("deploy plugin %s v%s: marshal config: %w", name, version, err)
	}

	res, execErr := l.db.ExecContext(ctx, l.q.insert, name, version, wasmBytes, configArg)
	inserted, err := deployInsertOutcome(l.dialect, execErr, func() (int64, error) { return res.RowsAffected() })
	if err != nil {
		return fmt.Errorf("deploy plugin %s v%s: %w", name, version, err)
	}
	if inserted {
		slog.InfoContext(ctx, "plugin deployed", "name", name, "version", version, "size_bytes", len(wasmBytes))
		return nil
	}

	// (name, version) already exists. Versions are immutable: succeed as a
	// no-op if the stored bytes checksum identically to what was offered,
	// refuse otherwise.
	var existing []byte
	err = l.db.QueryRowContext(ctx, l.q.readExisting, name, version).Scan(&existing)
	if err != nil {
		return fmt.Errorf("deploy plugin %s v%s: read existing version to compare checksums: %w", name, version, err)
	}

	newSum := sha256.Sum256(wasmBytes)
	oldSum := sha256.Sum256(existing)
	if newSum == oldSum {
		slog.InfoContext(ctx, "plugin already deployed at this checksum, no-op", "name", name, "version", version)
		return nil
	}

	return fmt.Errorf("deploy plugin %s v%s: refused: this version is already deployed with different bytes "+
		"(installed checksum %s, offered checksum %s) -- plugin versions are immutable, publish a new version",
		name, version, hex.EncodeToString(oldSum[:]), hex.EncodeToString(newSum[:]))
}

// DeployPluginWithCapabilities is like DeployPlugin but additionally validates
// the declared capabilities against configured limits before deploying.
// If the capabilities violate the limits, the deployment is refused.
func (l *PluginLoader) DeployPluginWithCapabilities(ctx context.Context, name string, version string, wasmBytes []byte, config map[string]any, declared plugin.Capabilities) error {
	// If limits are set, validate declared capabilities.
	if l.limits.IsSet() {
		// Convert declared Capabilities to CapabilityLimits for validation.
		dbAccess := plugin.DatabaseAccessNone
		if declared.Database {
			dbAccess = plugin.DatabaseAccessReadWrite
		}
		declaredLimits := plugin.CapabilityLimits{
			Database:         dbAccess,
			StartWorkflow:    declared.StartWorkflow,
			SignalWorkflow:   declared.SignalWorkflow,
			HTTPRoutes:       declared.HTTPRoutes,
			HTTPMiddleware:   declared.HTTPMiddleware,
			BackgroundWorker: declared.BackgroundWorker,
			CallPlugin:       declared.CallPlugin,
		}
		if err := plugin.ValidateCapabilities(declaredLimits, l.limits); err != nil {
			return fmt.Errorf("deploy plugin %s v%s: capability check failed: %w", name, version, err)
		}
	}

	return l.DeployPlugin(ctx, name, version, wasmBytes, config)
}

// DeprecatePlugin marks a plugin version as deprecated.
//
//	sql: UPDATE plugin_defs SET deprecated = <true> WHERE name = <name> AND version = <version>
//
// Deprecating a version that is already deprecated succeeds on every dialect.
// The UPDATE changes no row then, and MySQL reports rows CHANGED rather than
// rows matched, so zero affected rows is not taken to mean "no such version":
// the loader asks with a SELECT instead.
func (l *PluginLoader) DeprecatePlugin(ctx context.Context, name string, version string) error {
	result, err := l.db.ExecContext(ctx, l.q.deprecate, true, name, version)
	if err != nil {
		return fmt.Errorf("deprecate plugin %s v%s: %w", name, version, err)
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		var one int
		err := l.db.QueryRowContext(ctx, l.q.exists, name, version).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("plugin not found: %s v%s", name, version)
		}
		if err != nil {
			return fmt.Errorf("deprecate plugin %s v%s: check the version exists: %w", name, version, err)
		}
	}

	// Remove from cache.
	l.cacheRemove(pluginCacheKey{Name: name, Version: version})

	slog.InfoContext(ctx, "plugin deprecated", "name", name, "version", version)
	return nil
}

// ListPluginVersions returns all deployed versions of a plugin,
// ordered by semver descending.
//
//	sql: SELECT name, version, wasm_bytes, config, created_at, deprecated
//	     FROM plugin_defs WHERE name = <name> ORDER BY version DESC
func (l *PluginLoader) ListPluginVersions(ctx context.Context, name string) ([]PluginDef, error) {
	rows, err := l.db.QueryContext(ctx, l.q.list, name)
	if err != nil {
		return nil, fmt.Errorf("list plugin versions for %s: %w", name, err)
	}
	defer rows.Close()

	var plugins []PluginDef
	for rows.Next() {
		p, err := scanPluginDef(rows)
		if err != nil {
			return nil, fmt.Errorf("scan plugin def for %s: %w", name, err)
		}
		plugins = append(plugins, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list plugin versions rows for %s: %w", name, err)
	}

	// Sort by semver descending.
	sort.Slice(plugins, func(i, j int) bool {
		return semver.Compare("v"+plugins[i].Version, "v"+plugins[j].Version) > 0
	})

	return plugins, nil
}

// scanPluginDef scans one row of the six-column plugin_defs SELECT.
//
// config is read through a []byte and then assigned: go-mssqldb returns an
// nvarchar(max) column as a Go string, and database/sql cannot store a string
// into a *json.RawMessage, so scanning straight into the field failed on SQL
// Server. A string scans into a *[]byte on every driver, and PostgreSQL and
// MySQL are unchanged by it.
func scanPluginDef(rows *sql.Rows) (PluginDef, error) {
	var p PluginDef
	var cfg []byte
	if err := rows.Scan(&p.Name, &p.Version, &p.WASMBytes, &cfg, &p.CreatedAt, &p.Deprecated); err != nil {
		return PluginDef{}, err
	}
	p.Config = json.RawMessage(cfg)
	return p, nil
}

// ---------------------------------------------------------------------------
// Internal cache methods
// ---------------------------------------------------------------------------

// cacheGet retrieves a compiled module from the LRU cache, promoting it
// to the front. Returns false on miss.
func (l *PluginLoader) cacheGet(key pluginCacheKey) (wazero.CompiledModule, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry, ok := l.cache[key]
	if !ok {
		return nil, false
	}

	// Move to front (most recently used).
	l.lruList.MoveToFront(entry.elem)
	return entry.module, true
}

// cachePut inserts a compiled module into the LRU cache, evicting the
// least recently used entry if at capacity.
func (l *PluginLoader) cachePut(key pluginCacheKey, module wazero.CompiledModule) {
	l.mu.Lock()
	defer l.mu.Unlock()

	// If already in cache, update and move to front.
	if existing, ok := l.cache[key]; ok {
		l.lruList.MoveToFront(existing.elem)
		existing.module.Close(context.Background())
		existing.module = module
		return
	}

	// Evict if at capacity.
	for l.lruList.Len() >= l.maxSize {
		l.evictLocked()
	}

	// Insert new entry.
	elem := l.lruList.PushFront(&pluginLRUEntry{key: key})
	l.cache[key] = &pluginCacheEntry{
		key:    key,
		module: module,
		elem:   elem,
	}
}

// cacheRemove removes an entry from the cache if present.
func (l *PluginLoader) cacheRemove(key pluginCacheKey) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if entry, ok := l.cache[key]; ok {
		l.lruList.Remove(entry.elem)
		delete(l.cache, key)
		entry.module.Close(context.Background())
	}
}

// evictLocked removes the least recently used entry from the cache.
// Must be called with l.mu held.
func (l *PluginLoader) evictLocked() {
	elem := l.lruList.Back()
	if elem == nil {
		return
	}
	le := elem.Value.(*pluginLRUEntry)
	l.lruList.Remove(elem)
	if entry, ok := l.cache[le.key]; ok {
		delete(l.cache, le.key)
		entry.module.Close(context.Background())
	}
}
