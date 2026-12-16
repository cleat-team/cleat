package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	wantTenantUnsaved   = "a key was issued but NOT saved; do not confirm it; it lapses in 15 minutes; run the same command again: the repeat revokes the unsaved key and issues a new one"
	wantTenantNoReply   = "no usable reply; a key may have been issued but none was saved; run the same command again: for a tenant with no confirmed key the repeat revokes any key issued and issues a new one"
	provisionTestTenant = "e2e02103-9405-4b43-b5ae-d9169dd444af"
	provisionTestKeyID  = "f4bafde0-b0c3-4c08-bca2-71ec1d719112"
	provisionTestOther  = "d3ee1170-a56f-4f1e-b897-c1714b9ca73e"
	provisionTestSecret = "synthetic-tenant-secret-3552"
	provisionTestAuth   = "synthetic-operator-token-3552"
	provisionTestEnvKey = "synthetic-fallback-token-3552"
)

func provisionReply(outcome, keyID string) string {
	body := fmt.Sprintf(`{"outcome":%q,"tenant":{"tenant_id":%q}`, outcome, provisionTestTenant)
	if keyID != "" {
		body += fmt.Sprintf(`,"key":{"key_id":%q,"secret":%q,"provisional":true,"confirm":%q}`,
			keyID, provisionTestSecret, "ignore "+provisionTestSecret)
	}
	return body + "}"
}

func confirmReply(keyID string, repeated bool) string {
	n := 1
	if repeated {
		n = 0
	}
	return fmt.Sprintf(`{"tenant_id":%q,"key_id":%q,"confirmed":%d,"already_confirmed":%t}`,
		provisionTestTenant, keyID, n, repeated)
}

type provisionCommandResult struct {
	code           int
	stdout, stderr string
}

func (r provisionCommandResult) check(t *testing.T, code int, stdout, stderr string) {
	t.Helper()
	checkProvisionSecrets(t, r.stdout, r.stderr)
	if r.code != code || !checkProvisionStream(r.stdout, stdout) || !checkProvisionStream(r.stderr, stderr) {
		t.Fatalf("want exit %d, stdout containing %q and stderr containing %q; got exit %d, stdout %q, stderr %q",
			code, stdout, stderr, r.code, r.stdout, r.stderr)
	}
}

func checkProvisionStream(actual, want string) bool {
	if want == "" {
		return actual == ""
	}
	return strings.Contains(actual, want)
}

func checkProvisionSecrets(t *testing.T, values ...string) {
	t.Helper()
	for _, value := range values {
		for _, secret := range []string{provisionTestAuth, provisionTestSecret, provisionTestEnvKey} {
			if strings.Contains(value, secret) {
				t.Fatal("credential leaked into CLI arguments or output")
			}
		}
	}
}

func runProvisionCommand(t *testing.T, cmd *exec.Cmd, env ...string) provisionCommandResult {
	t.Helper()
	checkProvisionSecrets(t, cmd.Args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.Env = env
	code := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatal("could not launch cleatctl")
		}
		code = exitErr.ExitCode()
	}
	return provisionCommandResult{code, stdout.String(), stderr.String()}
}

