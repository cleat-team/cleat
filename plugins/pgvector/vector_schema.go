package pgvector

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/cleat-team/cleat/plugin"
)

// The limits below are pgvector's own, measured on 0.8.1 in cleat#3890 (the
// PR body lists each) and quoted from its README for the versions not run.
const (
	// maxDimensions is the largest dimension the vector type accepts.
	maxDimensions = 16000
	// maxIndexedDimensions is the largest dimension an HNSW index accepts. A
	// collection above it still works, by sequential scan, and is refused by the
	// stored rows only at query time.
	maxIndexedDimensions = 2000
	// maxTopK is hnsw.ef_search's maximum, which search sets to max(top_k, 40).
	maxTopK = 1000
	// defaultEfSearch is pgvector's own default for hnsw.ef_search.
	defaultEfSearch = 40

	hnswMinVersion       = "0.5.0" // first release with HNSW
	iterativeScanVersion = "0.8.0" // first release with hnsw.iterative_scan

	// recheckEvery bounds how often a refused call looks at pg_extension again,
	// so an extension installed after boot is noticed without a restart and a
	// burst of refused calls costs one query.
	recheckEvery = 30 * time.Second
)

// vectorState is what the plugin last learned about the vector extension.
type vectorState struct {
	present bool
	version string // extversion, when present
	reason  string // why not, when absent: what a refusal says
	checked time.Time
}

