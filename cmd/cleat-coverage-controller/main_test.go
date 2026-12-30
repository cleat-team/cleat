package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

const sentinel = "ControllerDSNSentinelPassword"

func writeRegistry(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func validRegistry() string {
	return `{"engine_targets":[{"aliases":["s0"],"lineage_id":"` + uuid.NewString() + `","destination_id":"` + uuid.NewString() +
		`","dialect":"postgres","mark_writer_dsn_env":"COV_DSN_0"}]}`
}

func TestRunRefusesIncompleteConfiguration(t *testing.T) {
	reg := writeRegistry(t, validRegistry())
	dir := t.TempDir()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	good := map[string]string{
		"CLEAT_COVERAGE_CONTROLLER_TOKEN": "tok",
		"COV_DSN_0":                       "postgres://writer:" + sentinel + "@127.0.0.1:1/none?sslmode=disable",
	}
	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"no listen", []string{"--registry", reg, "--ledger-dir", dir}, good, "--listen is required"},
		{"no registry", []string{"--listen", "127.0.0.1:0", "--ledger-dir", dir}, good, "--registry is required"},
		{"no ledger", []string{"--listen", "127.0.0.1:0", "--registry", reg}, good, "--ledger-dir is required"},
		{"no token", []string{"--listen", "127.0.0.1:0", "--registry", reg, "--ledger-dir", dir}, map[string]string{"COV_DSN_0": good["COV_DSN_0"]}, "CLEAT_COVERAGE_CONTROLLER_TOKEN"},
		{"unreadable registry", []string{"--listen", "127.0.0.1:0", "--registry", filepath.Join(dir, "absent.json"), "--ledger-dir", dir}, good, "registry file is not readable"},
		{"no writer dsn", []string{"--listen", "127.0.0.1:0", "--registry", reg, "--ledger-dir", dir}, map[string]string{"CLEAT_COVERAGE_CONTROLLER_TOKEN": "tok"}, "COV_DSN_0"},
		{"torn ledger", []string{"--listen", "127.0.0.1:0", "--registry", reg, "--ledger-dir", tornLedger(t)}, good, "incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			err := run(context.Background(), tc.args, env(tc.env), &stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error containing %q, got %v", tc.want, err)
			}
			if strings.Contains(err.Error(), sentinel) || strings.Contains(stderr.String(), sentinel) {
				t.Fatal("the connection string reached the output")
			}
		})
	}
}

func tornLedger(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "coverage-ledger.jsonl"), []byte(`{"type":"enrolled"`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestRunServesWithoutPingingItsDatabases: an engine database nobody can reach does not
// stop the controller from starting, and the bearer is enforced.
func TestRunServesWithoutPingingItsDatabases(t *testing.T) {
	reg := writeRegistry(t, validRegistry())
	ctx, cancel := context.WithCancel(context.Background())
	var stderr lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"--listen", "127.0.0.1:0", "--registry", reg, "--ledger-dir", t.TempDir()}, func(k string) string {
			switch k {
			case "CLEAT_COVERAGE_CONTROLLER_TOKEN":
				return "tok"
			case "COV_DSN_0":
				return "postgres://writer:" + sentinel + "@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
			}
			return ""
		}, &stderr)
	}()
	var addr string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m := regexp.MustCompile(`addr=(127\.0\.0\.1:\d+)`).FindStringSubmatch(stderr.String()); m != nil {
			addr = m[1]
			break
		}
		select {
		case err := <-done:
			t.Fatalf("run returned early: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if addr == "" {
		t.Fatal("the controller never reported its address")
	}
	req, _ := http.NewRequest("POST", "http://"+addr+"/v1/enrollments", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer wrong")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a bad bearer got %d", resp.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run on cancel: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return after its context was cancelled")
	}
	if strings.Contains(stderr.String(), sentinel) {
		t.Fatal("the connection string reached the log")
	}
}

const operatorSentinel = "OperatorTokenSentinelValue"

