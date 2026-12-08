package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/tenantdrop"
)

// cleat#4823. uuid.Parse admits "{<id>}", a urn: prefix, 32 bare hex digits, upper case and any two
// characters wrapped round an id, so the drop-plan handler's string compare against the default tenant's id
// was passed by "{00000000-0000-0000-0000-000000000000}", and the tenant string handed to the store factory
// was whatever spelling the caller sent. The handler compares the PARSED id and hands the store the
// canonical spelling.

// recordingPlanFactory is planFactory that remembers the tenant string it was asked to open.
type recordingPlanFactory struct {
	planFactory
	opened *[]string
}

func (f recordingPlanFactory) OpenStore(ctx context.Context, tenant string, q ...string) (engine.WorkflowStore, io.Closer, error) {
	*f.opened = append(*f.opened, tenant)
	return f.planFactory.OpenStore(ctx, tenant, q...)
}

func dropPlanPath(tenantSegment string) string {
	return "/api/admin/tenants/" + url.PathEscape(tenantSegment) + "/drop-plan"
}

func TestADropPlanRefusesTheDefaultTenantInEverySpelling(t *testing.T) {
	z := engine.DefaultTenantUUID
	for name, in := range map[string]string{
		"canonical":       z,
		"braces":          "{" + z + "}",
		"backticks":       "`" + z + "`",
		"32 zeros":        strings.Repeat("0", 32),
		"urn":             "urn:uuid:" + z,
		"space-wrapped":   "x" + z + "?",
		"single-quoted":   "'" + z + "'",
		"hash-terminated": "`" + z + "#",
	} {
		f, fp, ps := planFixture(t)
		w := doBody(f.chainFixture, http.MethodGet, dropPlanPath(in), f.adminKey, ``)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "the default tenant cannot be dropped") {
			t.Errorf("%s (%q) = %d %s; want 400 the default tenant cannot be dropped", name, in, w.Code, strings.TrimSpace(w.Body.String()))
		}
		if fp.headerCalls != 0 || fp.factsCalls != 0 || ps.asked != 0 {
			t.Errorf("%s: reached DropPlanHeader %d, DropPlanFacts %d, the store %d times", name, fp.headerCalls, fp.factsCalls, ps.asked)
		}
	}
}

func TestADropPlanOpensTheTenantStoreWithTheCanonicalID(t *testing.T) {
	for name, in := range map[string]string{
		"canonical": planTenantID,
		"braces":    "{" + planTenantID + "}",
		"upper":     strings.ToUpper(planTenantID),
		"urn":       "urn:uuid:" + planTenantID,
	} {
		f, _, ps := planFixture(t)
		var opened []string
		f.api.factory = recordingPlanFactory{planFactory: planFactory{store: ps}, opened: &opened}
		w := doBody(f.chainFixture, http.MethodGet, dropPlanPath(in), f.adminKey, ``)
		if w.Code != http.StatusOK {
			t.Fatalf("%s (%q) = %d %s; want 200", name, in, w.Code, w.Body.String())
		}
		if len(opened) != 1 || opened[0] != planTenantID {
			t.Errorf("%s: the store was opened for %q; want exactly [%q]", name, opened, planTenantID)
		}
		var plan tenantdrop.Plan
		if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		if plan.TenantID != planTenantID || plan.Name != "acme" {
			t.Errorf("%s: plan identity = %+v; want tenant %q", name, plan, planTenantID)
		}
	}
}
