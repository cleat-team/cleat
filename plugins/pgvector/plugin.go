package pgvector

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/cleat-team/cleat/plugin"
)

func init() {
	plugin.Register(plugin.PluginInfo{
		Name:        "pgvector",
		Version:     "0.1.0",
		Description: "Vector similarity search via pgvector for cleat durable execution engine",
		Author:      "cleat",
	}, func() plugin.Plugin { return &Plugin{} })
}

// New creates a new Plugin instance.
func New() plugin.Plugin {
	return &Plugin{}
}

// Plugin implements vector similarity search using the pgvector PostgreSQL
// extension. Workflows can store and query embedding vectors with metadata.
//
// It is linked into cmd/cleat-worker and therefore runs Init on every worker,
// whatever its database: on a PostgreSQL without the extension the plugin
// registers and its vector calls refuse readably; on MySQL or SQL Server every
// call refuses. See vector_schema.go.
type Plugin struct {
	db      plugin.PluginDB
	mux     plugin.Dispatcher
	logger  *slog.Logger
	config  Config
	dialect plugin.Dialect // "" means PostgreSQL: tests build &Plugin{db: ...} directly

	// vecMu guards vec and conflicts.
	vecMu sync.Mutex
	vec   vectorState
	// conflicts maps a collection name to why it is refused until restart: a
	// configured dimension that differs from the stored one, or stored rows that
	// cannot hold the configured dimension.
	conflicts map[string]string

	// indexesDone is closed when the background index build finishes. Nil when
	// no build was started. Tests wait on it.
	indexesDone chan struct{}
	// iterativeScanOff is a TEST field: it leaves hnsw.iterative_scan unset so a
	// test can measure what the setting buys.
	iterativeScanOff bool
}

// CollectionConfig is one collection an operator configures.
type CollectionConfig struct {
	Name              string `json:"name"`
	Dimensions        int    `json:"dimensions,omitempty"`         // 0 means Config.Dimensions
	EmbeddingProvider string `json:"embedding_provider,omitempty"` // "" means Config.EmbeddingProvider
	EmbeddingModel    string `json:"embedding_model,omitempty"`    // "" means Config.EmbeddingModel
}

// Config controls pgvector plugin behavior.
type Config struct {
	EmbeddingProvider string `json:"embedding_provider"` // embedding provider name (e.g., "openai")
	EmbeddingModel    string `json:"embedding_model"`    // embedding model name (e.g., "text-embedding-3-small")
	Dimensions        int    `json:"dimensions"`         // vector dimensions (default 1536)
	DefaultCollection string `json:"default_collection"` // default collection to create on init (optional)
	// Collections are further collections to create on init, each with its own
	// dimensions. DefaultCollection, when set, is one more entry using the
	// top-level Dimensions. Collections are operator configuration, not a host
	// call: they are global to the deployment and each needs an index (DDL).
	Collections []CollectionConfig `json:"collections,omitempty"`
}

// configured reports whether an operator asked for pgvector, which is what
// permits Init to create the extension.
func (c Config) configured() bool {
	return c.DefaultCollection != "" || len(c.Collections) > 0
}

// collectionConfigs is every collection the config names, defaults applied.
func (c Config) collectionConfigs() []CollectionConfig {
	var out []CollectionConfig
	add := func(cc CollectionConfig) {
		if cc.Dimensions == 0 {
			cc.Dimensions = c.Dimensions
		}
		if cc.EmbeddingProvider == "" {
			cc.EmbeddingProvider = c.EmbeddingProvider
		}
		if cc.EmbeddingModel == "" {
			cc.EmbeddingModel = c.EmbeddingModel
		}
		out = append(out, cc)
	}
	if c.DefaultCollection != "" {
		add(CollectionConfig{Name: c.DefaultCollection})
	}
	for _, cc := range c.Collections {
		add(cc)
	}
	return out
}

// Info returns plugin metadata for discovery and documentation.
func (p *Plugin) Info() plugin.PluginInfo {
	return plugin.PluginInfo{
		Name:        "pgvector",
		Version:     "0.1.0",
		Description: "Vector similarity search via pgvector for cleat durable execution engine",
		Author:      "cleat",
	}
}

