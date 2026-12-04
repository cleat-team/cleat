package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/google/uuid"
)

// The owner's rule (cleat#4549 item 4): the worker owns its tenant API key.
// With --api-key-file the file is read when it exists, created mode 0600 when
// it does not, and the value is never printed. A file readable by group or
// other is refused at startup, naming the path.
//
// Every fixture here is a real file on the real filesystem; the only injected
// closures are seams for ordering and for the liveness classification.

// apiKeyFixture is the placeholder .gitleaks.toml allowlists (the same value
// auth/middleware_test.go uses). Deliberately not a realistic 64-hex
// cleat_sk_ value: the generic-api-key rule reported one of those at both
// earlier heads of this branch (the Lint job's secret scan failed on exactly
// this fixture), and none of these tests depends on the key's shape, only that
// a file holds a key.
const apiKeyFixture = "cleat_sk_testvalidkey123"

// writeAPIKeyFixture writes a key file and then chmods it, so the mode is the
// one the test names regardless of the process umask.
func writeAPIKeyFixture(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), mode); err != nil {
		t.Fatalf("write fixture %s: %v", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod fixture %s: %v", path, err)
	}
}

// T1: the permission refusal, with the stricter mode accepted. The 0400 arm is
// what stops an implementation that demands exactly 0600 from passing.
func TestAnAPIKeyFileReadableByGroupOrOtherIsRefusedAndAStricterModeIsAccepted(t *testing.T) {
	const key = apiKeyFixture

	t.Run("0644 is refused naming the path and the mode", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "api-key")
		writeAPIKeyFixture(t, path, key, 0o644)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat the fixture: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o644 {
			t.Fatalf("the fixture is mode %04o, not 0644 -- the environment (umask?), not the code, broke this test", perm)
		}
		got, err := readAPIKeyFile(path)
		if err == nil {
			t.Fatalf("readAPIKeyFile accepted a 0644 file and returned %q", got)
		}
		for _, want := range []string{path, "0644", "readable by group or other"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal does not contain %q: %v", want, err)
			}
		}
	})

	for _, mode := range []os.FileMode{0o600, 0o400} {
		t.Run(fmt.Sprintf("%04o is accepted", mode), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "api-key")
			writeAPIKeyFixture(t, path, key, mode)
			got, err := readAPIKeyFile(path)
			if err != nil {
				t.Fatalf("readAPIKeyFile refused a %04o file: %v", mode, err)
			}
			if got != key {
				t.Fatalf("readAPIKeyFile returned %q, want the fixture bytes", got)
			}
		})
	}
}

// T2: the shapes that are not a key file at all.
func TestAnAPIKeyFileThatIsADirectoryEmptyOrOversizedIsRefused(t *testing.T) {
	dir := t.TempDir()
	if _, err := readAPIKeyFile(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("readAPIKeyFile(directory) = %v, want a not-a-regular-file refusal", err)
	}

	empty := filepath.Join(t.TempDir(), "empty")
	writeAPIKeyFixture(t, empty, "\n \n", 0o600)
	if _, err := readAPIKeyFile(empty); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("readAPIKeyFile(whitespace) = %v, want an empty-file refusal", err)
	}

	big := filepath.Join(t.TempDir(), "big")
	writeAPIKeyFixture(t, big, strings.Repeat("a", apiKeyFileMaxBytes+1), 0o600)
	if _, err := readAPIKeyFile(big); err == nil || !strings.Contains(err.Error(), "larger than 4096") {
		t.Fatalf("readAPIKeyFile(4097 bytes) = %v, want an oversized-file refusal", err)
	}
}

