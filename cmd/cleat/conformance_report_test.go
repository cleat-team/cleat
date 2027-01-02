package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/contract"
	deploycapabilities "github.com/cleat-team/cleat/deploy/capabilities"
	"github.com/cleat-team/cleat/tests/contractsuite/capabilitytags"
)

// A tiny stream builder for `go test -json` output.
type confStream struct{ b strings.Builder }

func (s *confStream) raw(line string) *confStream { s.b.WriteString(line + "\n"); return s }
func (s *confStream) ev(action, test string) *confStream {
	if test == "" {
		return s.raw(fmt.Sprintf(`{"Action":%q,"Package":%q}`, action, confSuitePackage))
	}
	return s.raw(fmt.Sprintf(`{"Action":%q,"Package":%q,"Test":%q}`, action, confSuitePackage, test))
}
func (s *confStream) start() *confStream         { return s.ev("start", "") }
func (s *confStream) final(a string) *confStream { return s.ev(a, "") }
func (s *confStream) output(test, text string) *confStream {
	return s.raw(fmt.Sprintf(`{"Action":"output","Package":%q,"Test":%q,"Output":%q}`, confSuitePackage, test, text))
}

// pass records run+pass for each name.
func (s *confStream) pass(names ...string) *confStream {
	for _, n := range names {
		s.ev("run", n).ev("pass", n)
	}
	return s
}
func (s *confStream) skip(names ...string) *confStream {
	for _, n := range names {
		s.ev("run", n).ev("skip", n)
	}
	return s
}
func (s *confStream) fail(names ...string) *confStream {
	for _, n := range names {
		s.ev("run", n).ev("fail", n)
	}
	return s
}

const (
	timerT  = "TestADurableTimerFires"
	signalT = "TestASignalWakesASuspendedWorkflow"
	crashT  = "TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere"
	idemT   = "TestAnIdempotentRestartReturnsTheSameRun"
)

type confRun struct {
	code           int
	stdout, stderr string
}

