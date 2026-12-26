package contractsuite

import (
	"context"
	"os/exec"
	"regexp"
	"testing"
	"time"
)

var (
	hardOrgIDLine    = regexp.MustCompile(`(?m)^Org ID: (\S+)$`)
	hardTenantIDLine = regexp.MustCompile(`(?m)^Tenant ID: (\S+)$`)
)

func hardProvision(t *testing.T, d dialect, idLine *regexp.Regexp, args ...string) string {
	t.Helper()
	requireWorker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	flags := append([]string{"--driver=" + d.name, "--db=" + ownerDSN(t, d)}, args...)
	cmd := exec.CommandContext(ctx, workerBinary, flags...)
	cmd.Dir = repoRoot(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v failed: %v\n%s", d.name, args, err, out)
	}
	match := idLine.FindSubmatch(out)
	if match == nil {
		t.Fatalf("%s %v output contained no ID matching %s:\n%s", d.name, args, idLine, out)
	}
	return string(match[1])
}
