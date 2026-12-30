package schedulecoverage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/google/uuid"
)

// Dialects the mark routine exists for.
const (
	DialectPostgres  = "postgres"
	DialectSQLServer = "sqlserver"
)

// EngineTarget is one engine database in the operator's registry. Several aliases may
// name one lineage (a database renamed or reached under another name still resolves).
type EngineTarget struct {
	Aliases       []string `json:"aliases"`
	LineageID     string   `json:"lineage_id"`
	DestinationID string   `json:"destination_id"`
	Dialect       string   `json:"dialect"`
	// MarkWriterDSNEnv names the environment variable holding the mark-writer login's
	// connection string. The registry never holds the string itself.
	MarkWriterDSNEnv string `json:"mark_writer_dsn_env"`
	// PublisherDSNEnv names the variable holding the cleat_coverage_publisher login, and
	// ReaderDSNEnv the one holding a runtime-role login (SELECT on both evidence tables).
	// Both are optional: a lineage without them cannot be activated or recovered.
	PublisherDSNEnv string `json:"publisher_dsn_env,omitempty"`
	ReaderDSNEnv    string `json:"reader_dsn_env,omitempty"`
	// AdmissionTokenEnv names the variable holding the admission credential of workers
	// co-located with this lineage's database. Optional: a lineage without it admits no
	// worker. The registry never holds the credential itself.
	AdmissionTokenEnv string `json:"admission_token_env,omitempty"`
	// AncestorLineageIDs are the registered lineages this database was cloned or restored
	// from. They are declared by the operator, never discovered.
	AncestorLineageIDs []string `json:"ancestor_lineage_ids,omitempty"`

	Lineage     uuid.UUID   `json:"-"`
	Destination uuid.UUID   `json:"-"`
	Ancestors   []uuid.UUID `json:"-"`
}

// PluginTarget is one split plugin target.
type PluginTarget struct {
	Alias                  string `json:"alias"`
	DestinationID          string `json:"destination_id"`
	SchedulerDestinationID string `json:"scheduler_destination_id"`

	Destination uuid.UUID `json:"-"`
	Scheduler   uuid.UUID `json:"-"`
}

// Registry is the operator-authored alias table. It is read once at start.
type Registry struct {
	// DeploymentID is the deployment the permits this controller publishes belong to. It is
	// optional: without it the lifecycle routes refuse as not configured.
	DeploymentID string          `json:"deployment_id,omitempty"`
	Engines      []*EngineTarget `json:"engine_targets"`
	Plugins      []*PluginTarget `json:"plugin_targets"`

	Deployment uuid.UUID `json:"-"`

	engineByAlias   map[string]*EngineTarget
	engineByLineage map[uuid.UUID]*EngineTarget
	pluginByAlias   map[string]*PluginTarget
}

// LoadRegistry reads and validates the registry file.
func LoadRegistry(path string) (*Registry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("registry file is not readable")
	}
	return parseRegistry(data)
}

// parseRegistry validates registry JSON. Errors never quote a connection string.
func parseRegistry(data []byte) (*Registry, error) {
	var r Registry
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("registry is not valid: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("registry is not valid: data follows the registry object")
	}
	r.engineByAlias, r.pluginByAlias = map[string]*EngineTarget{}, map[string]*PluginTarget{}
	r.engineByLineage = map[uuid.UUID]*EngineTarget{}
	if r.DeploymentID != "" {
		var err error
		if r.Deployment, err = uuid.Parse(r.DeploymentID); err != nil || r.Deployment == uuid.Nil {
			return nil, errors.New("deployment_id is not a UUID")
		}
	}
	lineages := map[uuid.UUID]bool{}
	for i, t := range r.Engines {
		var err error
		if t.Lineage, err = uuid.Parse(t.LineageID); err != nil {
			return nil, fmt.Errorf("engine_targets[%d]: lineage_id is not a UUID", i)
		}
		if t.Destination, err = uuid.Parse(t.DestinationID); err != nil {
			return nil, fmt.Errorf("engine_targets[%d]: destination_id is not a UUID", i)
		}
		if t.Dialect != DialectPostgres && t.Dialect != DialectSQLServer {
			return nil, fmt.Errorf("engine_targets[%d]: dialect must be %q or %q", i, DialectPostgres, DialectSQLServer)
		}
		if t.MarkWriterDSNEnv == "" {
			return nil, fmt.Errorf("engine_targets[%d]: mark_writer_dsn_env is empty", i)
		}
		if lineages[t.Lineage] {
			return nil, fmt.Errorf("engine_targets[%d]: lineage_id %s appears twice", i, t.Lineage)
		}
		lineages[t.Lineage] = true
		r.engineByLineage[t.Lineage] = t
		if len(t.Aliases) == 0 {
			return nil, fmt.Errorf("engine_targets[%d]: aliases is empty", i)
		}
		for _, a := range t.Aliases {
			if a == "" {
				return nil, fmt.Errorf("engine_targets[%d]: empty alias", i)
			}
			if _, dup := r.engineByAlias[a]; dup {
				return nil, fmt.Errorf("alias %q is in the registry twice", truncate(a))
			}
			r.engineByAlias[a] = t
		}
	}
	if err := r.resolveAncestors(); err != nil {
		return nil, err
	}
	for i, p := range r.Plugins {
		var err error
		if p.Destination, err = uuid.Parse(p.DestinationID); err != nil {
			return nil, fmt.Errorf("plugin_targets[%d]: destination_id is not a UUID", i)
		}
		if p.Scheduler, err = uuid.Parse(p.SchedulerDestinationID); err != nil {
			return nil, fmt.Errorf("plugin_targets[%d]: scheduler_destination_id is not a UUID", i)
		}
		if p.Alias == "" {
			return nil, fmt.Errorf("plugin_targets[%d]: alias is empty", i)
		}
		if _, dup := r.pluginByAlias[p.Alias]; dup {
			return nil, fmt.Errorf("plugin alias %q is in the registry twice", truncate(p.Alias))
		}
		r.pluginByAlias[p.Alias] = p
	}
	if len(r.Engines) == 0 {
		return nil, errors.New("registry has no engine_targets")
	}
	return &r, nil
}

