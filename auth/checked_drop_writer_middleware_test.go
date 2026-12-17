//go:build !cleat_s5k_fixture

package auth_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/plugins/auditlog"
)

func prepareDropAccessContender(t *testing.T, p *auditlog.Plugin, tenant uuid.UUID, path string) (uuid.UUID, func()) {
	t.Helper()
	recordDropAccess(p, tenant, path)
	return uuid.Nil, func() { runDropAuditWriter(t, p) }
}
