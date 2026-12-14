package contractsuite

import (
	"os"
	"strings"
	"testing"
)

// The stub tier (cleat#5003) is a second implementation run against this suite.
// It is active only when CLEAT_CONTRACT_STUB_WORKER names a stub-worker binary;
// no CI job sets it, so CI runs exactly the three dialects it ran before.
const stubWorkerEnv = "CLEAT_CONTRACT_STUB_WORKER"

func init() {
	if os.Getenv(stubWorkerEnv) != "" {
		contractDialects = append(contractDialects, dialect{name: "stub", env: stubWorkerEnv})
		databases["stub"] = &scratch{}
	}
}

// stubMeasured is the spike's five scenarios.
var stubMeasured = map[string]bool{
	"TestStartWorkflowAndReadItsResult":        true,
	"TestASignalWakesASuspendedWorkflow":       true,
	"TestADurableTimerFires":                   true,
	"TestAReadOfAnotherTenantsRunIsRefused":    true,
	"TestAnIdempotentRestartReturnsTheSameRun": true,
}

var stubUnmeasuredReasons = map[string]string{
	"TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere": "needs two workers sharing one store and a reclaim of a held run; the stub has one worker loop and no leases",
	"TestARedeployOfANewVersionWhileARunIsInFlight":        "needs an in-flight run pinned to its version across a redeploy; the stub does not implement version pinning",
	"TestAChildWorkflowCompletes":                          "needs the child-workflow host calls; the stub implements none",
	"TestAStepErrorSurfacesInTheRunsResult":                "needs service calls through the bench service URL; the stub makes no outbound calls",
	"TestACancelledRunReportsCancelled":                    "needs the cancel route and cancellation; the stub implements neither",
	"TestTheSuitesRoutesAreDocumented":                     "needs an OpenAPI document; serving one would claim routes the stub does not serve",
}

// stubGate reports a scenario outside the spike's five as unmeasured, with its
// reason, through the suite's existing skipDialect. It changes no assertion.
func stubGate(t *testing.T, d dialect) {
	t.Helper()
	top, _, _ := strings.Cut(t.Name(), "/")
	if stubMeasured[top] {
		return
	}
	reason, ok := stubUnmeasuredReasons[top]
	if !ok {
		reason = "outside the stub tier spike's five scenarios (cleat#5003)"
	}
	skipDialect(t, d, "UNMEASURED on the stub tier: "+reason)
}

// binaryFor is the worker binary a dialect's scenarios exec.
func binaryFor(d dialect) string {
	if d.name == "stub" {
		return os.Getenv(stubWorkerEnv)
	}
	return workerBinary
}

// prepareStubScratch is the stub's "scratch database": one data directory, which
// is both the owner and the serve location.
func prepareStubScratch(t *testing.T, d dialect, db *scratch) {
	t.Helper()
	dir, err := os.MkdirTemp(buildDir, "stub-data-")
	if err != nil {
		t.Fatal(err)
	}
	db.owner, db.serve = dir, dir
	runWorkerMode(t, d, dir, "--migrate-only")
}