func TestTenantProvisionAndConfirmWithoutDSN(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "cleatctl")
	if build, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build cleatctl: %v\n%s", err, build)
	}
	path := filepath.Join(t.TempDir(), "tenant's provisional key.json")
	authPath := filepath.Join(t.TempDir(), "operator")
	writeProvisionFixture(t, authPath, []byte(provisionTestAuth+"\n"))
	var provisions, confirms atomic.Int32
	traceparent := regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+provisionTestAuth ||
			r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json" {
			t.Error("worker received wrong method, credential or content headers")
		}
		if !traceparent.MatchString(r.Header.Get("Traceparent")) {
			t.Error("worker did not receive a valid traceparent")
		}
		var got map[string]any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error("worker received an invalid request")
		}
		switch r.URL.EscapedPath() {
		case "/gateway%2Ftenant" + tenantProvisionRoute:
			provisions.Add(1)
			if info, err := os.Stat(path); err != nil || info.Size() != 0 || info.Mode().Perm() != 0600 {
				t.Error("worker did not see the private empty reservation at request time")
			}
			want := map[string]any{
				"tenant_id": provisionTestTenant, "name": "stable", "display_name": "Display",
				"org_name": "Acme", "key": map[string]any{"description": "onboard"},
			}
			if !reflect.DeepEqual(got, want) {
				t.Error("worker received unexpected provision JSON")
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, provisionReply("created", provisionTestKeyID))
		case "/gateway%2Ftenant" + tenantProvisionRoute + "/" + provisionTestTenant + "/confirm":
			if !reflect.DeepEqual(got, map[string]any{"key_id": provisionTestKeyID}) {
				t.Error("worker did not receive exactly the saved key ID")
			}
			fmt.Fprint(w, confirmReply(provisionTestKeyID, confirms.Add(1) > 1))
		default:
			t.Error("worker received unexpected escaped route")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	env := []string{"PATH=" + filepath.Dir(bin) + ":/usr/bin:/bin", "CLEAT_URL=" + srv.URL + "/gateway%2Ftenant/",
		"CLEAT_API_KEY=" + provisionTestEnvKey, "CLEAT_API_KEY_FILE=" + authPath}
	for _, name := range []string{"HOME", "TMPDIR", "LANG"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	runProvisionCommand(t, exec.Command(bin, "versions", "list"), env...).check(t, 1, "",
		"the --db flag or CLEAT_DB_URL environment variable must be set")

	t.Run("save and run printed confirmation", func(t *testing.T) {
		cmd := exec.Command("/bin/sh", "-c", `umask 0777; exec "$@"`, "sh", bin,
			"provision-tenant", "--tenant-id", strings.ToUpper(provisionTestTenant),
			"--org-name", " Acme ", "--name", "stable", "--display-name", "Display",
			"--key-description", "onboard", "--key-out", path)
		res := runProvisionCommand(t, cmd, env...)
		res.check(t, 0, "tenant "+provisionTestTenant+", key "+provisionTestKeyID+", outcome created", "")
		before, err := os.ReadFile(path)
		var key tenantKeyFile
		want := tenantKeyFile{provisionTestTenant, provisionTestKeyID, provisionTestSecret}
		if err != nil || json.Unmarshal(before, &key) != nil || key != want {
			t.Fatal("saved key file did not contain the expected fields")
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("saved file mode differs from 0600")
		}
		_, command, ok := strings.Cut(strings.TrimSpace(res.stdout), "\n")
		if !ok || !strings.HasPrefix(command, "cleatctl confirm-tenant ") {
			t.Fatal("provision did not print a usable confirm command")
		}
		runProvisionCommand(t, exec.Command("/bin/sh", "-c", command), env...).check(t, 0, "tenant key confirmed", "")
		runProvisionCommand(t, exec.Command("/bin/sh", "-c", command), env...).check(t, 0, "tenant key already confirmed", "")
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) || provisions.Load() != 1 || confirms.Load() != 2 {
			t.Fatal("confirm did not preserve the file or request counts differed")
		}
	})
	t.Run("confirm entry point independently", func(t *testing.T) {
		saved := filepath.Join(t.TempDir(), "saved")
		writeProvisionFixture(t, saved, provisionKeyFixture(provisionTestTenant, provisionTestKeyID))
		res := runProvisionCommand(t, exec.Command(bin, "confirm-tenant", "--tenant-id", provisionTestTenant, "--key-file", saved), env...)
		res.check(t, 0, "confirmed", "")
	})
	for _, verb := range []string{"provision-tenant", "confirm-tenant"} {
		t.Run(verb+" help", func(t *testing.T) {
			res := runProvisionCommand(t, exec.Command(bin, verb, "--help"), "CLEAT_URL=http://host/"+provisionTestAuth)
			res.check(t, 0, "", "Usage: cleatctl "+verb+" [flags]")
		})
	}
}