// refreshVector reads pg_extension. When create is true (an operator configured
// pgvector), the extension is available to the server and not yet installed, it
// tries CREATE EXTENSION and tolerates the failure: a role that may not create
// extensions is the ordinary production case. Unconfigured, it only detects, so
// linking this plugin into every worker adds no database-wide C extension on an
// upgrade.
func (p *Plugin) refreshVector(ctx context.Context, create bool) {
	p.vecMu.Lock()
	p.vec.checked = time.Now()
	p.vecMu.Unlock()

	st := p.probeVector(ctx)
	if !st.present && st.reason == reasonAbsent && create && p.extensionAvailable(ctx) {
		if _, err := p.db.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS vector`); err != nil {
			p.log().Warn("pgvector: could not create the vector extension; ask a superuser to run CREATE EXTENSION vector",
				"error", err.Error())
			st.reason = reasonAbsent + fmt.Sprintf(" (CREATE EXTENSION vector failed: %v)", err)
		} else {
			st = p.probeVector(ctx)
		}
	}
	st.checked = time.Now()
	p.vecMu.Lock()
	p.vec = st
	p.vecMu.Unlock()
}

const reasonAbsent = "the extension is not installed"

func (p *Plugin) probeVector(ctx context.Context) vectorState {
	var version, schema string
	var onPath bool
	err := plugin.ScanRow(p.db.QueryRow(ctx, `
		SELECT e.extversion, n.nspname, n.nspname = ANY (current_schemas(true))
		FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
		WHERE e.extname = 'vector'
	`), &version, &schema, &onPath)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return vectorState{reason: reasonAbsent}
	case err != nil:
		return vectorState{reason: fmt.Sprintf("pg_extension could not be read: %v", err)}
	case !onPath:
		return vectorState{reason: fmt.Sprintf("the extension is installed in schema %q, which is not on this connection's search_path", schema)}
	}
	return vectorState{present: true, version: version}
}

func (p *Plugin) extensionAvailable(ctx context.Context) bool {
	var one int
	err := plugin.ScanRow(p.db.QueryRow(ctx, `SELECT 1 FROM pg_available_extensions WHERE name = 'vector'`), &one)
	return err == nil
}

func (p *Plugin) vectorPresent() bool {
	p.vecMu.Lock()
	defer p.vecMu.Unlock()
	return p.vec.present
}

func (p *Plugin) vectorReason() string {
	p.vecMu.Lock()
	defer p.vecMu.Unlock()
	return p.vec.reason
}

// requireVector returns the extension's version, or the readable refusal.
func (p *Plugin) requireVector(ctx context.Context) (string, error) {
	p.vecMu.Lock()
	st := p.vec
	p.vecMu.Unlock()
	if st.present {
		return st.version, nil
	}
	if time.Since(st.checked) >= recheckEvery {
		// A call, not Init: an index for what is found now waits for the next Init.
		p.refreshVector(ctx, false)
		p.vecMu.Lock()
		st = p.vec
		p.vecMu.Unlock()
		if st.present {
			return st.version, nil
		}
	}
	return "", errVectorUnavailable(st.reason)
}

// errVectorUnavailable is the one message every refused vector call carries.
func errVectorUnavailable(reason string) error {
	if reason == "" {
		reason = reasonAbsent
	}
	return fmt.Errorf("pgvector: the PostgreSQL \"vector\" extension is not usable in this database (%s); "+
		"install pgvector (>= %s) on the server and run CREATE EXTENSION vector, as a superuser or the database owner (cleat#3890)",
		reason, hnswMinVersion)
}

// extAtLeast compares dotted numeric versions: 0.10.0 is at least 0.8.0, which
// a string comparison gets backwards. An unparseable version is false.
func extAtLeast(have, want string) bool {
	h, ok1 := versionParts(have)
	w, ok2 := versionParts(want)
	if !ok1 || !ok2 {
		return false
	}
	for i := 0; i < len(h) || i < len(w); i++ {
		var a, b int
		if i < len(h) {
			a = h[i]
		}
		if i < len(w) {
			b = w[i]
		}
		if a != b {
			return a > b
		}
	}
	return true
}

func versionParts(v string) ([]int, bool) {
	parts := strings.Split(strings.TrimSpace(v), ".")
	out := make([]int, 0, len(parts))
	for _, s := range parts {
		// "0.8.0-dev": keep the leading digits of a component.
		end := 0
		for end < len(s) && s[end] >= '0' && s[end] <= '9' {
			end++
		}
		if end == 0 {
			return nil, false
		}
		n, err := strconv.Atoi(s[:end])
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, len(out) > 0
}

// sqlState is the SQLSTATE of a PostgreSQL error, or "".
func sqlState(err error) string {
	var pe *pq.Error
	if errors.As(err, &pe) {
		return string(pe.Code)
	}
	return ""
}

// dimensionMismatch matches pgvector's "expected 4 dimensions, not 3". pgvector
// reports that and its other data errors (NaN, infinity) with the same SQLSTATE
// 22000, so the state alone would turn an unrelated data error into a
// collection conflict (measured on 0.8.1, cleat#3890).
var dimensionMismatch = regexp.MustCompile(`expected \d+ dimensions`)

func isDimensionMismatch(err error) bool {
	return sqlState(err) == "22000" && dimensionMismatch.MatchString(err.Error())
}

// indexName is the per-collection index's name: 14 + 32 = 46 characters, under
// PostgreSQL's 63.
func indexName(id uuid.UUID) string {
	return "pgvector_hnsw_" + strings.ReplaceAll(id.String(), "-", "")
}

// indexSQL is the statement an operator runs, as the owner, when the runtime
// role cannot create the index itself. The uuid and the dimension are inlined
// (a uuid's string form and an int) so the partial predicate is provable at
// plan time.
func indexSQL(id uuid.UUID, dims int, concurrently bool) string {
	conc := ""
	if concurrently {
		conc = "CONCURRENTLY "
	}
	return fmt.Sprintf(`CREATE INDEX %sIF NOT EXISTS %s ON pgvector_embeddings USING hnsw ((embedding::vector(%d)) vector_cosine_ops) WHERE collection_id = '%s'`,
		conc, indexName(id), dims, id)
}

// startIndexBuild runs buildIndexes off the boot path: Init is synchronous on
// worker start, and an HNSW build over a large collection takes minutes.
func (p *Plugin) startIndexBuild(done <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	p.indexesDone = finished
	// Both goroutines recover: a panic in a background goroutine kills the worker
	// PROCESS and every in-flight workflow with it
	// (TestEveryStartedGoroutineIsRecovered, cleat#1769). The channel is closed by
	// a defer INSIDE the recovered function, so a panic still releases anything
	// waiting on indexesDone.
	go func() {
		plugin.RecoverGoroutine("pgvector", nil, func() {
			defer close(finished)
			defer cancel()
			if done != nil {
				stop := make(chan struct{})
				defer close(stop)
				go func() {
					plugin.RecoverGoroutine("pgvector", nil, func() {
						select {
						case <-done:
							cancel()
						case <-stop:
						}
					})
				}()
			}
			p.buildIndexes(ctx)
		})
	}()
}

// buildIndexes builds one HNSW cosine index per collection, one at a time (one
// maintenance_work_mem per worker), CONCURRENTLY so writes continue.
func (p *Plugin) buildIndexes(ctx context.Context) {
	version := p.vecVersion()
	if !extAtLeast(version, hnswMinVersion) {
		p.log().Warn("pgvector: no HNSW index: the extension is older than the first release with HNSW",
			"extversion", version, "needs", hnswMinVersion)
		return
	}
	type coll struct {
		id   uuid.UUID
		name string
		dims int
	}
	var colls []coll
	rows, err := p.db.Query(ctx, `SELECT id, name, dimensions FROM pgvector_collections ORDER BY name`)
	if err != nil {
		p.log().Warn("pgvector: index build could not list collections", "error", err.Error())
		return
	}
	for rows.Next() {
		var c coll
		if err := plugin.ScanRow(rows, &c.id, &c.name, &c.dims); err != nil {
			p.log().Warn("pgvector: index build could not read a collection", "error", err.Error())
			break
		}
		colls = append(colls, c)
	}
	_ = rows.Close()

	for _, c := range colls {
		if ctx.Err() != nil {
			return
		}
		switch {
		case c.dims < 1 || c.dims > maxDimensions:
			p.log().Warn("pgvector: no index for a collection whose stored dimensions are out of range; calls naming it are refused",
				"collection", c.name, "dimensions", c.dims)
		case c.dims > maxIndexedDimensions:
			p.log().Info("pgvector: no HNSW index: more dimensions than an HNSW index accepts; searches scan the collection",
				"collection", c.name, "dimensions", c.dims, "limit", maxIndexedDimensions)
		default:
			p.ensureIndex(ctx, c.id, c.name, c.dims)
		}
	}
}

func (p *Plugin) vecVersion() string {
	p.vecMu.Lock()
	defer p.vecMu.Unlock()
	return p.vec.version
}

// ensureIndex brings one collection's index to a valid state:
//   - a valid index of the name exists: nothing to do;
//   - an invalid one (a cancelled or failed build; CREATE INDEX IF NOT EXISTS
//     would skip it forever): left alone if a build on it is in progress, else
//     dropped and rebuilt, with a WARN because a build cancelled by shutdown
//     restarts from scratch;
//   - none: built.
//
// The existence check comes BEFORE the CREATE on purpose. Measured on 0.8.1: a
// second CREATE INDEX CONCURRENTLY IF NOT EXISTS issued mid-build reports
// "skipping" and still deadlocks with the first, which is killed and leaves an
// invalid index. So two workers booting together can lose one build to the
// other; the next Init finds it invalid and idle and repairs it.
func (p *Plugin) ensureIndex(ctx context.Context, id uuid.UUID, name string, dims int) {
	idx := indexName(id)
	var valid bool
	err := plugin.ScanRow(p.db.QueryRow(ctx,
		`SELECT indisvalid FROM pg_index WHERE indexrelid = to_regclass($1)`, idx), &valid)
	switch {
	case err == nil && valid:
		return
	case err == nil:
		var building int
		if err := plugin.ScanRow(p.db.QueryRow(ctx,
			`SELECT count(*) FROM pg_stat_progress_create_index WHERE index_relid = to_regclass($1)`, idx), &building); err != nil {
			// Cannot tell whether another worker is building it, and dropping an
			// index that is being built is the deadlock this check avoids: the
			// next boot repairs it.
			p.log().Warn("pgvector: could not tell whether the invalid index is being built; leaving it for the next start",
				"collection", name, "index", idx, "error", err.Error())
			return
		} else if building > 0 {
			return
		}
		p.log().Warn("pgvector: an earlier index build did not finish (a build cancelled by shutdown restarts from scratch, "+
			"so one longer than the time between deploys never completes); dropping it and building again",
			"collection", name, "index", idx)
		if _, err := p.db.Exec(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+idx); err != nil {
			p.log().Warn("pgvector: could not drop the invalid index", "collection", name, "index", idx, "error", err.Error())
			return
		}
	case !errors.Is(err, sql.ErrNoRows):
		p.log().Warn("pgvector: could not read the index state", "collection", name, "error", err.Error())
		return
	}

	_, err = p.db.Exec(ctx, indexSQL(id, dims, true))
	switch {
	case err == nil:
		p.log().Info("pgvector: HNSW index built", "collection", name, "index", idx, "dimensions", dims)
	case sqlState(err) == "42P07" || sqlState(err) == "23505":
		// Lost the race to another worker: the index exists.
	case sqlState(err) == "42501":
		p.log().Warn("pgvector: this role cannot create the index; searches on this collection scan it until an owner runs the statement",
			"collection", name, "sql", indexSQL(id, dims, false))
	case isDimensionMismatch(err):
		// A failed concurrent build leaves an invalid index behind.
		_, _ = p.db.Exec(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+idx)
		p.setConflict(name, fmt.Sprintf("stored rows do not all have %d dimensions: %v", dims, err))
	case ctx.Err() != nil:
		// Shutdown: the next Init repairs the invalid index.
	default:
		p.log().Warn("pgvector: index build failed", "collection", name, "index", idx, "error", err.Error())
	}
}
