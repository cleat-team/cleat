//go:build cleat_s5k_fixture

package auth_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/auditlog"
)

func prepareDropAccessContender(t *testing.T, p *auditlog.Plugin, tenant uuid.UUID, path string) (uuid.UUID, func()) {
	t.Helper()
	id, timestamp := uuid.New(), time.Now().UTC()
	return id, func() {
		ctx, cancel := context.WithCancel(plugin.ForTenant(context.Background(), tenant))
		done := make(chan error, 1)
		go func() {
			done <- auditlog.AppendS5KFixtureAccess(ctx, p, tenant, id, path, timestamp)
		}()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("named access contender %s: %v", id, err)
			}
		})
	}
}