func provisionKeyFixture(tenantID, keyID string) []byte {
	return []byte(fmt.Sprintf(`{"tenant_id":%q,"key_id":%q,"secret":%q}`, tenantID, keyID, provisionTestSecret))
}

func writeProvisionFixture(t *testing.T, path string, contents []byte) {
	t.Helper()
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
}

func configureProvisionTest(t *testing.T, workerURL string) {
	t.Helper()
	t.Setenv("CLEAT_URL", workerURL)
	t.Setenv("CLEAT_API_KEY", provisionTestAuth)
	t.Setenv("CLEAT_API_KEY_FILE", "")
}

func provisionArgs(path string) []string {
	return []string{"--tenant-id", provisionTestTenant, "--org-id", provisionTestOther, "--key-out", path}
}

func confirmArgs(path string) []string {
	return []string{"--tenant-id", provisionTestTenant, "--key-file", path}
}

func captureProvision(run func(stdout, stderr *bytes.Buffer) int) provisionCommandResult {
	var stdout, stderr bytes.Buffer
	code := run(&stdout, &stderr)
	return provisionCommandResult{code, stdout.String(), stderr.String()}
}

func invokeTenantProvision(args []string) provisionCommandResult {
	return captureProvision(func(stdout, stderr *bytes.Buffer) int {
		return runProvisionTenant(context.Background(), args, stdout, stderr)
	})
}

func invokeTenantConfirm(args []string) provisionCommandResult {
	return captureProvision(func(stdout, stderr *bytes.Buffer) int {
		return runConfirmTenant(context.Background(), args, stdout, stderr)
	})
}

func requireNoReservation(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("key output path still exists")
	}
}

func TestTenantProvisionReplyClassification(t *testing.T) {
	const oneMiB = 1 << 20
	for _, tc := range []struct {
		name           string
		status, code   int
		body, want     string
		drop, redirect bool
	}{
		{name: "keyed replay", status: 200, body: provisionReply("replayed", provisionTestKeyID), want: "outcome replayed"},
		{name: "keyless replay", status: 200, body: provisionReply("replayed", ""), want: "tenant exists with a confirmed key; nothing written"},
		{name: "conflict", status: 409, code: 1, body: `{"reason":"name_taken","error":"` + provisionTestSecret + `"}`, want: "HTTP 409: name_taken"},
		{name: "RLS refusal", status: 409, code: 1, body: `{"error":"refusing to create a tenant: this worker connects as ` + provisionTestAuth + `"}`, want: "bypasses row-level security"},
		{name: "forbidden", status: 403, code: 1, body: provisionTestAuth, want: "HTTP 403"},
		{name: "org missing", status: 404, code: 1, body: `{"error":"org not found"}`, want: "organization not found"},
		{name: "bad request", status: 400, code: 1, body: provisionTestSecret, want: "HTTP 400"},
		{name: "oversized refusal", status: 413, code: 1, body: strings.Repeat("x", oneMiB+1), want: "HTTP 413"},
		{name: "unsupported", status: 501, code: 1, body: provisionTestSecret, want: "HTTP 501"},
		{name: "server error", status: 502, code: 4, body: provisionTestSecret, want: wantTenantNoReply},
		{name: "lost reply", drop: true, code: 4, want: wantTenantNoReply},
		{name: "redirect", redirect: true, status: 307, code: 4, want: wantTenantNoReply},
		{name: "malformed", status: 201, code: 4, body: provisionTestSecret, want: wantTenantNoReply},
		{name: "truncated JSON", status: 201, code: 4, body: `{"outcome":"created"`, want: wantTenantNoReply},
		{name: "mismatched tenant", status: 201, code: 4, body: strings.Replace(provisionReply("created", provisionTestKeyID), provisionTestTenant, provisionTestOther, 1), want: wantTenantNoReply},
		{name: "explicit null key", status: 200, code: 4, body: strings.TrimSuffix(provisionReply("replayed", ""), "}") + `,"key":null}`, want: wantTenantNoReply},
		{name: "created without key", status: 201, code: 4, body: provisionReply("created", ""), want: wantTenantNoReply},
		{name: "oversized success", status: 201, code: 4, body: provisionReply("created", provisionTestKeyID) + strings.Repeat(" ", oneMiB), want: wantTenantNoReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "key")
			var count atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				if r.URL.Path != tenantProvisionRoute {
					t.Error("unexpected follow-up request")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if info, err := os.Stat(path); err != nil || info.Size() != 0 {
					t.Error("reserve before sending the request")
				}
				if tc.drop {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error("could not simulate lost reply")
						return
					}
					conn.Close()
					return
				}
				if tc.redirect {
					w.Header().Set("Location", "/follow")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			configureProvisionTest(t, "invalid-default")
			res := invokeTenantProvision(append(provisionArgs(path), "--worker-url", srv.URL))
			if tc.code == 0 {
				res.check(t, 0, tc.want, "")
			} else {
				res.check(t, tc.code, "", tc.want)
			}
			if count.Load() != 1 {
				t.Fatal("expected exactly one worker request")
			}
			if tc.name == "keyed replay" {
				key, err := readTenantKeyFile(path)
				if err != nil || key.KeyID != provisionTestKeyID || key.Secret != provisionTestSecret {
					t.Fatal("replayed key was not saved")
				}
			} else {
				requireNoReservation(t, path)
			}
		})
	}
}

