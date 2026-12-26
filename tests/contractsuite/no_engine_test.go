package contractsuite

import (
	"os/exec"
	"strings"
	"testing"
)

func TestNoEngineImport(t *testing.T) {
	// -test includes the dependencies of this all-test package.
	out, err := exec.Command("go", "list", "-deps", "-test", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps -test .: %v\n%s", err, out)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatal("go list -deps -test . returned no dependencies")
	}
	for _, dep := range deps {
		if strings.HasPrefix(dep, "github.com/cleat-team/cleat/engine") {
			t.Fatalf("contract suite depends on %s", dep)
		}
	}
}
