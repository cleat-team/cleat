package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
)

// cleat#4937. clearCleatEnv gives a test no CLEAT_* variable and resets every
// package variable the target code reads, so no test here needs a database.
func clearCleatEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "CLEAT_") {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
	t.Cleanup(func() {
		dbConnStr, workerURLFlag, workerAPIAddrFlag, buildTenantID = "", "", "", ""
		dbCredProviderName = "env"
		explicitGlobalFlags = map[string]bool{}
		buildTarget = nil
		openBuildDB = openPostgresDB
		buildDBConnStr = getDBConnStr
	})
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestSelectTargetFollowsTheDocumentedPrecedence(t *testing.T) {
	const marker = "pw-MARKER-4937"
	cases := []struct {
		name      string
		in        targetInputs
		want      targetKind
		source    string
		wantErr   string
		wantNotes string
	}{
		{"nothing", targetInputs{Getenv: env(nil)}, targetNone, "", "", ""},
		{"CLEAT_API only", targetInputs{Getenv: env(map[string]string{"CLEAT_API": "http://w"})}, targetWorker, "CLEAT_API", "", ""},
		{"CLEAT_DATABASE_URL beats CLEAT_API", targetInputs{Getenv: env(map[string]string{"CLEAT_API": "http://w", "CLEAT_DATABASE_URL": "postgres://x"})},
			targetDatabase, "CLEAT_DATABASE_URL", "", "CLEAT_API is ignored: CLEAT_DATABASE_URL selects"},
		{"--worker-url beats CLEAT_DATABASE_URL", targetInputs{WorkerFlag: "http://w", WorkerFlagName: "--worker-url", Explicit: map[string]bool{"worker-url": true},
			Getenv: env(map[string]string{"CLEAT_DATABASE_URL": "postgres://x"})}, targetWorker, "--worker-url", "", "CLEAT_DATABASE_URL is ignored"},
		{"--db beats CLEAT_API", targetInputs{DBFlag: "postgres://x", Explicit: map[string]bool{"db": true}, Getenv: env(map[string]string{"CLEAT_API": "http://w"})},
			targetDatabase, "--db", "", "CLEAT_API is ignored: --db was passed"},
		{"--db and --worker-url conflict", targetInputs{DBFlag: "postgres://x", WorkerFlag: "http://w", WorkerFlagName: "--worker-url",
			Explicit: map[string]bool{"db": true, "worker-url": true}, Getenv: env(nil)}, 0, "", "both name a target", ""},
		{"empty --worker-url is an error, not a fall-through", targetInputs{WorkerFlagName: "--worker-url", Explicit: map[string]bool{"worker-url": true},
			Getenv: env(map[string]string{"CLEAT_DATABASE_URL": "postgres://u:" + marker + "@127.0.0.1:1/x"})}, 0, "", "--worker-url was given an empty value", ""},
		{"empty --api-addr names its spelling", targetInputs{WorkerFlag: "  ", WorkerFlagName: "--api-addr", Explicit: map[string]bool{"api-addr": true}, Getenv: env(nil)},
			0, "", "--api-addr was given an empty value", ""},
		{"--db \"\" never selects the ambient worker", targetInputs{Explicit: map[string]bool{"db": true}, Getenv: env(map[string]string{"CLEAT_API": "http://w"})},
			targetNone, "", "", "CLEAT_API is ignored: --db was passed"},
		{"--db \"\" falls through to CLEAT_DATABASE_URL", targetInputs{Explicit: map[string]bool{"db": true}, Getenv: env(map[string]string{"CLEAT_DATABASE_URL": "postgres://x"})},
			targetDatabase, "CLEAT_DATABASE_URL", "", ""},
		{"explicit vault provider is an explicit database", targetInputs{ProviderName: "vault", Explicit: map[string]bool{"db-credential-provider": true},
			Getenv: env(map[string]string{"CLEAT_API": "http://w"})}, targetDatabase, "--db-credential-provider vault", "", "CLEAT_API is ignored"},
		{"explicit env provider is not explicit", targetInputs{ProviderName: "env", Explicit: map[string]bool{"db-credential-provider": true},
			Getenv: env(map[string]string{"CLEAT_API": "http://w"})}, targetWorker, "CLEAT_API", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var notes bytes.Buffer
			got, err := selectTarget(c.in, &notes)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("want error containing %q, got %v", c.wantErr, err)
				}
				if strings.Contains(err.Error(), marker) || notes.Len() != 0 {
					t.Fatalf("an error must open nothing and print nothing else: %v / %q", err, notes.String())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Kind != c.want || got.Source != c.source {
				t.Fatalf("got kind %d source %q, want %d %q", got.Kind, got.Source, c.want, c.source)
			}
			if c.wantNotes == "" && notes.Len() != 0 {
				t.Fatalf("unexpected note: %q", notes.String())
			}
			if c.wantNotes != "" && strings.Count(notes.String(), c.wantNotes) != 1 {
				t.Fatalf("want exactly one note containing %q, got %q", c.wantNotes, notes.String())
			}
		})
	}
}

