//go:build cleat_s5k_fixture

package auditlog

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// AppendS5KFixtureAccess appends an access event with a known ID and timestamp
// through the same writer as queued HTTP audit records. ctx must carry tenant.
func AppendS5KFixtureAccess(ctx context.Context, p *Plugin, tenant, id uuid.UUID, path string, ts time.Time) error {
	return p.appendChained(ctx, chainEvent{
		tenantID: tenant, id: id, ts: ts, stream: streamAccess,
		method: http.MethodPost, path: path, statusCode: http.StatusNoContent,
	})
}
