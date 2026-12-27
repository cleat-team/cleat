package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cleat#4937, through the real binary and main's dispatch. The environment is
// the test process's own with every CLEAT_* removed, plus only what a case sets,
// so no case has a database DSN unless it names a synthetic one.

const markerDSN = "postgres://u:pw-MARKER-4937@127.0.0.1:1/x"

func runCleatEnv(t *testing.T, dir string, extraEnv []string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	if cleatBinary == "" {
		t.Fatal("UNMEASURED: cleatBinary is unset, so nothing was run")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cleatBinary, args...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CLEAT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	code = 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return so.String(), se.String(), code
}

func TestVersionsAndScheduleOverAWorkerThroughTheBinary(t *testing.T) {
	f := newFakeWorker(t, map[string]fakeReply{
		"GET /api/versions/by-name/w":         {200, `[{"version":1},{"version":2}]`},
		"GET /api/schedules":                  {200, `[]`},
		"POST /api/schedules":                 {201, `{"status":"created"}`},
		"POST /api/schedules/nightly/enable":  {200, `{}`},
		"POST /api/schedules/nightly/disable": {200, `{}`},
		"DELETE /api/schedules/nightly":       {200, `{}`},
	})
	e := []string{"CLEAT_API=" + f.URL, "CLEAT_API_KEY=k"}
	dir := t.TempDir()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"versions", "w"}, "2\n1\n"},
		{[]string{"schedule", "list"}, "No schedules found."},
		{[]string{"schedule", "add", "--cron", "0 2 * * *", "--def", "w", "nightly"}, `Created schedule "nightly"`},
		{[]string{"schedule", "enable", "nightly"}, `Enabled schedule "nightly"`},
		{[]string{"schedule", "disable", "nightly"}, `Disabled schedule "nightly"`},
		{[]string{"schedule", "delete", "nightly"}, `Deleted schedule "nightly"`},
	} {
		so, se, code := runCleatEnv(t, dir, e, c.args...)
		if code != 0 || !strings.Contains(so, c.want) {
			t.Errorf("%v: exit %d stdout %q stderr %q", c.args, code, so, se)
		}
	}
	// --api-addr is the global-position alias of --worker-url.
	so, se, code := runCleatEnv(t, dir, []string{"CLEAT_API_KEY=k"}, "--api-addr", f.URL, "versions", "w")
	if code != 0 || so != "2\n1\n" {
		t.Errorf("--api-addr: exit %d %q %q", code, so, se)
	}
	// A flag after the subcommand is a mistake, not a workflow name.
	n := f.hits()
	_, se, code = runCleatEnv(t, dir, []string{"CLEAT_API_KEY=k"}, "versions", "--worker-url", f.URL, "w")
	if code != 1 || !strings.Contains(se, "flags go before the subcommand") || f.hits() != n {
		t.Errorf("misplaced flag: exit %d %q", code, se)
	}
}

func TestAnEmptyWorkerFlagNeverFallsThroughToTheDatabase(t *testing.T) {
	dir := t.TempDir()
	for _, flagName := range []string{"--worker-url", "--api-addr"} {
		so, se, code := runCleatEnv(t, dir, []string{"CLEAT_DATABASE_URL=" + markerDSN}, flagName, "", "schedule", "delete", "nightly")
		out := so + se
		if code != 1 || !strings.Contains(out, flagName+" was given an empty value") || strings.Contains(out, "pw-MARKER-4937") || strings.Contains(strings.ToLower(out), "connect") {
			t.Errorf("%s: exit %d %q", flagName, code, out)
		}
	}
	f := newFakeWorker(t, nil)
	_, se, code := runCleatEnv(t, dir, []string{"CLEAT_API=" + f.URL, "CLEAT_API_KEY=k"}, "--db", "", "versions", "w")
	if code != 1 || !strings.Contains(se, "no target") || f.hits() != 0 {
		t.Errorf("--db \"\": exit %d %q hits %d", code, se, f.hits())
	}
}

func TestRollbackAndPluginAreRefusedOverAWorkerBeforeAnyWork(t *testing.T) {
	worker := newFakeWorker(t, nil)
	index := newFakeWorker(t, nil)
	e := []string{"CLEAT_API=" + worker.URL, "CLEAT_API_KEY=k"}
	dir := t.TempDir()
	for _, c := range []struct {
		args  []string
		issue string
	}{
		{[]string{"rollback", "w", "3"}, "#5027"},
		{[]string{"rollback", "--clear", "w"}, "#5027"},
		{[]string{"plugin", "install", "--index-url", index.URL, "x"}, "#5028"},
		{[]string{"plugin", "install", "--dry-run", "--index-url", index.URL, "x"}, "#5028"},
		{[]string{"plugin", "update", "--index-url", index.URL, "x"}, "#5028"},
		{[]string{"plugin", "update", "--all", "--index-url", index.URL}, "#5028"},
		{[]string{"plugin", "list"}, "#5028"},
		{[]string{"plugin", "uninstall", "x", "1.0.0"}, "#5028"},
	} {
		so, se, code := runCleatEnv(t, dir, e, c.args...)
		if code != 1 || !strings.Contains(se, c.issue) || so != "" {
			t.Errorf("%v: exit %d stdout %q stderr %q", c.args, code, so, se)
		}
	}
	if worker.hits() != 0 || index.hits() != 0 {
		t.Errorf("worker hits %d, index hits %d: a refusal must precede every request", worker.hits(), index.hits())
	}
	// With no target at all, today's message stands.
	_, se, code := runCleatEnv(t, dir, nil, "rollback", "w", "3")
	if code != 1 || !strings.Contains(se, "--db flag or CLEAT_DATABASE_URL is required") {
		t.Errorf("no target: exit %d %q", code, se)
	}
}