func TestSelectDatabaseOnlyTargetIgnoresTheAmbientWorker(t *testing.T) {
	got := selectDatabaseOnlyTarget(targetInputs{Getenv: env(map[string]string{"CLEAT_API": "http://w"})})
	if got.Kind != targetNone {
		t.Fatalf("CLEAT_API alone must not select a target for cleat run's build, got %+v", got)
	}
	got = selectDatabaseOnlyTarget(targetInputs{Getenv: env(map[string]string{"CLEAT_API": "http://w", "CLEAT_DATABASE_URL": "postgres://x"})})
	if got.Kind != targetDatabase || got.Source != "CLEAT_DATABASE_URL" {
		t.Fatalf("got %+v", got)
	}
}

func TestAnUnhonouredWorkerFlagIsRefusedByName(t *testing.T) {
	ex := map[string]bool{"worker-url": true}
	for _, c := range []string{"build", "versions", "schedule", "rollback", "plugin"} {
		if err := refuseUnhonouredWorkerFlag(c, ex); err != nil {
			t.Errorf("%s takes a worker target but was refused: %v", c, err)
		}
	}
	for _, c := range []string{"deploy", "lock", "run", "dev", "dag", "vet", "init", "capability-check"} {
		err := refuseUnhonouredWorkerFlag(c, ex)
		if err == nil || !strings.Contains(err.Error(), c) {
			t.Errorf("%s must refuse an explicit --worker-url, got %v", c, err)
		}
	}
	if err := refuseUnhonouredWorkerFlag("deploy", ex); !strings.Contains(err.Error(), fmt.Sprintf("#%d", issueDeployOverWorker)) {
		t.Errorf("deploy must cite #%d: %v", issueDeployOverWorker, err)
	}
	if err := refuseUnhonouredWorkerFlag("lock", ex); !strings.Contains(err.Error(), fmt.Sprintf("#%d", issueLockOverWorker)) {
		t.Errorf("lock must cite #%d: %v", issueLockOverWorker, err)
	}
	if err := refuseUnhonouredWorkerFlag("run", map[string]bool{"api-addr": true}); !strings.Contains(err.Error(), "cleat run --api-addr <addr>") {
		t.Errorf("run must say where its own --api-addr goes: %v", err)
	}
	// Presence, not value, and never an ambient variable.
	if err := refuseUnhonouredWorkerFlag("deploy", map[string]bool{}); err != nil {
		t.Errorf("no flag, no refusal: %v", err)
	}
}

func TestWorkerAddressable(t *testing.T) {
	for name, want := range map[string]string{"orders": "", "-nightly": "", "a b": "", "a/b": fmt.Sprintf("#%d", issueSlashNames), ".": "'.' or '..'", "..": "'.' or '..'", "": "empty"} {
		got := workerAddressable(name, true)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("workerAddressable(%q) = %q, want it to contain %q", name, got, want)
		}
	}
	if got := workerAddressable("stale", true); !strings.Contains(got, fmt.Sprintf("#%d", issueVersionsStale)) {
		t.Errorf("stale on versions: %q", got)
	}
	if got := workerAddressable("stale", false); got != "" {
		t.Errorf("stale is a fine schedule name: %q", got)
	}
}

func TestAMisplacedGlobalFlagIsNotAWorkflowName(t *testing.T) {
	for _, rest := range [][]string{
		{"--worker-url", "http://x", "orders"}, {"-worker-url", "u", "x"}, {"--api-addr=http://x", "x"},
		{"--db", "dsn", "x"}, {"--tenant", "t", "x"}, {"a", "b"}, {},
	} {
		if refuseMisplacedFlagName(rest) == nil {
			t.Errorf("%q must be refused: versions takes exactly one name", rest)
		}
	}
	// A single argument is a workflow name, whatever it looks like.
	for _, n := range []string{"-nightly", "--odd", "orders", "-", "--db", "--worker-url", "--api-addr=x"} {
		if err := refuseMisplacedFlagName([]string{n}); err != nil {
			t.Errorf("%q is a legal single workflow name and was refused: %v", n, err)
		}
	}
}

func TestPluginIsRefusedOnAWorkerWithItsIssue(t *testing.T) {
	w := cliTarget{Kind: targetWorker}
	for _, sub := range []string{"install", "list", "update", "uninstall"} {
		err := pluginWorkerRefusal(w, sub)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("#%d", issuePluginCatalogue)) {
			t.Errorf("plugin %s: %v", sub, err)
		}
		if pluginWorkerRefusal(cliTarget{Kind: targetDatabase}, sub) != nil || pluginWorkerRefusal(cliTarget{}, sub) != nil {
			t.Errorf("plugin %s must be unchanged on the database and with no target", sub)
		}
	}
}
