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

	Lineage     uuid.UUID `json:"-"`
	Destination uuid.UUID `json:"-"`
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
	Engines []*EngineTarget `json:"engine_targets"`
	Plugins []*PluginTarget `json:"plugin_targets"`

	engineByAlias map[string]*EngineTarget
	pluginByAlias map[string]*PluginTarget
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