// Engine resolves an engine alias, or wraps ErrUnresolvedAlias naming it.
func (r *Registry) Engine(alias string) (*EngineTarget, error) {
	if t, ok := r.engineByAlias[alias]; ok {
		return t, nil
	}
	return nil, fmt.Errorf("engine alias %q: %w", truncate(alias), ErrUnresolvedAlias)
}

// Plugin resolves a plugin alias, or wraps ErrUnresolvedAlias naming it.
func (r *Registry) Plugin(alias string) (*PluginTarget, error) {
	if t, ok := r.pluginByAlias[alias]; ok {
		return t, nil
	}
	return nil, fmt.Errorf("plugin alias %q: %w", truncate(alias), ErrUnresolvedAlias)
}

// resolveAncestors parses every declared ancestor and refuses a lineage that names itself,
// an unregistered lineage, or a cycle. A clone's ancestry is evidence about which marks it
// must inherit, so an ancestor the controller cannot resolve is an error, not a guess.
func (r *Registry) resolveAncestors() error {
	for i, t := range r.Engines {
		seen := map[uuid.UUID]bool{}
		for _, raw := range t.AncestorLineageIDs {
			a, err := uuid.Parse(raw)
			if err != nil {
				return fmt.Errorf("engine_targets[%d]: ancestor_lineage_ids holds a value that is not a UUID", i)
			}
			if a == t.Lineage {
				return fmt.Errorf("engine_targets[%d]: ancestor_lineage_ids names the lineage itself", i)
			}
			if _, ok := r.engineByLineage[a]; !ok {
				return fmt.Errorf("engine_targets[%d]: ancestor_lineage_ids names %s, which is not a registered lineage", i, a)
			}
			if !seen[a] {
				seen[a] = true
				t.Ancestors = append(t.Ancestors, a)
			}
		}
	}
	for i, t := range r.Engines {
		if r.reaches(t.Lineage, t.Lineage, map[uuid.UUID]bool{}) {
			return fmt.Errorf("engine_targets[%d]: ancestor_lineage_ids form a cycle through %s", i, t.Lineage)
		}
	}
	return nil
}

// reaches reports whether target is among the ancestors, direct or not, of from.
func (r *Registry) reaches(from, target uuid.UUID, visited map[uuid.UUID]bool) bool {
	for _, a := range r.engineByLineage[from].Ancestors {
		if a == target {
			return true
		}
		if !visited[a] {
			visited[a] = true
			if r.reaches(a, target, visited) {
				return true
			}
		}
	}
	return false
}

// Lineage resolves a registered engine lineage.
func (r *Registry) Lineage(id uuid.UUID) (*EngineTarget, bool) {
	t, ok := r.engineByLineage[id]
	return t, ok
}

// AncestorsOf is every ancestor of a lineage, direct or not, in a stable order.
func (r *Registry) AncestorsOf(id uuid.UUID) []uuid.UUID {
	t, ok := r.engineByLineage[id]
	if !ok {
		return nil
	}
	seen := map[uuid.UUID]bool{}
	var out []uuid.UUID
	var walk func(*EngineTarget)
	walk = func(t *EngineTarget) {
		for _, a := range t.Ancestors {
			if !seen[a] {
				seen[a] = true
				out = append(out, a)
				walk(r.engineByLineage[a])
			}
		}
	}
	walk(t)
	return out
}
