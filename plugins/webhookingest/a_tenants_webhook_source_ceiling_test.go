package webhookingest

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
)

// TestWebhookIngestInitReadsTheSourceCeiling pins where the ceiling comes from:
// absent is 100, 0 is off, a negative value is refused at Init.
func TestWebhookIngestInitReadsTheSourceCeiling(t *testing.T) {
	cases := []struct {
		name    string
		cfg     string
		want    int64
		wantErr bool
	}{
		{"absent", ``, 100, false},
		{"empty object", `{}`, 100, false},
		{"explicit", `{"webhook_ingest_max_sources_per_tenant":7}`, 7, false},
		{"zero is off", `{"webhook_ingest_max_sources_per_tenant":0}`, 0, false},
		{"negative", `{"webhook_ingest_max_sources_per_tenant":-1}`, 0, true},
		{"ill-typed", `{"webhook_ingest_max_sources_per_tenant":"100"}`, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &Plugin{}
			env := &plugin.Environment{}
			if c.cfg != "" {
				env.Config = []byte(c.cfg)
			}
			err := p.Init(context.Background(), env)
			if c.wantErr {
				if err == nil || !strings.Contains(err.Error(), maxSourcesConfigKey) {
					t.Fatalf("Init() = %v, want an error naming %s", err, maxSourcesConfigKey)
				}
				// Fatal, not "disable the plugin": cmd/cleat-worker's
				// classifyPluginInitError starts the worker without webhook ingest
				// for any other error, the opposite of what setting a ceiling meant.
				if !errors.Is(err, plugin.ErrFatalMisconfiguration) {
					t.Fatalf("Init() = %v, want it to wrap plugin.ErrFatalMisconfiguration", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Init() = %v", err)
			}
			if p.maxSourcesPerTenant != c.want {
				t.Errorf("maxSourcesPerTenant = %d, want %d", p.maxSourcesPerTenant, c.want)
			}
		})
	}
}

// failingCountDB answers every QueryRow with an error and refuses everything else.
type failingCountDB struct{ plugin.PluginDB }

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

func (failingCountDB) Exec(context.Context, string, ...any) (int64, error) {
	return 0, errors.New("an INSERT reached a database whose count could not be read")
}

func (failingCountDB) QueryRow(context.Context, string, ...any) plugin.RowScanner {
	return errRow{errors.New("the count could not be read")}
}

// countingSecrets records Put calls.
type countingSecrets struct {
	plugin.Secrets
	puts int
}

func (c *countingSecrets) Put(context.Context, string, string) error { c.puts++; return nil }

// TestAnUncountableSourceListRefusesTheCreate: a count that cannot be read must
// not let the number grow, and must not store a secret for a source that is not
// created.
func TestAnUncountableSourceListRefusesTheCreate(t *testing.T) {
	secrets := &countingSecrets{}
	p := &Plugin{
		db:                  failingCountDB{},
		logger:              slog.New(slog.NewTextHandler(io.Discard, nil)),
		secrets:             secrets,
		maxSourcesPerTenant: 2,
	}
	req := httptest.NewRequest("POST", "/ingest/sources",
		strings.NewReader(`{"name":"s","source_type":"github","secret":"pin-secret-value"}`))
	req = req.WithContext(auth.WithTenantID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	p.handleCreateSource(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("create with an unreadable count got %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if secrets.puts != 0 {
		t.Errorf("secrets.Put was called %d time(s) for a refused create, want 0", secrets.puts)
	}
	if strings.Contains(rec.Body.String(), "pin-secret-value") {
		t.Error("the response echoes the secret")
	}
}