func lifecycleRegistry() string {
	return `{"deployment_id":"` + uuid.NewString() + `","engine_targets":[{"aliases":["s0"],"lineage_id":"` + uuid.NewString() + `","destination_id":"` + uuid.NewString() +
		`","dialect":"postgres","mark_writer_dsn_env":"COV_DSN_0","publisher_dsn_env":"COV_PUB_0","reader_dsn_env":"COV_RD_0"}]}`
}

func TestRunNeverLogsTheOperatorToken(t *testing.T) {
	reg := writeRegistry(t, lifecycleRegistry())
	dsn := "postgres://x:" + sentinel + "@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	env := map[string]string{"CLEAT_COVERAGE_CONTROLLER_TOKEN": "tok", "CLEAT_COVERAGE_OPERATOR_TOKEN": operatorSentinel,
		"COV_DSN_0": dsn, "COV_PUB_0": dsn, "COV_RD_0": dsn}
	getenv := func(k string) string { return env[k] }

	// A variable named by reader_dsn_env that is empty fails startup naming the variable.
	empty := map[string]string{}
	for k, v := range env {
		empty[k] = v
	}
	empty["COV_RD_0"] = ""
	var stderr bytes.Buffer
	err := run(context.Background(), []string{"--listen", "127.0.0.1:0", "--registry", reg, "--ledger-dir", t.TempDir()}, func(k string) string { return empty[k] }, &stderr)
	if err == nil || !strings.Contains(err.Error(), "COV_RD_0") || strings.Contains(err.Error()+stderr.String(), sentinel) {
		t.Fatalf("an empty reader variable: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var out lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"--listen", "127.0.0.1:0", "--registry", reg, "--ledger-dir", t.TempDir()}, getenv, &out)
	}()
	var addr string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && addr == "" {
		if m := regexp.MustCompile(`addr=(127\.0\.0\.1:\d+)`).FindStringSubmatch(out.String()); m != nil {
			addr = m[1]
		}
		select {
		case err := <-done:
			t.Fatalf("run returned early: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if addr == "" {
		t.Fatal("the controller never reported its address")
	}
	post := func(path, token string) int {
		req, _ := http.NewRequest("POST", "http://"+addr+path, strings.NewReader(`{"lineage_id":"`+uuid.NewString()+`"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// A request with the operator token reaches the route (422: an unknown lineage), with a
	// wrong one or the worker's token it does not (401); nothing logs the value.
	if got := post("/v1/lifecycle/activate", operatorSentinel); got != http.StatusUnprocessableEntity {
		t.Fatalf("operator token: %d", got)
	}
	if got := post("/v1/lifecycle/activate", "tok"); got != http.StatusUnauthorized {
		t.Fatalf("worker token on a lifecycle route: %d", got)
	}
	if got := post("/v1/lifecycle/activate", "wrong-"+operatorSentinel); got != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", got)
	}
	if got := post("/v1/enrollments", operatorSentinel); got != http.StatusUnauthorized {
		t.Fatalf("operator token on the enrollment route: %d", got)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return")
	}
	if strings.Contains(out.String(), operatorSentinel) || strings.Contains(out.String(), sentinel) {
		t.Fatalf("a credential reached the log:\n%s", out.String())
	}
}

func TestRunRefusesAnOperatorTokenEqualToTheWorkerToken(t *testing.T) {
	reg := writeRegistry(t, lifecycleRegistry())
	var stderr bytes.Buffer
	err := run(context.Background(), []string{"--listen", "127.0.0.1:0", "--registry", reg, "--ledger-dir", t.TempDir()}, func(k string) string {
		switch k {
		case "CLEAT_COVERAGE_CONTROLLER_TOKEN", "CLEAT_COVERAGE_OPERATOR_TOKEN":
			return operatorSentinel
		}
		return "postgres://x:y@127.0.0.1:1/none"
	}, &stderr)
	if err == nil || !strings.Contains(err.Error(), "CLEAT_COVERAGE_OPERATOR_TOKEN") || !strings.Contains(err.Error(), "CLEAT_COVERAGE_CONTROLLER_TOKEN") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error()+stderr.String(), operatorSentinel) {
		t.Fatal("the token value reached the output")
	}
}

const admissionSentinel = "AdmissionTokenSentinelValue"

// admissionRegistry has one or two targets, each naming its own admission_token_env.
func admissionRegistry(targets int) string {
	var ts []string
	for i := 0; i < targets; i++ {
		n := string(rune('0' + i))
		ts = append(ts, `{"aliases":["s`+n+`"],"lineage_id":"`+uuid.NewString()+`","destination_id":"`+uuid.NewString()+
			`","dialect":"postgres","mark_writer_dsn_env":"COV_DSN_`+n+`","admission_token_env":"COV_ADM_`+n+`"}`)
	}
	return `{"engine_targets":[` + strings.Join(ts, ",") + `]}`
}

func TestRunRefusesAnEmptyOrSharedAdmissionToken(t *testing.T) {
	dsn := "postgres://x:" + sentinel + "@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	base := map[string]string{"CLEAT_COVERAGE_CONTROLLER_TOKEN": "tok", "CLEAT_COVERAGE_OPERATOR_TOKEN": "optok", "COV_DSN_0": dsn, "COV_DSN_1": dsn}
	for _, tc := range []struct {
		name    string
		targets int
		env     map[string]string
		want    string
	}{
		{"an empty variable", 1, map[string]string{}, "COV_ADM_0"},
		{"the worker token", 1, map[string]string{"COV_ADM_0": "tok"}, "COV_ADM_0"},
		{"the operator token", 1, map[string]string{"COV_ADM_0": "optok"}, "COV_ADM_0"},
		{"two lineages sharing one", 2, map[string]string{"COV_ADM_0": admissionSentinel, "COV_ADM_1": admissionSentinel}, "share"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{}
			for k, v := range base {
				env[k] = v
			}
			for k, v := range tc.env {
				env[k] = v
			}
			var stderr bytes.Buffer
			err := run(context.Background(), []string{"--listen", "127.0.0.1:0", "--registry", writeRegistry(t, admissionRegistry(tc.targets)), "--ledger-dir", t.TempDir()},
				func(k string) string { return env[k] }, &stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error containing %q, got %v", tc.want, err)
			}
			if strings.Contains(err.Error()+stderr.String(), admissionSentinel) || strings.Contains(err.Error()+stderr.String(), "optok") {
				t.Fatalf("a token value reached the output: %v", err)
			}
		})
	}
}

func TestRunNeverLogsAnAdmissionToken(t *testing.T) {
	reg := writeRegistry(t, admissionRegistry(1))
	env := map[string]string{"CLEAT_COVERAGE_CONTROLLER_TOKEN": "tok", "COV_ADM_0": admissionSentinel,
		"COV_DSN_0": "postgres://x:" + sentinel + "@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"}
	ctx, cancel := context.WithCancel(context.Background())
	var out lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"--listen", "127.0.0.1:0", "--registry", reg, "--ledger-dir", t.TempDir()}, func(k string) string { return env[k] }, &out)
	}()
	var addr string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && addr == "" {
		if m := regexp.MustCompile(`addr=(127\.0\.0\.1:\d+)`).FindStringSubmatch(out.String()); m != nil {
			addr = m[1]
		}
		select {
		case err := <-done:
			t.Fatalf("run returned early: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if addr == "" {
		t.Fatal("the controller never reported its address")
	}
	post := func(token string) int {
		req, _ := http.NewRequest("POST", "http://"+addr+"/v1/admissions", strings.NewReader(`{"alias":"s0"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// Every lineage starts unreconciled, so the route answers 409 to its own token and 401 to
	// every other, which is what shows it is served and authenticated.
	if got := post(admissionSentinel); got != http.StatusConflict {
		t.Fatalf("the lineage's own token: %d", got)
	}
	for _, other := range []string{"tok", "wrong-" + admissionSentinel, ""} {
		if got := post(other); got != http.StatusUnauthorized {
			t.Fatalf("token %q on an admission route: %d", other, got)
		}
	}
	if !strings.Contains(out.String(), "admission_targets=1") {
		t.Fatalf("the listening line does not count its admission targets:\n%s", out.String())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return")
	}
	if strings.Contains(out.String(), admissionSentinel) || strings.Contains(out.String(), sentinel) {
		t.Fatalf("a credential reached the log:\n%s", out.String())
	}
}
