package contractsuite

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestAReadOfAnotherTenantsRunIsRefused(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			if d.name == "mysql" {
				skipDialect(t, d, "MySQL is single-tenant by design: worker tenant provisioning refuses MySQL")
			}
			hardRequireDialect(t, d)
			wasm := buildGuest(t, "testdata/contractbasic", 1)
			w := startWorker(t, d, workerOpts{residentMaxRuns: -1})
			suffix := randomSuffix()
			org := hardProvision(t, d, hardOrgIDLine, "--create-org", "contract-org-"+suffix)
			tenantA := hardProvision(t, d, hardTenantIDLine, "--create-tenant", "contract-a-"+suffix, "--org", org)
			tenantB := hardProvision(t, d, hardTenantIDLine, "--create-tenant", "contract-b-"+suffix, "--org", org)
			ca := newClientForWorker(t, w.apiURL(""), mintKey(t, d, tenantA), w)
			cb := newClientForWorker(t, w.apiURL(""), mintKey(t, d, tenantB), w)

			nameA := "tenant-a-" + suffix
			idA := hardStartTenantRun(t, ca, w, nameA, wasm, tenantA)
			idB := hardStartTenantRun(t, cb, w, "tenant-b-"+suffix, wasm, tenantB)

			if status, _ := cb.get(t, idA); status != http.StatusNotFound {
				t.Fatalf("tenant B GET of tenant A run %s returned HTTP %d, want 404", idA, status)
			}
			if status, _, _, body := cb.start(t, nameA, map[string]string{"value": nameA}, startOpts{}); status != http.StatusNotFound {
				t.Fatalf("tenant B start of tenant A definition %s returned HTTP %d, want 404: %s", nameA, status, body)
			}
			hardRequireTenantList(t, cb, idB, idA)
			hardRequireTenantList(t, ca, idA, idB)
		})
	}
}

func hardStartTenantRun(t *testing.T, c *client, w *workerProc, name, wasm, tenantID string) string {
	t.Helper()
	if status, _ := c.deploy(t, name, wasm, ""); status != http.StatusCreated {
		t.Fatalf("tenant %s deploy returned HTTP %d, want 201", tenantID, status)
	}
	id := hardStart(t, c, name)
	hardWaitForDone(t, c, w, id, 30*time.Second)
	if status, run := c.get(t, id); status != http.StatusOK || run.ID != id || run.TenantID != tenantID {
		t.Fatalf("tenant %s GET of own run %s returned HTTP %d, id %q, tenant %q", tenantID, id, status, run.ID, run.TenantID)
	}
	return id
}

func hardRequireTenantList(t *testing.T, c *client, ownID, foreignID string) {
	t.Helper()
	status, runs := c.list(t)
	if status != http.StatusOK {
		t.Fatalf("list returned HTTP %d, want 200", status)
	}
	hasRun := func(id string) bool {
		return slices.ContainsFunc(runs, func(run runWire) bool { return run.ID == id })
	}
	if !hasRun(ownID) {
		t.Errorf("list omitted own run %s", ownID)
	}
	if hasRun(foreignID) {
		t.Errorf("list exposed foreign run %s", foreignID)
	}
}