func TestTenantProvisionLocalRefusals(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{name: "tenant missing", args: []string{"--tenant-id="}, want: "--tenant-id"},
		{name: "output missing", args: []string{"--key-out="}, want: "--key-out"},
		{name: "tenant malformed", args: []string{"--tenant-id", provisionTestSecret}, want: "--tenant-id"},
		{name: "tenant nil", args: []string{"--tenant-id", defaultTenantID}, want: "--tenant-id"},
		{name: "both org selectors", args: []string{"--org-name", "Acme"}, want: "exactly one"},
		{name: "no org selector", args: []string{"--org-id="}, want: "exactly one"},
		{name: "org ID malformed", args: []string{"--org-id", "invalid"}, want: "--org-id must"},
		{name: "org ID nil", args: []string{"--org-id", defaultTenantID}, want: "--org-id must"},
		{name: "extra argument", args: []string{provisionTestSecret}, want: "invalid arguments"},
		{name: "unknown flag", args: []string{"--" + provisionTestSecret}, want: "invalid arguments"},
		{name: "missing flag value", args: []string{"--worker-url"}, want: "invalid arguments"},
		{name: "relative URL", args: []string{"--worker-url", "/relative"}, want: "worker URL"},
		{name: "wrong scheme", args: []string{"--worker-url", "ftp://host"}, want: "worker URL"},
		{name: "missing host", args: []string{"--worker-url", "http://:12"}, want: "worker URL"},
		{name: "URL credentials", args: []string{"--worker-url", "http://" + provisionTestAuth + "@host"}, want: "userinfo"},
		{name: "URL query", args: []string{"--worker-url", srv.URL + "?"}, want: "query"},
		{name: "URL fragment", args: []string{"--worker-url", srv.URL + "#"}, want: "fragment"},
		{name: "credential missing", env: map[string]string{"CLEAT_API_KEY": ""}, want: "operator credential"},
		{name: "credential malformed", env: map[string]string{"CLEAT_API_KEY": provisionTestAuth + "\nsecond-line"}, want: "operator credential"},
		{name: "credential file missing", env: map[string]string{"CLEAT_API_KEY_FILE": filepath.Join(t.TempDir(), "missing")}, want: "could not read CLEAT_API_KEY_FILE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configureProvisionTest(t, srv.URL)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			path := filepath.Join(t.TempDir(), "key")
			invokeTenantProvision(append(provisionArgs(path), tc.args...)).check(t, 2, "", tc.want)
			requireNoReservation(t, path)
		})
	}
	configureProvisionTest(t, srv.URL)
	auth := filepath.Join(t.TempDir(), "empty-auth")
	writeProvisionFixture(t, auth, []byte(" \n"))
	t.Setenv("CLEAT_API_KEY_FILE", auth)
	path := filepath.Join(t.TempDir(), "key")
	invokeTenantProvision(provisionArgs(path)).check(t, 2, "", "operator credential")
	requireNoReservation(t, path)
	t.Setenv("CLEAT_API_KEY_FILE", "")
	invokeTenantProvision(provisionArgs(filepath.Join(t.TempDir(), "missing-parent", "key"))).
		check(t, 1, "", "could not reserve key file")
	for _, fixture := range []struct {
		content []byte
		want    string
	}{
		{provisionKeyFixture(provisionTestTenant, provisionTestKeyID), "complete key file"},
		{[]byte(`{"secret":`), "already exists and is incomplete"},
	} {
		writeProvisionFixture(t, path, fixture.content)
		invokeTenantProvision(provisionArgs(path)).check(t, 2, "", fixture.want)
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(after, fixture.content) {
			t.Fatal("provision modified an existing file")
		}
	}
	if requests.Load() != 0 {
		t.Fatal("local validation or reservation failure reached the worker")
	}
}

