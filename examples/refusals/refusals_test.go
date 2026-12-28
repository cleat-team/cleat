// Package refusals_test runs the static half of the refusal examples (cleat#5316): the rows of entries 02-05, which need no database and
// no worker. The database-backed entries (01 and 06-10) are run by `./run.sh --all`, which starts a scratch PostgreSQL container and a
// local worker; they are not run here, because a worker process and a container lifecycle inside a test are out of proportion for a
// directory of examples.
//
// The example sources live under testdata/ directories, so `go build ./...` and `go vet ./...` in this module never compile them: entry
// 05's example must not compile at all. This test is what notices an example that stops refusing, or that starts refusing for another
// reason, because the runner checks each row's exit status AND a literal fragment of the message.
//
// Run it with -count=1. The examples are opened by the runner's child processes, not by this test, so go's test cache does not see an
// edit to them and would report a stale `ok (cached)`.
package refusals_test

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	resultLine  = regexp.MustCompile(`(?m)^RESULT: (\d+) as documented, 0 not as documented, 0 unmeasured, 0 declared unmeasured, of (\d+) rows$`)
	verdictLine = regexp.MustCompile(`(?m)^VERDICT (\d\d)/\S+: AS DOCUMENTED$`)
)

// TestTheRefusalExamplesRunnerFindsEveryStaticRowAsDocumented runs `run.sh --static` and requires that every row it ran was as documented.
// There is no t.Skip: a missing toolchain is a failure that names the missing precondition in the runner's own output, not a green that
// measured nothing.
func TestTheRefusalExamplesRunnerFindsEveryStaticRowAsDocumented(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, "bash", "run.sh", "--static")
	// A directory of this test's own, so two runs never share (or reuse) a built binary.
	cmd.Env = append(os.Environ(), "REFUSALS_BIN="+t.TempDir())
	out, err := cmd.CombinedOutput()
	output := string(out)
	// The whole output, never a filtered grep: a build failure or an UNMEASURED reason has to be readable here.
	dump := func() { t.Logf("the runner's whole output:\n%s", output) }

	// (a) exit status 0: not 1 (a row not as documented) and not 2 (a row that could not be measured).
	if err != nil {
		dump()
		t.Fatalf("run.sh --static: %v (exit 1 means a row is not as documented, exit 2 that one could not be measured)", err)
	}

	// (b) the summary line, with its denominator, and 0 not as documented and 0 unmeasured.
	m := resultLine.FindStringSubmatch(output)
	if m == nil {
		dump()
		t.Fatalf("no RESULT line reading `0 not as documented, 0 unmeasured, 0 declared unmeasured`")
	}
	documented, _ := strconv.Atoi(m[1])
	rows, _ := strconv.Atoi(m[2])
	if documented != rows || rows == 0 {
		dump()
		t.Fatalf("RESULT says %d as documented of %d rows", documented, rows)
	}

	// (c) the summary agrees with the verdict lines it summarises. This is self-consistency, not a census.
	verdicts := verdictLine.FindAllStringSubmatch(output, -1)
	if len(verdicts) != rows {
		dump()
		t.Fatalf("RESULT counts %d rows but %d lines read `VERDICT <entry>/<row>: AS DOCUMENTED`", rows, len(verdicts))
	}

	// (d) every static entry appears at least once, so a row dropped from run.sh fails here rather than passing on the rows left.
	seen := map[string]int{}
	for _, v := range verdicts {
		seen[v[1]]++
	}
	var missing []string
	for _, entry := range []string{"02", "03", "04", "05"} {
		if seen[entry] == 0 {
			missing = append(missing, entry)
		}
	}
	if len(missing) > 0 {
		dump()
		t.Fatalf("no row ran for entr(y/ies) %s", strings.Join(missing, ", "))
	}
}