func writeForm(t *testing.T, ids ...string) string {
	t.Helper()
	reg, err := contract.Load()
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "schema_version: 1\ndeployment_tier: test\nimplementation: test\nregistry_version: %d\ncapabilities:\n", reg.RegistryVersion)
	for _, id := range ids {
		fmt.Fprintf(&sb, "  - %s\n", id)
	}
	p := filepath.Join(t.TempDir(), "form.yaml")
	if err := os.WriteFile(p, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func runReport(t *testing.T, stream *confStream, args ...string) confRun {
	t.Helper()
	p := filepath.Join(t.TempDir(), "results.jsonl")
	if err := os.WriteFile(p, []byte(stream.b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := runConformanceReport(append([]string{"--results", p}, args...), strings.NewReader(""), &out, &errb)
	return confRun{code, out.String(), errb.String()}
}

// row finds the report line for an id in a section of stdout.
func (r confRun) inSection(section, id string) (string, bool) {
	cur := ""
	for _, l := range strings.Split(r.stdout, "\n") {
		if l != "" && !strings.HasPrefix(l, " ") && !strings.Contains(l, ":  ") {
			cur = l
			continue
		}
		if cur == section && strings.Contains(l, " "+id+" ") {
			return l, true
		}
	}
	return "", false
}

func (r confRun) want(t *testing.T, code int, section, id string) {
	t.Helper()
	if r.code != code {
		t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", r.code, code, r.stdout, r.stderr)
	}
	if section != "" {
		if _, ok := r.inSection(section, id); !ok {
			t.Fatalf("%s is not in the %q section\nstdout:\n%s", id, section, r.stdout)
		}
	}
}

func TestAnIDNoScenarioCarriesIsUnmeasured(t *testing.T) {
	form := writeForm(t, "call.cleat_fetch", "call.cleat_now")
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	r := runReport(t, s, "--deployment-tier", form)
	r.want(t, 0, "unmeasured", "call.cleat_fetch")
	if l, _ := r.inSection("unmeasured", "call.cleat_fetch"); !strings.Contains(l, confReasonNoTag) {
		t.Fatalf("reason: %q", l)
	}
	r.want(t, 0, "demonstrated", "call.cleat_now")
}

func TestAPassingCarrierDemonstratesItsID(t *testing.T) {
	form := writeForm(t, "call.cleat_sleep")
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	r := runReport(t, s, "--deployment-tier", form)
	r.want(t, 0, "demonstrated", "call.cleat_sleep")
	if l, _ := r.inSection("demonstrated", "call.cleat_sleep"); !strings.Contains(l, "postgres") {
		t.Fatalf("dialects: %q", l)
	}
}

func TestAFailedCarrierMakesItsIDFailed(t *testing.T) {
	// call.cleat_sleep is carried by the timer (fails on postgres) and the crash scenario (passes on mysql).
	form := writeForm(t, "call.cleat_sleep")
	s := new(confStream).start().
		fail(timerT+"/postgres", timerT).
		pass(crashT+"/mysql/released", crashT+"/mysql/held", crashT+"/mysql", crashT).
		final("fail")
	r := runReport(t, s, "--deployment-tier", form)
	r.want(t, 1, "failed", "call.cleat_sleep")
	if _, ok := r.inSection("demonstrated", "call.cleat_sleep"); ok {
		t.Fatal("a failed id was also reported demonstrated")
	}
	if !strings.Contains(r.stderr, "FAILED: 1 failing leaf test(s)") {
		t.Fatalf("stderr: %s", r.stderr)
	}
}

func TestRequireDemonstratedTurnsUnmeasuredIntoExitTwo(t *testing.T) {
	form := writeForm(t, "call.cleat_fetch", "call.cleat_now")
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 0 {
		t.Fatalf("without the flag: exit %d, want 0\n%s", r.code, r.stderr)
	}
	r := runReport(t, s, "--deployment-tier", form, "--require-demonstrated")
	if r.code != 2 || !strings.HasPrefix(r.stderr, "NOT DEMONSTRATED:") {
		t.Fatalf("with the flag: exit %d stderr %q, want 2 and NOT DEMONSTRATED:", r.code, r.stderr)
	}
	// Control: every id demonstrated, flag set, exit 0.
	form = writeForm(t, "call.cleat_now")
	if r := runReport(t, s, "--deployment-tier", form, "--require-demonstrated"); r.code != 0 {
		t.Fatalf("all demonstrated: exit %d\n%s", r.code, r.stderr)
	}
}

func TestAnIntermediatePassOverSkippedLeavesDemonstratesNothing(t *testing.T) {
	// The crash row has cases: a postgres pass over skipped cases is not evidence.
	form := writeForm(t, "call.cleat_call")
	s := new(confStream).start().
		ev("run", crashT).ev("run", crashT+"/postgres").
		skip(crashT+"/postgres/released", crashT+"/postgres/held").
		ev("pass", crashT+"/postgres").ev("pass", crashT).
		pass(timerT+"/postgres", timerT).final("pass")
	r := runReport(t, s, "--deployment-tier", form)
	r.want(t, 0, "unmeasured", "call.cleat_call")
	if l, _ := r.inSection("unmeasured", "call.cleat_call"); !strings.Contains(l, confReasonNotRun) {
		t.Fatalf("reason: %q", l)
	}
}

func TestATopLevelPassOverSkippedSubtestsDemonstratesNothing(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().ev("run", timerT).skip(timerT+"/postgres", timerT+"/mysql").ev("pass", timerT).
		pass(signalT+"/postgres", signalT).final("pass")
	runReport(t, s, "--deployment-tier", form).want(t, 0, "unmeasured", "call.cleat_now")
}

func TestAFilteredTopLevelParentDemonstratesNothing(t *testing.T) {
	// -run 'TestADurableTimerFires/nosuch': the parent passes and no child starts.
	form := writeForm(t, "call.cleat_now", "call.cleat_await_signals")
	s := new(confStream).start().pass(timerT).pass(signalT+"/postgres", signalT).final("pass")
	r := runReport(t, s, "--deployment-tier", form, "--require-demonstrated")
	r.want(t, 2, "unmeasured", "call.cleat_now")
	if _, ok := r.inSection("demonstrated", "call.cleat_await_signals"); !ok {
		t.Fatalf("control: the signal id should be demonstrated\n%s", r.stdout)
	}
	if !strings.HasPrefix(r.stderr, "NOT DEMONSTRATED:") {
		t.Fatalf("stderr: %s", r.stderr)
	}
}

func TestAFilteredCrashDialectDemonstratesNothing(t *testing.T) {
	// -run '<crash>/postgres/nosuch': T and T/postgres pass, no case runs.
	form := writeForm(t, "call.cleat_call")
	s := new(confStream).start().pass(crashT+"/postgres", crashT).pass(timerT+"/postgres", timerT).final("pass")
	runReport(t, s, "--deployment-tier", form).want(t, 0, "unmeasured", "call.cleat_call")
}

func TestOneOfTwoCasesPassingDemonstratesNothing(t *testing.T) {
	form := writeForm(t, "call.cleat_call")
	one := new(confStream).start().pass(crashT+"/postgres/released", crashT+"/postgres", crashT).final("pass")
	runReport(t, one, "--deployment-tier", form).want(t, 0, "unmeasured", "call.cleat_call")
	both := new(confStream).start().pass(crashT+"/postgres/released", crashT+"/postgres/held", crashT+"/postgres", crashT).final("pass")
	runReport(t, both, "--deployment-tier", form).want(t, 0, "demonstrated", "call.cleat_call")
}

func TestACaseRowDemonstratesPerDialect(t *testing.T) {
	form := writeForm(t, "call.cleat_call")
	s := new(confStream).start().
		pass(crashT+"/mysql/released", crashT+"/mysql/held", crashT+"/postgres/released", crashT+"/mysql", crashT+"/postgres", crashT).final("pass")
	r := runReport(t, s, "--deployment-tier", form)
	l, ok := r.inSection("demonstrated", "call.cleat_call")
	if !ok || !strings.Contains(l, "mysql") || strings.Contains(l, "postgres") {
		t.Fatalf("want mysql only: %q\n%s", l, r.stdout)
	}
}

func TestARunWhereEveryScenarioSkippedIsExitZeroWithANote(t *testing.T) {
	// No database set: every dialect leaf skips. Nothing failed, so the exit is 0
	// (§10), and the note says why every id is unmeasured.
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start()
	for _, tn := range []string{timerT, signalT} {
		s.ev("run", tn).skip(tn+"/postgres", tn+"/mysql", tn+"/mssql").ev("pass", tn)
	}
	s.final("pass")
	r := runReport(t, s, "--deployment-tier", form)
	r.want(t, 0, "unmeasured", "call.cleat_now")
	if !strings.Contains(r.stderr, "NOTE: no tagged scenario passed or failed") {
		t.Fatalf("stderr: %s", r.stderr)
	}
	if r := runReport(t, s, "--deployment-tier", form, "--require-demonstrated"); r.code != 2 {
		t.Fatalf("with the flag: exit %d, want 2", r.code)
	}
}

func TestAPassingRunOfAnUntaggedScenarioIsExitZero(t *testing.T) {
	// A complete run in which only an untagged scenario passed exercised its
	// assertions and produced no tagged evidence. That is a finding about coverage,
	// not a failure of the check.
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().pass("TestTheSuitesRoutesAreDocumented/postgres", "TestTheSuitesRoutesAreDocumented").final("pass")
	r := runReport(t, s, "--deployment-tier", form)
	r.want(t, 0, "unmeasured", "call.cleat_now")
	if strings.Contains(r.stderr, "UNMEASURED:") || !strings.Contains(r.stderr, "NOTE: no tagged scenario passed or failed") {
		t.Fatalf("stderr: %s", r.stderr)
	}
}

func TestAStreamCutAfterAPassingCarrierIsACheckFailure(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().pass(timerT+"/postgres", timerT)
	for _, args := range [][]string{{}, {"--require-demonstrated"}} {
		r := runReport(t, s, append([]string{"--deployment-tier", form}, args...)...)
		if r.code != 2 || !strings.Contains(r.stderr, "UNMEASURED: the results stream has no final result") {
			t.Fatalf("exit %d stderr %s", r.code, r.stderr)
		}
	}
}

func TestATaggedFailureInACutStreamStillExitsOne(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().fail(timerT+"/postgres", timerT)
	r := runReport(t, s, "--deployment-tier", form)
	if r.code != 1 || !strings.Contains(r.stderr, "FAILED:") || !strings.Contains(r.stderr, "no final result") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
	// An observed failure stands: it is not rewritten to "pass withheld".
	r.want(t, 1, "failed", "call.cleat_now")
}

func TestACompletedRunFollowedByATruncatedOneIsACheckFailure(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass").start().ev("run", timerT)
	for _, args := range [][]string{{}, {"--require-demonstrated"}} {
		r := runReport(t, s, append([]string{"--deployment-tier", form}, args...)...)
		if r.code != 2 || !strings.Contains(r.stderr, "UNMEASURED: the results hold more than one invocation") {
			t.Fatalf("exit %d stderr %s", r.code, r.stderr)
		}
	}
}

func TestTwoCompleteInvocationsAreACheckFailure(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	// Different tests in each, so no name repeats: only the invocation count can refuse it.
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass").
		start().pass(signalT+"/postgres", signalT).final("pass")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 2 || !strings.Contains(r.stderr, "more than one invocation") {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	} else if _, ok := r.inSection("demonstrated", "call.cleat_now"); ok {
		t.Fatal("a stream that failed a check still reports demonstrated")
	} else if l, ok := r.inSection("unmeasured", "call.cleat_now"); !ok || !strings.Contains(l, confReasonWithheld) {
		t.Fatalf("the withheld pass is not reported unmeasured with its reason: %q\n%s", l, r.stdout)
	}
}

func TestAStreamWithNoStartIsACheckFailure(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).pass(timerT+"/postgres", timerT).final("pass")
	r := runReport(t, s, "--deployment-tier", form)
	if r.code != 2 || !strings.Contains(r.stderr, "no start event") {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	if _, ok := r.inSection("demonstrated", "call.cleat_now"); ok {
		t.Fatal("a capture without its beginning demonstrated an id")
	}
}

func TestAFailureWithAnUnreadableFormStillExitsOne(t *testing.T) {
	s := new(confStream).start().ev("run", signalT).fail(signalT + "/mysql")
	r := runReport(t, s, "--deployment-tier", filepath.Join(t.TempDir(), "nope.yaml"))
	if r.code != 1 || !strings.Contains(r.stderr, "cannot read the form") {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
}

func TestAnUnreadableFormWithNoFailureIsACheckFailure(t *testing.T) {
	// The other half of the test above: nothing failed, so the same unreadable form is
	// a failure of the check (exit 2), not a finding.
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	r := runReport(t, s, "--deployment-tier", filepath.Join(t.TempDir(), "nope.yaml"))
	if r.code != 2 || !strings.Contains(r.stderr, "UNMEASURED: cannot read the form") || strings.Contains(r.stderr, "FAILED:") {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
}

// A test failure outranks an override that does not load (cleat#5026). Only the
// override error path was exit 2 regardless of what the results held.
func TestAFailureWithAnOverrideThatDoesNotLoadStillExitsOne(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	badSchema := write("schema.yaml", "schema_version: 999\n")
	badTagSchema := write("tags.yaml", "schema_version: 2\n")
	missing := filepath.Join(dir, "nope.yaml")
	form := writeForm(t, "call.cleat_now")
	failing := func() *confStream {
		return new(confStream).start().ev("run", signalT).fail(signalT+"/mysql", signalT).final("fail")
	}
	passing := func() *confStream {
		return new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	}
	for _, row := range []struct {
		name  string
		args  []string
		unmsg string
	}{
		{"registry missing", []string{"--registry", missing}, "UNMEASURED: the registry did not load"},
		{"registry schema", []string{"--registry", badSchema}, "UNMEASURED: the registry did not load"},
		{"tags missing", []string{"--tags", missing}, "UNMEASURED: the tag table did not load"},
		{"tags schema", []string{"--tags", badTagSchema}, "UNMEASURED: the tag table did not load"},
	} {
		args := append([]string{"--deployment-tier", form}, row.args...)
		lines := func(r confRun) []string {
			var out []string
			for _, l := range strings.Split(r.stderr, "\n") {
				if strings.TrimSpace(l) != "" {
					out = append(out, l)
				}
			}
			return out
		}
		r := runReport(t, failing(), args...)
		ls := lines(r)
		if r.code != 1 || len(ls) != 2 || !strings.HasPrefix(ls[0], "FAILED: 1 failing leaf test(s)") || !strings.HasPrefix(ls[1], row.unmsg) || r.stdout != "" {
			t.Errorf("%s, failing run: exit %d, want 1; stdout %q; stderr:\n%s", row.name, r.code, r.stdout, r.stderr)
		}
		// Control: nothing failed, so the override error is a failure of the check.
		r = runReport(t, passing(), args...)
		ls = lines(r)
		if r.code != 2 || len(ls) == 0 || !strings.HasPrefix(ls[0], row.unmsg) || strings.Contains(r.stderr, "FAILED:") || r.stdout != "" {
			t.Errorf("%s, passing run: exit %d, want 2; stdout %q; stderr:\n%s", row.name, r.code, r.stdout, r.stderr)
		}
	}
}

func TestAFailureInASecondInvocationStillExitsOne(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass").
		start().ev("run", signalT).fail(signalT + "/mysql")
	r := runReport(t, s, "--deployment-tier", form)
	if r.code != 1 || !strings.Contains(r.stderr, "FAILED: 1 failing leaf test(s)") || !strings.Contains(r.stderr, "more than one invocation") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestARepeatedExecutionIsNotCombinedIntoEvidence(t *testing.T) {
	// -count=2 in one invocation: complementary partial passes must not add up. The
	// crash row needs released AND held on one dialect; here run 1 passes released
	// only and run 2 passes held only.
	form := writeForm(t, "call.cleat_call")
	s := new(confStream).start().
		pass(crashT+"/postgres/released").skip(crashT+"/postgres/held").
		pass(crashT+"/postgres/held").skip(crashT+"/postgres/released").
		pass(crashT+"/postgres", crashT).final("pass")
	r := runReport(t, s, "--deployment-tier", form)
	r.want(t, 2, "unmeasured", "call.cleat_call")
	if !strings.Contains(r.stderr, "executed more than once") {
		t.Fatalf("stderr: %s", r.stderr)
	}
	if l, _ := r.inSection("unmeasured", "call.cleat_call"); !strings.Contains(l, confReasonInvalid) {
		t.Fatalf("reason: %q", l)
	}
	if _, ok := r.inSection("demonstrated", "call.cleat_call"); ok {
		t.Fatal("repeated executions were combined into evidence")
	}
}

func TestASubtestOutsideTheDeclaredShapeIsACheckFailureAndNotEvidence(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	for _, extra := range []string{timerT + "/postgres/extra", timerT + "/postgres2"} {
		s := new(confStream).start().pass(timerT+"/postgres", extra, timerT).final("pass")
		r := runReport(t, s, "--deployment-tier", form)
		r.want(t, 2, "unmeasured", "call.cleat_now")
		if !strings.Contains(r.stderr, "outside the tag table's declared shape: "+extra) {
			t.Fatalf("%s: stderr %s", extra, r.stderr)
		}
		if _, ok := r.inSection("demonstrated", "call.cleat_now"); ok {
			t.Fatalf("%s: the scenario's pass was counted", extra)
		}
	}
	// A failure elsewhere in the same stream still exits 1, with the line printed.
	s := new(confStream).start().pass(timerT+"/postgres", timerT+"/postgres/extra", timerT).fail(signalT + "/postgres").final("fail")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 1 || !strings.Contains(r.stderr, "declared shape") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestAHungCarrierIsUnfinishedNotSkipped(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().ev("run", timerT).ev("run", timerT+"/postgres").
		output("", "panic: test timed out after 15m0s\n").final("fail")
	r := runReport(t, s, "--deployment-tier", form)
	r.want(t, 2, "unmeasured", "call.cleat_now")
	if l, _ := r.inSection("unmeasured", "call.cleat_now"); !strings.Contains(l, confReasonUnfinished) {
		t.Fatalf("reason: %q", l)
	}
}

func TestFailedCountIsLeaves(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().fail(timerT+"/postgres", timerT).final("fail")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 1 || !strings.Contains(r.stderr, "FAILED: 1 failing leaf test(s)") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestATimeoutTextInsideALogLineIsNotATimeout(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().output(timerT+"/postgres", "    x_test.go:9: worker log: panic: test timed out after 1s\n").
		pass(timerT+"/postgres", timerT).final("pass")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 0 {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestATimedOutRunIsACheckFailure(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().pass(timerT+"/postgres", timerT).output("", "panic: test timed out after 15m0s\n").final("pass")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 2 || !strings.Contains(r.stderr, "test timeout") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestATaggedFailureBeforeATimeoutStillExitsOne(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().fail(timerT+"/postgres", timerT).output("", "panic: test timed out after 15m0s\n").final("fail")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 1 || !strings.Contains(r.stderr, "test timeout") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestAFailureOutsideTheTableStillExitsOne(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().fail("TestNoEngineImport").final("fail")
	r := runReport(t, s, "--deployment-tier", form)
	if r.code != 1 || !strings.Contains(r.stdout, "TestNoEngineImport") {
		t.Fatalf("exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
}

func TestAMalformedEventLineIsACheckFailure(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().pass(timerT + "/postgres").raw(`{"Action":"pass","Te`).pass(timerT).final("pass")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 2 || !strings.Contains(r.stderr, "do not decode") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
	// An event that decodes but has no Action is malformed too.
	s = new(confStream).start().raw(fmt.Sprintf(`{"Package":%q,"Test":"T"}`, confSuitePackage)).pass(timerT+"/postgres", timerT).final("pass")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 2 {
		t.Fatalf("no-Action line: exit %d", r.code)
	}
}

func TestStderrTextIsSkippedAndCounted(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().raw("contract suite cleanup: x").pass(timerT+"/postgres", timerT).raw("contract suite cleanup: y").final("pass")
	r := runReport(t, s, "--deployment-tier", form)
	if r.code != 0 || !strings.Contains(r.stdout, "non-JSON lines 2") {
		t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
}

func TestNoEventForTheSuitePackageIsACheckFailure(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).raw(`{"Action":"pass","Package":"example.com/other","Test":"TestX"}`).raw(`{"Action":"pass","Package":"example.com/other"}`)
	if r := runReport(t, s, "--deployment-tier", form); r.code != 2 || !strings.Contains(r.stderr, "no event for the package") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestAPackageFailWithNoTestFailIsACheckFailure(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("fail")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 2 {
		t.Fatalf("package fail alone: exit %d", r.code)
	}
	s = new(confStream).start().fail(signalT).final("fail")
	if r := runReport(t, s, "--deployment-tier", form); r.code != 1 {
		t.Fatalf("package fail beside a test fail: exit %d", r.code)
	}
}

func TestALongOutputLineIsRead(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().output(timerT+"/postgres", strings.Repeat("x", 200<<10)).pass(timerT+"/postgres", timerT).final("pass")
	r := runReport(t, s, "--deployment-tier", form)
	r.want(t, 0, "demonstrated", "call.cleat_now")
}

func writeServed(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "served.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func servedJSON(caps, disabled string) string {
	return fmt.Sprintf(`{"schema_version":1,"deployment_tier":"t","implementation":"i","registry_version":1,"capabilities":[%s],"disabled":[%s],"unavailable":[],"limits":{}}`, caps, disabled)
}

func TestAServedFormListingAnIDInTwoStatesIsACheckFailure(t *testing.T) {
	served := writeServed(t, servedJSON(`"call.cleat_fetch"`, `{"id":"call.cleat_fetch","by":{"kind":"flag","name":"--enable-workflow-fetch"}}`))
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	if r := runReport(t, s, "--served-form", served); r.code != 2 || !strings.Contains(r.stderr, "must be disjoint") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestAServedFormStateWithoutASourceIsACheckFailure(t *testing.T) {
	served := writeServed(t, servedJSON(`"call.cleat_now"`, `{"id":"call.cleat_fetch","by":{"kind":"","name":""}}`))
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	if r := runReport(t, s, "--served-form", served); r.code != 2 || !strings.Contains(r.stderr, "by.kind") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestServedFormJudgesOnlyCapabilities(t *testing.T) {
	served := writeServed(t, servedJSON(`"call.cleat_now"`, `{"id":"call.cleat_fetch","by":{"kind":"flag","name":"--enable-workflow-fetch"}}`))
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	r := runReport(t, s, "--served-form", served, "--require-demonstrated")
	r.want(t, 0, "not judged", "call.cleat_fetch")
	if _, ok := r.inSection("unmeasured", "call.cleat_fetch"); ok {
		t.Fatal("a disabled id was judged")
	}
}

func TestAFormNewerThanTheToolIsACheckFailure(t *testing.T) {
	served := writeServed(t, strings.Replace(servedJSON(`"call.cleat_now"`, ``), `"registry_version":1`, `"registry_version":999`, 1))
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	if r := runReport(t, s, "--served-form", served); r.code != 2 || !strings.Contains(r.stderr, "update the tool") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestAFormIDOutsideTheRegistryIsACheckFailure(t *testing.T) {
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	if r := runReport(t, s, "--deployment-tier", writeForm(t, "call.nope")); r.code != 2 || !strings.Contains(r.stderr, "unknown id") {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
}

func TestConformanceReportUsageAndHelp(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	for name, args := range map[string][]string{
		"no form":    {"--results", "x"},
		"both forms": {"--results", "x", "--deployment-tier", form, "--served-form", form},
		"no results": {"--deployment-tier", form},
		"positional": {"--results", "x", "--deployment-tier", form, "extra"},
	} {
		var out, errb bytes.Buffer
		if code := runConformanceReport(args, strings.NewReader(""), &out, &errb); code != 2 {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
	}
	var out, errb bytes.Buffer
	if code := runConformanceReport([]string{"-h"}, strings.NewReader(""), &out, &errb); code != 0 {
		t.Fatalf("-h: exit %d", code)
	}
	for _, want := range []string{"holds no served form", "does not apply R4(ii)", "R2", "stderr prefix", "--require-demonstrated",
		"pass withheld", "NOTE:", "no start event", "never evidence", "does not load is printed alone"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("--help lacks %q", want)
		}
	}
}

func TestResultsFromStdin(t *testing.T) {
	form := writeForm(t, "call.cleat_now")
	s := new(confStream).start().pass(timerT+"/postgres", timerT).final("pass")
	var out, errb bytes.Buffer
	code := runConformanceReport([]string{"--results", "-", "--deployment-tier", form}, strings.NewReader(s.b.String()), &out, &errb)
	if code != 0 || !strings.Contains(out.String(), "demonstrated") {
		t.Fatalf("exit %d\n%s%s", code, out.String(), errb.String())
	}
}

func TestAnUnreadableResultsFileIsExitTwo(t *testing.T) {
	var out, errb bytes.Buffer
	code := runConformanceReport([]string{"--results", filepath.Join(t.TempDir(), "nope"), "--deployment-tier", writeForm(t, "call.cleat_now")}, strings.NewReader(""), &out, &errb)
	if code != 2 || !strings.HasPrefix(errb.String(), "UNMEASURED:") {
		t.Fatalf("exit %d stderr %s", code, errb.String())
	}
}

func TestEmbeddedConformanceTagsParse(t *testing.T) {
	reg, err := contract.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := capabilitytags.Parse(capabilitytags.Bytes(), reg); err != nil {
		t.Fatal(err)
	}
}

func TestConformanceTagsParseRefuses(t *testing.T) {
	reg, _ := contract.Load()
	base := "schema_version: 1\nscenarios:\n"
	cases := map[string]string{
		"schema":        "schema_version: 2\n",
		"unknown field": base + "  - test: TestA\n    guests: [g]\n    capabilities: [call.cleat_now]\n    bogus: 1\n",
		"bad name":      base + "  - test: notATest\n    guests: [g]\n    capabilities: [call.cleat_now]\n",
		"duplicate":     base + "  - test: TestA\n    guests: [g]\n    capabilities: [call.cleat_now]\n  - test: TestA\n    guests: [g]\n    capabilities: [call.cleat_now]\n",
		"no guests":     base + "  - test: TestA\n    capabilities: [call.cleat_now]\n",
		"no caps":       base + "  - test: TestA\n    guests: [g]\n",
		"both":          base + "  - test: TestA\n    guests: [g]\n    capabilities: [call.cleat_now]\n    untagged_reason: x\n",
		"dup id":        base + "  - test: TestA\n    guests: [g]\n    capabilities: [call.cleat_now, call.cleat_now]\n",
		"unknown id":    base + "  - test: TestA\n    guests: [g]\n    capabilities: [call.nope]\n",
		"slash case":    base + "  - test: TestA\n    guests: [g]\n    cases: [a/b]\n    capabilities: [call.cleat_now]\n",
		"no reason":     base + "not_scenarios:\n  - test: TestB\n",
	}
	for name, y := range cases {
		if _, err := capabilitytags.Parse([]byte(y), reg); err == nil {
			t.Errorf("%s: Parse accepted it", name)
		}
	}
	if _, err := capabilitytags.Parse([]byte(base+"  - test: TestA\n    guests: [g]\n    capabilities: [call.cleat_now]\n"), reg); err != nil {
		t.Errorf("control: %v", err)
	}
}

// The recorded run is the acceptance gate for the fixture: a PostgreSQL-only run of the
// suite (see testdata/conformance/contract-report.README).
func TestConformanceReportOnARecordedSuiteRun(t *testing.T) {
	tier := filepath.Join(t.TempDir(), "database.yaml")
	if err := os.WriteFile(tier, deploycapabilities.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join("testdata", "conformance", "contract-report.jsonl")
	var out, errb bytes.Buffer
	if code := runConformanceReport([]string{"--results", fixture, "--deployment-tier", tier}, strings.NewReader(""), &out, &errb); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out.String(), errb.String())
	}
	r := confRun{0, out.String(), errb.String()}
	if l, ok := r.inSection("demonstrated", "call.cleat_sleep"); !ok || !strings.Contains(l, "postgres") {
		t.Errorf("call.cleat_sleep: %q\n%s", l, r.stdout)
	}
	r.want(t, 0, "demonstrated", "guarantee.idempotency.start-key")
	// cleat#4108 retired this id (registry_version 2): it is in no section.
	for _, section := range []string{"demonstrated", "unmeasured"} {
		if _, ok := r.inSection(section, "call.cleat_register_query_handler"); ok {
			t.Errorf("the retired id call.cleat_register_query_handler is reported in section %q", section)
		}
	}
	r.want(t, 0, "unmeasured", "guarantee.change-feed.cursor-expiry")
	if !strings.Contains(r.stdout, "starts 1  finals 1  after-final 0") || strings.Contains(r.stderr, "UNMEASURED:") {
		t.Errorf("header or stderr:\n%s\n%s", r.stdout, r.stderr)
	}
	out.Reset()
	errb.Reset()
	code := runConformanceReport([]string{"--results", fixture, "--deployment-tier", tier, "--require-demonstrated"}, strings.NewReader(""), &out, &errb)
	if code != 2 || !strings.HasPrefix(errb.String(), "NOT DEMONSTRATED:") {
		t.Errorf("with the flag: exit %d stderr %q", code, errb.String())
	}
}