func TestTenantConfirmRefusals(t *testing.T) {
	var requests atomic.Int32
	var reply atomic.Value
	reply.Store(`{"reason":"no_provisional_key","error":"` + provisionTestSecret + `"}`)
	var status atomic.Int32
	status.Store(409)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(int(status.Load()))
		fmt.Fprint(w, reply.Load().(string))
	}))
	defer srv.Close()
	configureProvisionTest(t, srv.URL)
	dir := t.TempDir()
	path := filepath.Join(dir, "key")
	invokeTenantConfirm(confirmArgs(path)).check(t, 2, "", "could not open key file")
	invokeTenantConfirm(confirmArgs(dir)).check(t, 2, "", "readable regular file")
	writeProvisionFixture(t, path, []byte{})
	invokeTenantConfirm(confirmArgs(path)).check(t, 2, "", "incomplete or invalid")
	writeProvisionFixture(t, path, provisionKeyFixture(provisionTestOther, provisionTestKeyID))
	invokeTenantConfirm(confirmArgs(path)).check(t, 2, "", "does not match the saved key file")
	writeProvisionFixture(t, path, provisionKeyFixture(provisionTestTenant, provisionTestKeyID))
	invokeTenantConfirm([]string{"--key-file", path}).check(t, 2, "", "--tenant-id")
	invokeTenantConfirm([]string{"--tenant-id", provisionTestTenant}).check(t, 2, "", "--key-file")
	invokeTenantConfirm(append(confirmArgs(path), "--worker-url", "/bad")).check(t, 2, "", "worker URL")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	invokeTenantConfirm(confirmArgs(link)).check(t, 2, "", "must not be a symbolic link")
	if requests.Load() != 0 {
		t.Fatal("local confirm failure reached the worker")
	}
	invokeTenantConfirm(confirmArgs(path)).check(t, 1, "", "HTTP 409: this key was replaced or lapsed; provision again with a free --key-out")
	status.Store(200)
	reply.Store(confirmReply(provisionTestOther, false))
	invokeTenantConfirm(confirmArgs(path)).check(t, 1, "", "no usable confirmation reply")
	reply.Store(fmt.Sprintf(`{"tenant_id":%q,"key_id":%q}`, provisionTestTenant, provisionTestKeyID))
	invokeTenantConfirm(confirmArgs(path)).check(t, 1, "", "no usable confirmation reply")
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, provisionKeyFixture(provisionTestTenant, provisionTestKeyID)) {
		t.Fatal("confirmation failure modified the saved file")
	}
}