// T3: the created file's mode, its bytes, and the absence of the value from
// everything the worker writes to its output. T6 below is this test's
// known-positive: it proves the absence assertion can see a key at all.
func TestTheWorkerCreatesAnAPIKeyFileMode0600AndNeverPrintsTheKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-key")
	var notice bytes.Buffer
	var registered string

	key, err := createStartupAPIKeyFile(context.Background(), path, auth.GenerateAPIKey,
		func(_ context.Context, k string) error {
			registered = k
			return nil
		}, &notice)
	if err != nil {
		t.Fatalf("createStartupAPIKeyFile: %v\nnotice:\n%s", err, notice.String())
	}

	if !regexp.MustCompile(`^cleat_sk_[0-9a-f]{64}$`).MatchString(key) {
		t.Fatalf("the generated key is not the tenant key format: %q", key)
	}
	if registered != key {
		t.Fatalf("the registered key is %q, the created key is %q; they must be one value", registered, key)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat the created file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("the created file is mode %04o, want 0600", perm)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the created file: %v", err)
	}
	if string(content) != key {
		t.Fatalf("the file holds %q, want exactly the key %q (no trailing newline)", content, key)
	}

	if !strings.Contains(notice.String(), path) {
		t.Fatalf("the notice does not name the path %q:\n%s", path, notice.String())
	}
	if strings.Contains(notice.String(), key) {
		t.Fatalf("the notice contains the key value, which this mode must never print:\n%s", notice.String())
	}
}

// T4: registering before creating is what keeps a failed insert from leaving a
// file whose key authenticates nowhere.
func TestAFailedRegistrationLeavesNoAPIKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-key")
	wantErr := errors.New("insert refused")

	_, err := createStartupAPIKeyFile(context.Background(), path, auth.GenerateAPIKey,
		func(context.Context, string) error { return wantErr }, &bytes.Buffer{})
	if !errors.Is(err, wantErr) {
		t.Fatalf("createStartupAPIKeyFile = %v, want the registration error", err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("a failed registration left %s behind (stat: %v)", path, statErr)
	}
}

// T5: one writer wins the startup race; the other must not truncate the winner.
func TestAnExistingAPIKeyFileIsNeverOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api-key")
	const sentinel = "cleat_sk_winner"
	writeAPIKeyFixture(t, path, sentinel, 0o600)

	err := createAPIKeyFile(path, "cleat_sk_loser")
	if err == nil {
		t.Fatalf("createAPIKeyFile replaced an existing file")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("the refusal does not name the path: %v", err)
	}
	content, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read the existing file: %v", readErr)
	}
	if string(content) != sentinel {
		t.Fatalf("the existing file now holds %q, want the sentinel %q", content, sentinel)
	}
}