// Init initializes the plugin with the given environment. It parses optional
// configuration, detects the pgvector extension (creating it only when the
// operator configured a collection), records the configured collections, and
// starts the background index build. It never fails because the extension is
// missing: the worker must boot, and the vector calls refuse readably instead.
func (p *Plugin) Init(ctx context.Context, env *plugin.Environment) error {
	if env.Logger != nil {
		p.logger = env.Logger
	} else {
		p.logger = slog.Default()
	}

	p.db = env.DB
	p.mux = env.Mux
	p.dialect = env.Dialect

	// Set defaults.
	p.config.Dimensions = 1536

	// Parse config. If no config provided, use safe defaults.
	if len(env.Config) > 0 {
		if err := json.Unmarshal(env.Config, &p.config); err != nil {
			return fmt.Errorf("pgvector: invalid config: %w", err)
		}
	}
	if err := p.validateConfig(); err != nil {
		return err
	}

	// pgvector is PostgreSQL only. The plugin is linked into every worker, so on
	// MySQL and SQL Server Init issues NO statement (its migrations were
	// recorded without running, plugin/migration.go) and every call refuses.
	if err := p.refuseDialect(); err != nil {
		p.logger.Info("pgvector: not available on this database", "dialect", string(p.dialect))
		return nil
	}
	if p.db == nil {
		return fmt.Errorf("pgvector: no database handle (Environment.DB is nil); pgvector needs a PostgreSQL database")
	}

	p.refreshVector(ctx, p.config.configured())

	// Collections need no extension: embeddings are REAL[].
	for _, cc := range p.config.collectionConfigs() {
		if err := p.ensureCollection(ctx, cc); err != nil {
			return err
		}
	}

	if p.vectorPresent() {
		p.startIndexBuild(env.Done)
	} else {
		p.logger.Info("pgvector: the vector extension is not available; vector search and embedding writes will refuse until it is installed",
			"reason", p.vectorReason())
	}

	p.logger.Info("pgvector: initialized",
		"dimensions", p.config.Dimensions,
		"embedding_provider", p.config.EmbeddingProvider,
		"embedding_model", p.config.EmbeddingModel,
		"default_collection", p.config.DefaultCollection,
		"collections", len(p.config.Collections),
		"vector_extension", p.vectorPresent(),
	)
	return nil
}

func (p *Plugin) validateConfig() error {
	if d := p.config.Dimensions; d < 1 || d > maxDimensions {
		return fmt.Errorf("pgvector: invalid config: dimensions %d is outside 1..%d", d, maxDimensions)
	}
	seen := map[string]bool{}
	if p.config.DefaultCollection != "" {
		seen[p.config.DefaultCollection] = true
	}
	for i, cc := range p.config.Collections {
		if cc.Name == "" {
			return fmt.Errorf("pgvector: invalid config: collections[%d] has no name", i)
		}
		if seen[cc.Name] {
			return fmt.Errorf("pgvector: invalid config: collection %q is named twice", cc.Name)
		}
		seen[cc.Name] = true
		if cc.Dimensions != 0 && (cc.Dimensions < 1 || cc.Dimensions > maxDimensions) {
			return fmt.Errorf("pgvector: invalid config: collection %q dimensions %d is outside 1..%d",
				cc.Name, cc.Dimensions, maxDimensions)
		}
	}
	return nil
}

// ensureCollection inserts the collection if absent and compares what is
// stored with what the config says. A difference is recorded as a conflict
// that refuses the collection, not the worker: the INSERT's ON CONFLICT DO
// NOTHING used to ignore the configured value silently.
func (p *Plugin) ensureCollection(ctx context.Context, cc CollectionConfig) error {
	if _, err := p.db.Exec(ctx, `
		INSERT INTO pgvector_collections (name, dimensions, embedding_provider, embedding_model)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (name) DO NOTHING
	`, cc.Name, cc.Dimensions, cc.EmbeddingProvider, cc.EmbeddingModel); err != nil {
		return fmt.Errorf("pgvector: create collection %q: %w", cc.Name, err)
	}
	var stored int
	err := plugin.ScanRow(p.db.QueryRow(ctx,
		`SELECT dimensions FROM pgvector_collections WHERE name = $1`, cc.Name), &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pgvector: read collection %q: %w", cc.Name, err)
	}
	switch {
	case stored < 1 || stored > maxDimensions:
		p.setConflict(cc.Name, fmt.Sprintf("its stored dimensions are %d, outside 1..%d", stored, maxDimensions))
	case stored != cc.Dimensions:
		p.setConflict(cc.Name, fmt.Sprintf("the configuration says %d dimensions but the stored collection has %d; "+
			"change the configuration back to %d, or drop the collection's rows and the collection to start again",
			cc.Dimensions, stored, stored))
	}
	return nil
}

func (p *Plugin) setConflict(name, why string) {
	p.vecMu.Lock()
	if p.conflicts == nil {
		p.conflicts = map[string]string{}
	}
	p.conflicts[name] = why
	p.vecMu.Unlock()
	p.log().Warn("pgvector: collection refused until restart", "collection", name, "reason", why)
}

func (p *Plugin) conflictFor(name string) (string, bool) {
	p.vecMu.Lock()
	defer p.vecMu.Unlock()
	why, ok := p.conflicts[name]
	return why, ok
}

// log returns the plugin's logger, tolerating a Plugin built without Init.
func (p *Plugin) log() *slog.Logger {
	if p.logger != nil {
		return p.logger
	}
	return slog.Default()
}

// refuseDialect returns the refusal every host function starts with. "" is
// PostgreSQL, the dialect this plugin is written for.
func (p *Plugin) refuseDialect() error {
	switch p.dialect {
	case "", plugin.DialectPostgres:
		return nil
	}
	return fmt.Errorf("pgvector: requires PostgreSQL; this worker's database is %s", p.dialect)
}
