// Package webhookingest receives inbound webhooks from external services
// (GitHub, Stripe, etc.), storing them for a workflow to claim. It manages
// webhook sources and events with tenant isolation, HMAC signature
// verification, and a workflow-callable await_webhook host function that
// claims a matching event through eventtriggers' correlated key-slot
// mechanism (cleat#2649). There is no push-delivery path -- retired in
// cleat#2689, see migrations.go v10 and CHANGELOG's UPGRADE NOTES.
package webhookingest

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/cleat-team/cleat/plugin"
)

func init() {
	plugin.Register(plugin.PluginInfo{
		Name:        "webhook-ingest",
		Version:     "0.1.0",
		Description: "Receive inbound webhooks for a workflow to claim",
		Author:      "cleat",
		Requires:    []string{"event-triggers"},
	}, func() plugin.Plugin {
		return &Plugin{}
	})
}

// New creates a new Plugin instance.
func New() plugin.Plugin {
	return &Plugin{}
}

// Plugin implements inbound webhook ingestion with source management,
// HMAC verification, and workflow-accessible event polling.
type Plugin struct {
	db      plugin.PluginDB
	mux     plugin.Dispatcher
	logger  *slog.Logger
	dialect plugin.Dialect
	config  Config
	env     *plugin.Environment
	secrets plugin.Secrets

	// maxSourcesPerTenant is the ceiling on a tenant's live (not soft-deleted)
	// webhook sources, resolved from Config by Init. 0 means no ceiling, which is
	// also what a Plugin that never ran Init (a struct literal in a test) has.
	maxSourcesPerTenant int64
}

// defaultMaxSourcesPerTenant is the ceiling when the config does not set one
// (cleat#5299). A choice, not a measurement of real tenants: it is far above a
// handful of integrations per tenant and far below a loop creating sources
// without end. An operator changes it with webhook_ingest_max_sources_per_tenant.
const defaultMaxSourcesPerTenant int64 = 100

// maxSourcesConfigKey is the --plugin-config key that sets the ceiling. It is
// prefixed because every plugin reads the same flat JSON blob.
const maxSourcesConfigKey = "webhook_ingest_max_sources_per_tenant"

// Config controls webhook-ingest plugin behaviour.
type Config struct {
	// MaxSourcesPerTenant caps the live webhook sources one tenant may have. Absent
	// means defaultMaxSourcesPerTenant, 0 means no ceiling, and a negative value is
	// refused at Init. It is a pointer so that absent and 0 differ.
	MaxSourcesPerTenant *int64 `json:"webhook_ingest_max_sources_per_tenant"`
}

// Info returns plugin metadata for discovery and documentation.
func (p *Plugin) Info() plugin.PluginInfo {
	return plugin.PluginInfo{
		Name:        "webhook-ingest",
		Version:     "0.1.0",
		Description: "Receive inbound webhooks for a workflow to claim",
		Author:      "cleat",
	}
}

// Init initializes the plugin with the given environment. It parses optional
// configuration and sets up internal state.
func (p *Plugin) Init(ctx context.Context, env *plugin.Environment) error {
	if env.Logger != nil {
		p.logger = env.Logger
	} else {
		p.logger = slog.Default()
	}

	p.db = env.DB
	p.mux = env.Mux
	p.env = env
	p.dialect = env.Dialect
	p.secrets = env.Secrets

	// Parse optional config.
	if len(env.Config) > 0 {
		if err := json.Unmarshal(env.Config, &p.config); err != nil {
			return fmt.Errorf("webhook-ingest: invalid config: %v: %w", err, plugin.ErrFatalMisconfiguration)
		}
	}

	p.maxSourcesPerTenant = defaultMaxSourcesPerTenant
	if m := p.config.MaxSourcesPerTenant; m != nil {
		if *m < 0 {
			return fmt.Errorf("webhook-ingest: invalid config: %s is %d, want 0 (no ceiling) or more: %w",
				maxSourcesConfigKey, *m, plugin.ErrFatalMisconfiguration)
		}
		p.maxSourcesPerTenant = *m
	}

	p.logger.Info("webhook-ingest: initialized", "max_sources_per_tenant", p.maxSourcesPerTenant)
	return nil
}