// T6: the legacy banner, which is T3's known-positive -- the key IS in this
// output, so T3's assertion that it is absent from the flag path can fail.
func TestTheLegacyBannerCarriesTheKeyAndSaysItIsNotForProduction(t *testing.T) {
	const key = apiKeyFixture
	var buf bytes.Buffer
	printAutoGeneratedKeyBanner(&buf, key, uuid.MustParse("00000000-0000-0000-0000-000000000000"))

	if !strings.Contains(buf.String(), key) {
		t.Fatalf("the banner does not contain the key it exists to print:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "NOT FOR PRODUCTION") {
		t.Fatalf("the banner does not say it is not for production:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "--api-key-file") {
		t.Fatalf("the banner does not name the flag that replaces it:\n%s", buf.String())
	}
}

// T7: main() itself, in a child process, for the refusal and its two controls.
// The control arms are what make the refusal mean something: T7b proves the
// same child boots past the check with a good file, and T7c pins the placement
// after --verify-backend (a mode that answers without a database).
func TestTheWorkerRefusesAnAPIKeyFileReadableByGroupOrOtherBeforeStarting(t *testing.T) {
	const key = apiKeyFixture
	dir := t.TempDir()
	open := filepath.Join(dir, "open")
	writeAPIKeyFixture(t, open, key, 0o644)

	code, out := runWorkerMainHelper(t, "--api-key-file="+open)
	if code == 0 {
		t.Fatalf("main() exited 0 with a group-readable key file:\n%s", out)
	}
	for _, want := range []string{open, "readable by group or other"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the refusal does not contain %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "starting worker") {
		t.Fatalf("the worker logged `starting worker` before refusing the key file:\n%s", out)
	}

	// T7b: the control. A 0600 file is accepted, so the child reaches the
	// logger; it then dies for want of a database, which is a different reason.
	closed := filepath.Join(dir, "closed")
	writeAPIKeyFixture(t, closed, key, 0o600)
	_, out = runWorkerMainHelper(t, "--api-key-file="+closed)
	if strings.Contains(out, "readable by group or other") {
		t.Fatalf("main() refused a 0600 key file:\n%s", out)
	}
	if !strings.Contains(out, "starting worker") {
		t.Fatalf("the control child never logged `starting worker`, so it did not get past the key-file check:\n%s", out)
	}

	// T7c: --verify-backend answers without a database or configuration and
	// must not be refused by a file-mode check meant for a running worker.
	code, out = runWorkerMainHelper(t, "--verify-backend --api-key-file="+open)
	if code != 0 {
		t.Fatalf("--verify-backend exited %d with a 0644 --api-key-file:\n%s", code, out)
	}
	if !strings.Contains(out, "verify-backend: OK") {
		t.Fatalf("--verify-backend did not report OK:\n%s", out)
	}
}

// T8: the flag without an authenticated API warns and creates nothing. The
// second child is the gate's negative: a missing directory is NOT refused when
// no API is served, so an implementation that dropped the gate would fail here.
func TestTheAPIKeyFileFlagWithoutAnAuthenticatedAPIWarnsAndCreatesNothing(t *testing.T) {
	dir := t.TempDir()

	path := filepath.Join(dir, "api-key")
	_, out := runWorkerMainHelper(t, "--api-key-file="+path)
	if !strings.Contains(out, "has no effect without an authenticated API") {
		t.Fatalf("the child did not warn that the flag has no effect:\n%s", out)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the child created %s without an authenticated API (stat: %v)\n%s", path, err, out)
	}

	missingDir := filepath.Join(dir, "no-such-dir", "api-key")
	_, out = runWorkerMainHelper(t, "--api-key-file="+missingDir)
	if strings.Contains(out, "refusing to start") {
		t.Fatalf("the child refused a missing directory with no --api-addr, but the directory is only needed for the create arm:\n%s", out)
	}
	if !strings.Contains(out, "has no effect without an authenticated API") {
		t.Fatalf("the gate's negative arm did not warn that the flag has no effect:\n%s", out)
	}
	if _, err := os.Stat(missingDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the child created %s without an authenticated API (stat: %v)\n%s", missingDir, err, out)
	}
}

// T9: the create arm's directory is checked before any database work, so a
// typo'd or unmounted volume is a clean refusal rather than a live key minted
// on every boot. Both arms: the directory missing, and the directory present
// but unwritable by the worker.
func TestAMissingOrUnwritableAPIKeyFileDirectoryIsRefusedBeforeAnyDatabaseWork(t *testing.T) {
	dir := t.TempDir()

	missing := filepath.Join(dir, "no-such-dir", "api-key")
	code, out := runWorkerMainHelper(t, "--api-addr=127.0.0.1:0 --api-key-file="+missing)
	if code == 0 {
		t.Fatalf("main() exited 0 with a missing key-file directory:\n%s", out)
	}
	if !strings.Contains(out, "no-such-dir") {
		t.Fatalf("the refusal does not name the missing directory:\n%s", out)
	}
	if strings.Contains(out, "starting worker") {
		t.Fatalf("the worker logged `starting worker` before refusing the directory:\n%s", out)
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the child created %s despite refusing the directory (stat: %v)", missing, err)
	}

	readOnly := filepath.Join(dir, "read-only")
	if err := os.Mkdir(readOnly, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Chmod(readOnly, 0o555); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o755) })

	unwritable := filepath.Join(readOnly, "api-key")
	code, out = runWorkerMainHelper(t, "--api-addr=127.0.0.1:0 --api-key-file="+unwritable)
	if code == 0 {
		t.Fatalf("main() exited 0 with an unwritable key-file directory:\n%s", out)
	}
	if !strings.Contains(out, "cannot create a file in its directory") {
		t.Fatalf("the refusal does not say the directory is not writable:\n%s", out)
	}
	if strings.Contains(out, "starting worker") {
		t.Fatalf("the worker logged `starting worker` before refusing the unwritable directory:\n%s", out)
	}
	if _, err := os.Stat(unwritable); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the child created %s in an unwritable directory (stat: %v)", unwritable, err)
	}
}