func TestAGlobalWorkerFlagSelectsDeployAndIsRefusedByRun(t *testing.T) {
	f := newFakeWorker(t, nil)
	dir := t.TempDir()
	_, se, code := runCleatEnv(t, dir, []string{"CLEAT_DATABASE_URL=" + markerDSN}, "--worker-url", f.URL, "deploy", "f.wasm")
	if code != 1 || !strings.Contains(se, "missing or unusable worker API key") || strings.Contains(se, "pw-MARKER-4937") || f.hits() != 0 {
		t.Errorf("deploy: exit %d %q", code, se)
	}
	_, se, code = runCleatEnv(t, dir, nil, "--api-addr", ":8080", "run", ".")
	if code != 1 || !strings.Contains(se, "cleat run --api-addr <addr>") {
		t.Errorf("run: exit %d %q", code, se)
	}
}

// A childless build with no target completes and opens no database, and says
// nothing about reading one.
func TestAChildlessBuildWithNoTargetCompletes(t *testing.T) {
	dir := buildFixture(t)
	out := filepath.Join(t.TempDir(), "out")
	so, se, code := runCleatEnv(t, dir, nil, "build", "-o", out, ".")
	wasms, _ := filepath.Glob(filepath.Join(out, "*.wasm"))
	if code != 0 || len(wasms) != 1 || strings.Contains(so+se, "Resolving") {
		t.Fatalf("exit %d wasms %v\n%s%s", code, wasms, so, se)
	}
}

// A build that needs a child through the database says so, and the error line
// carries no password.
func TestABuildThatReadsTheDatabaseSaysSoAndLeaksNoPassword(t *testing.T) {
	dir := buildFixture(t)
	src := `package main

import "github.com/cleat-team/cleat/cleat"

const childName = "pinned-child"

// @cleatEntry(name="parent")
func Parent(h cleat.HostCalls, input string) (string, error) {
	return h.ChildWorkflow(childName, input)
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	so, se, code := runCleatEnv(t, dir, []string{"CLEAT_DATABASE_URL=" + markerDSN}, "build", "-o", filepath.Join(dir, "out"), ".")
	out := so + se
	if code != 1 || !strings.Contains(se, "from the database named by CLEAT_DATABASE_URL") || !strings.Contains(se, "Error: the database named by CLEAT_DATABASE_URL") || strings.Contains(out, "pw-MARKER-4937") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	// With only CLEAT_API set the build resolves the child over the worker, says so,
	// and writes the version it was told.
	f := newFakeWorker(t, map[string]fakeReply{"GET /api/versions/by-name/pinned-child/tags": {200, `{"stable":4}`}})
	so, se, code = runCleatEnv(t, dir, []string{"CLEAT_API=" + f.URL, "CLEAT_API_KEY=k"}, "build", "-o", filepath.Join(dir, "out2"), ".")
	if code != 0 || !strings.Contains(se, "from the worker at "+f.URL) || f.hits() != 1 {
		t.Fatalf("exit %d hits %d\n%s%s", code, f.hits(), so, se)
	}
	if lock, _ := os.ReadFile(filepath.Join(dir, "cleat.lock")); !strings.Contains(string(lock), `"version": 4`) {
		t.Errorf("cleat.lock = %s", lock)
	}
}

// `cleat run` builds on a local engine and resolves children from the database
// only: an ambient CLEAT_API must not send it to the worker. The run itself may
// block once built, so it is given a short life and killed; what is asserted is
// what the build did before that.
func TestCleatRunDoesNotResolveChildrenOverAnAmbientWorker(t *testing.T) {
	if cleatBinary == "" {
		t.Fatal("UNMEASURED: cleatBinary is unset, so nothing was run")
	}
	dir := buildFixture(t)
	src := `package main

import "github.com/cleat-team/cleat/cleat"

const childName = "pinned-child"

// @cleatEntry(name="parent")
func Parent(h cleat.HostCalls, input string) (string, error) {
	return h.ChildWorkflow(childName, input)
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFakeWorker(t, map[string]fakeReply{"GET /api/versions/by-name/pinned-child/tags": {200, `{"stable":4}`}})
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cleatBinary, "run", ".")
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CLEAT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "CLEAT_API="+f.URL, "CLEAT_API_KEY=k")
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	_ = cmd.Run() // exit status and a kill are both fine: only the build's reads matter
	if f.hits() != 0 || strings.Contains(so.String()+se.String(), "from the worker at") {
		t.Errorf("cleat run consulted the ambient worker (hits %d)\n%s%s", f.hits(), so.String(), se.String())
	}
	// Precondition: the build ran and scanned the child. With no cleat.lock and
	// no database, the fixed build reports no target; a run that failed before
	// building makes zero worker requests too and would pass the check above.
	if !strings.Contains(so.String()+se.String(), "no cleat.lock and no target") {
		t.Fatalf("UNMEASURED: the build did not reach child resolution, so zero worker hits proves nothing\n%s%s", so.String(), se.String())
	}
}