// T11: a dangling symlink at the path. os.Stat says "absent", so without a
// specific check this would take the create arm; O_CREATE|O_EXCL then fails
// EEXIST on the link, and every boot would register a key, fail to write, and
// ask for a restart that fails the same way. Refused once, naming the link.
func TestADanglingAPIKeyFileSymlinkIsRefusedRatherThanRetriedForever(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "api-key")
	if err := os.Symlink(filepath.Join(dir, "no-such-target"), link); err != nil {
		t.Fatalf("create the dangling symlink: %v", err)
	}

	code, out := runWorkerMainHelper(t, "--api-addr=127.0.0.1:0 --api-key-file="+link)
	if code == 0 {
		t.Fatalf("main() exited 0 with a dangling symlink at --api-key-file:\n%s", out)
	}
	if !strings.Contains(out, "symbolic link that does not resolve") {
		t.Fatalf("the refusal does not name the dangling link as such:\n%s", out)
	}
	if strings.Contains(out, "starting worker") {
		t.Fatalf("the worker logged `starting worker` before refusing the dangling link:\n%s", out)
	}
}

// T10: the liveness classification, without a database. A key that does not
// resolve gets an ERROR with the recovery, a key of another tenant gets an
// ERROR naming both tenants, and a failed lookup is a WARN rather than a
// verdict. No arm may print the value.
func TestTheAPIKeyFileLivenessDiagnosticNamesTheRealProblem(t *testing.T) {
	const key = apiKeyFixture
	workerTenant := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	otherTenant := uuid.MustParse("22222222-2222-2222-2222-222222222222")

	for _, tc := range []struct {
		name     string
		resolve  func(context.Context, []byte) (uuid.UUID, error)
		level    string
		contains []string
	}{
		{
			name:     "resolves to this worker's tenant",
			resolve:  func(context.Context, []byte) (uuid.UUID, error) { return workerTenant, nil },
			level:    `"level":"INFO"`,
			contains: []string{"resolves to this worker's tenant"},
		},
		{
			name: "resolves to another tenant",
			resolve: func(context.Context, []byte) (uuid.UUID, error) {
				return otherTenant, nil
			},
			level:    `"level":"ERROR"`,
			contains: []string{"different tenant", otherTenant.String()},
		},
		{
			name: "does not resolve",
			resolve: func(context.Context, []byte) (uuid.UUID, error) {
				return uuid.Nil, sql.ErrNoRows
			},
			level:    `"level":"ERROR"`,
			contains: []string{"does not resolve", "401", "--generate-api-key"},
		},
		{
			name: "the lookup itself fails",
			resolve: func(context.Context, []byte) (uuid.UUID, error) {
				return uuid.Nil, errors.New("connection refused")
			},
			level:    `"level":"WARN"`,
			contains: []string{"cannot check the API key in the file", "connection refused"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			reportAPIKeyFileLiveness(context.Background(), "/run/cleat/api-key", key, "worker-test", workerTenant, tc.resolve, logger)

			out := buf.String()
			if !strings.Contains(out, tc.level) {
				t.Fatalf("the log line is not at %s:\n%s", tc.level, out)
			}
			for _, want := range tc.contains {
				if !strings.Contains(out, want) {
					t.Errorf("the log line does not contain %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, key) {
				t.Fatalf("the diagnostic printed the key value:\n%s", out)
			}
		})
	}
}
